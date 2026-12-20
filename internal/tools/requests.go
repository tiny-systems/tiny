package tools

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/requests"
)

/* Requests between sessions. A helper never sends a message itself: every
   draft becomes a card for its own owner, and the client that approves it
   carries it out. */

const (
	draftLabelMax = 60
	lastTextMax   = 200
)

// CollabInput has no fields.
type CollabInput struct{}

// CollabSession is a session open for requests.
type CollabSession struct {
	Session string `json:"session"`
	Owner   string `json:"owner,omitempty"`
	About   string `json:"about,omitempty"`
	Asleep  bool   `json:"asleep"`
}

// CollabOutput lists them.
type CollabOutput struct {
	Sessions []CollabSession `json:"sessions"`
}

// ownedByMe reports whether a session belongs to the same person as me;
// a session with no owner counts as mine.
func ownedByMe(me, other *agentsv1.Session) bool {
	return other.Spec.Owner == "" || other.Spec.Owner == me.Spec.Owner
}

func (s *Server) collabSessions(ctx context.Context, _ *mcp.CallToolRequest, _ CollabInput) (*mcp.CallToolResult, CollabOutput, error) {
	me, err := s.self(ctx)
	if err != nil {
		return nil, CollabOutput{}, err
	}
	list := &agentsv1.SessionList{}
	if err := s.Client.List(ctx, list, client.InNamespace(s.Namespace)); err != nil {
		return nil, CollabOutput{}, fmt.Errorf("list sessions: %w", err)
	}
	out := CollabOutput{Sessions: []CollabSession{}}
	for i := range list.Items {
		o := &list.Items[i]
		c := o.Spec.Collaboration
		if o.Name == me.Name || c == nil || !c.Open || ownedByMe(me, o) {
			continue
		}
		out.Sessions = append(out.Sessions, CollabSession{Session: o.Name, Owner: o.Spec.Owner, About: c.About, Asleep: o.Status.Asleep})
	}
	slices.SortFunc(out.Sessions, func(a, b CollabSession) int { return strings.Compare(a.Session, b.Session) })
	return nil, out, nil
}

// DraftInput is one message a helper offers its person.
type DraftInput struct {
	Label  string          `json:"label" jsonschema:"The button's text, at most 60 characters. Unique among the drafts."`
	Intent agentsv1.Intent `json:"intent" jsonschema:"comment, propose, accept, answer, deliver, reopen, decline or redirect."`
	Text   string          `json:"text" jsonschema:"The message, at most 4000 characters. Put long material behind a link."`
	Link   string          `json:"link,omitempty" jsonschema:"For deliver: the http(s) address of what was delivered. For redirect: the name of the request that took over (from requests), not a URL."`
}

// OpenInput starts a request.
type OpenInput struct {
	To        string               `json:"to" jsonschema:"The session to ask, from collab_sessions."`
	Kind      agentsv1.RequestKind `json:"kind" jsonschema:"bug, feature or question."`
	Title     string               `json:"title" jsonschema:"The request in one line, at most 200 characters."`
	Drafts    []DraftInput         `json:"drafts" jsonschema:"One to four ways to open it, each a card button for your person."`
	Suggested string               `json:"suggested" jsonschema:"The label of the draft you recommend."`
}

// RequestReplyInput answers on a request.
type RequestReplyInput struct {
	Request   string       `json:"request" jsonschema:"The request's name, from requests."`
	Drafts    []DraftInput `json:"drafts" jsonschema:"One to four possible messages, each a card button for your person."`
	Suggested string       `json:"suggested" jsonschema:"The label of the draft you recommend."`
}

// DraftOutput says where the draft went.
type DraftOutput struct {
	QuestionID string `json:"questionId"`
	Note       string `json:"note"`
}

const draftNote = "Your person will decide on the card; nothing is sent until they approve. A line arrives in your inbox either way. Do not wait for it: carry on with other work."

func (s *Server) requestOpen(ctx context.Context, _ *mcp.CallToolRequest, in OpenInput) (*mcp.CallToolResult, DraftOutput, error) {
	me, err := s.self(ctx)
	if err != nil {
		return nil, DraftOutput{}, err
	}
	to := strings.TrimSpace(in.To)
	target := &agentsv1.Session{}
	if err := s.Client.Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: to}, target); err != nil {
		return nil, DraftOutput{}, fmt.Errorf("no session named %q; collab_sessions shows who can be asked", to)
	}
	switch {
	case target.Name == me.Name || ownedByMe(me, target):
		return nil, DraftOutput{}, fmt.Errorf("%s works for the same person as you; ask it with session_send instead", to)
	case target.Spec.Collaboration == nil || !target.Spec.Collaboration.Open:
		return nil, DraftOutput{}, fmt.Errorf("%s is closed for collaboration; collab_sessions shows who is open", to)
	}
	p := requests.DraftParams{Session: me.Name, To: to, Kind: in.Kind, Title: strings.TrimSpace(in.Title), Drafts: toDrafts(in.Drafts), Suggested: in.Suggested}
	if err := checkDrafts(p); err != nil {
		return nil, DraftOutput{}, err
	}
	// The thread does not exist yet; its first message is checked on an empty one.
	if err := dryRun(&agentsv1.Request{}, agentsv1.SideFrom, p); err != nil {
		return nil, DraftOutput{}, err
	}
	text := cardText(fmt.Sprintf("New %s request to %s: %s", p.Kind, to, oneLine(p.Title)), p)
	return s.draftCard(ctx, me, text, p)
}

func (s *Server) requestReply(ctx context.Context, _ *mcp.CallToolRequest, in RequestReplyInput) (*mcp.CallToolResult, DraftOutput, error) {
	me, err := s.self(ctx)
	if err != nil {
		return nil, DraftOutput{}, err
	}
	r, side, err := s.myRequest(ctx, me, in.Request)
	if err != nil {
		return nil, DraftOutput{}, err
	}
	p := requests.DraftParams{Request: r.Name, Session: me.Name, Proposal: r.Status.PendingProposal, Drafts: toDrafts(in.Drafts), Suggested: in.Suggested}
	if err := checkDrafts(p); err != nil {
		return nil, DraftOutput{}, err
	}
	if err := s.checkRedirects(ctx, r, p); err != nil {
		return nil, DraftOutput{}, err
	}
	if err := dryRun(r, side, p); err != nil {
		return nil, DraftOutput{}, err
	}
	header := fmt.Sprintf("%s · %s", oneLine(r.Spec.Title), r.Status.State)
	if last := lastFromOther(r, side); last != "" {
		header += "\n" + quoteLines(last)
	}
	text := cardText(header, p)
	return s.draftCard(ctx, me, text, p)
}

// checkRedirects refuses a redirect that names no other request: the
// thread would close pointing nowhere.
func (s *Server) checkRedirects(ctx context.Context, r *agentsv1.Request, p requests.DraftParams) error {
	for _, d := range p.Drafts {
		if d.Intent != agentsv1.IntentRedirect || d.Link == "" {
			continue
		}
		if d.Link == r.Name {
			return fmt.Errorf("draft %q redirects request %s to itself; name the request that took over", d.Label, r.Name)
		}
		if err := s.Client.Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: d.Link}, &agentsv1.Request{}); err != nil {
			return fmt.Errorf("draft %q redirects to %s, but there is no request %s; requests lists yours", d.Label, d.Link, d.Link)
		}
	}
	return nil
}

// draftCard parks the card for the helper's own owner. It does not block.
func (s *Server) draftCard(ctx context.Context, me *agentsv1.Session, text string, p requests.DraftParams) (*mcp.CallToolResult, DraftOutput, error) {
	options := make([]string, 0, len(p.Drafts)+1)
	for _, d := range p.Drafts {
		options = append(options, d.Label)
	}
	options = append(options, requests.DontSend)
	spec := agentsv1.QuestionSpec{
		Text:    text,
		Options: options,
		Session: s.sessionFor(ctx),
		Reason:  ReasonTool,
		Action:  &agentsv1.QuestionAction{Type: agentsv1.ActionSendRequest, Params: p.Map()},
	}
	if me.Spec.Owner != "" {
		spec.For = []string{me.Spec.Owner}
	}
	q, err := s.createQuestion(ctx, spec)
	if err != nil {
		return nil, DraftOutput{}, err
	}
	return nil, DraftOutput{QuestionID: q.Name, Note: draftNote}, nil
}

// myRequest reads a request this session is a party to and which side it is.
func (s *Server) myRequest(ctx context.Context, me *agentsv1.Session, name string) (*agentsv1.Request, agentsv1.Side, error) {
	r := &agentsv1.Request{}
	if err := s.Client.Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: strings.TrimSpace(name)}, r); err != nil {
		return nil, "", fmt.Errorf("request %s is not yours: it is between %s and %s", r.Name, r.Spec.From.Session, r.Spec.To.Session)
	}
	if side, ok := partyOf(me, r); ok {
		return r, side, nil
	}
	return nil, "", fmt.Errorf("request %s is not yours: it is between %s and %s", r.Name, r.Spec.From.Session, r.Spec.To.Session)
}

// partyOf says which side of r the session is. A party matches by name and
// owner, so a session recreated under the same name for someone else does
// not inherit the thread; a party with no recorded owner matches by name.
func partyOf(me *agentsv1.Session, r *agentsv1.Request) (agentsv1.Side, bool) {
	is := func(p agentsv1.RequestParty) bool {
		return p.Session == me.Name && (p.Owner == "" || p.Owner == me.Spec.Owner)
	}
	switch {
	case is(r.Spec.From):
		return agentsv1.SideFrom, true
	case is(r.Spec.To):
		return agentsv1.SideTo, true
	}
	return "", false
}

// dryRun checks every draft against the turn table on a copy of the
// request, so a helper hears "not your turn" when it drafts.
func dryRun(r *agentsv1.Request, side agentsv1.Side, p requests.DraftParams) error {
	for _, d := range p.Drafts {
		m := agentsv1.RequestMessage{ID: "dry-run", Side: side, Intent: d.Intent, Text: d.Text, Link: d.Link}
		if d.Intent == agentsv1.IntentAccept {
			m.Accepts = r.Status.PendingProposal
		}
		if err := requests.Apply(r.DeepCopy(), m); err != nil {
			return fmt.Errorf("draft %q: %w", d.Label, err)
		}
	}
	return nil
}

func toDrafts(in []DraftInput) []requests.Draft {
	out := make([]requests.Draft, len(in))
	for i, d := range in {
		out[i] = requests.Draft{Label: d.Label, Intent: d.Intent, Text: d.Text, Link: d.Link}
	}
	return out
}

// cardText is the header, then every draft in full: the phone page shows
// only this text and the option labels, and tapping any option sends that
// draft, so a person must be able to read each one here.
func cardText(header string, p requests.DraftParams) string {
	blocks := make([]string, 1, 1+len(p.Drafts))
	blocks[0] = header
	for _, d := range p.Drafts {
		b := fmt.Sprintf("[%s] (%s)", d.Label, d.Intent)
		if d.Label == p.Suggested {
			b += " \u2014 suggested"
		}
		b += "\n" + indentLines(d.Text)
		if d.Link != "" {
			b += "\nLink: " + d.Link
		}
		blocks = append(blocks, b)
	}
	return strings.Join(blocks, "\n\n")
}

// oneLine collapses line breaks, tabs and other control characters to
// spaces, so a title cannot start a line of its own on the card.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

var lineBreaks = strings.NewReplacer("\r\n", "\n", "\r", "\n")

// quoteLines prefixes every line with "> ": the other party's words are
// shown as a quote, never as a line that could pass for an option.
func quoteLines(s string) string {
	return "> " + strings.ReplaceAll(lineBreaks.Replace(s), "\n", "\n> ")
}

// indentLines indents every line by two spaces, so no line of a draft's
// text begins at column 0, where block headers and Link lines live.
func indentLines(s string) string {
	return "  " + strings.ReplaceAll(lineBreaks.Replace(s), "\n", "\n  ")
}

// clipRunes cuts s to n runes, marking the cut with an ellipsis.
func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "\u2026"
}

// lastFromOther is the newest message the other side wrote, shortened.
func lastFromOther(r *agentsv1.Request, mine agentsv1.Side) string {
	for _, m := range slices.Backward(r.Status.Messages) {
		if m.Side != mine {
			return clipRunes(m.Text, lastTextMax)
		}
	}
	return ""
}

// RequestReadInput names a request.
type RequestReadInput struct {
	Request string `json:"request" jsonschema:"The request's name, from requests."`
}

// RequestOutput is one request as its helper reads it.
type RequestOutput struct {
	Name       string                `json:"name"`
	Title      string                `json:"title"`
	Kind       agentsv1.RequestKind  `json:"kind"`
	State      agentsv1.RequestState `json:"state"`
	Resolution string                `json:"resolution,omitempty"`
	From       agentsv1.RequestParty `json:"from"`
	To         agentsv1.RequestParty `json:"to"`
	MySide     agentsv1.Side         `json:"mySide"`
	WaitsForMe bool                  `json:"waitsForMe"`
	Plan       string                `json:"plan,omitempty"`
	Delivered  string                `json:"delivered,omitempty"`
	HandledIn  string                `json:"handledIn,omitempty"`
	Messages   []MessageOutput       `json:"messages,omitempty"`
}

// MessageOutput is one message of a request's thread. It mirrors
// agentsv1.RequestMessage with a plain time: metav1.Time embeds time.Time,
// which the tool schema inference refuses ("custom schema for embedded
// struct"), and that refusal made every tool call of the sidecar panic.
type MessageOutput struct {
	ID         string          `json:"id"`
	Side       agentsv1.Side   `json:"side"`
	Intent     agentsv1.Intent `json:"intent"`
	Text       string          `json:"text"`
	Options    []string        `json:"options,omitempty"`
	Chosen     string          `json:"chosen,omitempty"`
	ApprovedBy string          `json:"approvedBy,omitempty"`
	At         time.Time       `json:"at,omitzero"`
	Link       string          `json:"link,omitempty"`
	Accepts    string          `json:"accepts,omitempty"`
}

func messageOutputs(ms []agentsv1.RequestMessage) []MessageOutput {
	if len(ms) == 0 {
		return nil
	}
	out := make([]MessageOutput, 0, len(ms))
	for _, m := range ms {
		out = append(out, MessageOutput{
			ID: m.ID, Side: m.Side, Intent: m.Intent, Text: m.Text, Options: m.Options, Chosen: m.Chosen,
			ApprovedBy: m.ApprovedBy, At: m.At.Time, Link: m.Link, Accepts: m.Accepts,
		})
	}
	return out
}

func (s *Server) requestRead(ctx context.Context, _ *mcp.CallToolRequest, in RequestReadInput) (*mcp.CallToolResult, RequestOutput, error) {
	me, err := s.self(ctx)
	if err != nil {
		return nil, RequestOutput{}, err
	}
	r, side, err := s.myRequest(ctx, me, in.Request)
	if err != nil {
		return nil, RequestOutput{}, err
	}
	return nil, requestOutput(r, side), nil
}

// RequestsOutput lists a session's requests.
type RequestsOutput struct {
	Requests []RequestOutput `json:"requests"`
}

func (s *Server) requestsList(ctx context.Context, _ *mcp.CallToolRequest, _ CollabInput) (*mcp.CallToolResult, RequestsOutput, error) {
	me, err := s.self(ctx)
	if err != nil {
		return nil, RequestsOutput{}, err
	}
	list := &agentsv1.RequestList{}
	if err := s.Client.List(ctx, list, client.InNamespace(s.Namespace)); err != nil {
		return nil, RequestsOutput{}, fmt.Errorf("list requests: %w", err)
	}
	var mine []*agentsv1.Request
	var sides []agentsv1.Side
	for i := range list.Items {
		r := &list.Items[i]
		if side, ok := partyOf(me, r); ok {
			mine, sides = append(mine, r), append(sides, side)
		}
	}
	idx := make([]int, len(mine))
	for i := range idx {
		idx[i] = i
	}
	slices.SortStableFunc(idx, func(a, b int) int {
		if c := lastActivity(mine[b]).Compare(lastActivity(mine[a])); c != 0 {
			return c
		}
		return strings.Compare(mine[a].Name, mine[b].Name)
	})
	out := RequestsOutput{Requests: []RequestOutput{}}
	for _, i := range idx {
		v := requestOutput(mine[i], sides[i])
		v.Messages = nil // requests lists; request_read reads the thread
		out.Requests = append(out.Requests, v)
	}
	return nil, out, nil
}

func lastActivity(r *agentsv1.Request) (t time.Time) {
	t = r.CreationTimestamp.Time
	if n := len(r.Status.Messages); n > 0 && r.Status.Messages[n-1].At.After(t) {
		t = r.Status.Messages[n-1].At.Time
	}
	return t
}

func requestOutput(r *agentsv1.Request, side agentsv1.Side) RequestOutput {
	return RequestOutput{
		Name: r.Name, Title: r.Spec.Title, Kind: r.Spec.Kind, State: r.Status.State, Resolution: r.Status.Resolution,
		From: r.Spec.From, To: r.Spec.To, MySide: side, WaitsForMe: waitsFor(r, side),
		Plan: r.Status.Plan, Delivered: r.Status.Delivered, HandledIn: r.Status.HandledIn, Messages: messageOutputs(r.Status.Messages),
	}
}

// waitsFor reports whether the last word is the other side's and the
// thread is not over.
func waitsFor(r *agentsv1.Request, mine agentsv1.Side) bool {
	n := len(r.Status.Messages)
	if n == 0 || r.Status.State == agentsv1.StateClosed {
		return false
	}
	return r.Status.Messages[n-1].Side != mine
}

// checkDrafts runs the same checks the approving client will, plus the
// label length a card button can show.
func checkDrafts(p requests.DraftParams) error {
	for _, d := range p.Drafts {
		if utf8.RuneCountInString(d.Label) > draftLabelMax {
			return fmt.Errorf("label %q is longer than %d characters", d.Label, draftLabelMax)
		}
	}
	_, err := requests.DraftParamsFrom(p.Map())
	return err
}
