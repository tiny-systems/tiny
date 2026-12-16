package requests

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"k8s.io/apimachinery/pkg/util/validation"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
)

// DontSend is the card's answer that sends nothing.
const DontSend = "Don't send"

// Edited is what a message records as chosen when the person typed their
// own text instead of picking a draft.
const Edited = "edited"

// Limits the API server enforces too; checked here so a helper hears
// them when it drafts, not when its person approves.
const (
	maxTitle = 200
	maxText  = 4000
)

// Draft is one message a helper offers its person to send.
type Draft struct {
	// Label is the card's button for it.
	Label  string          `json:"label"`
	Intent agentsv1.Intent `json:"intent"`
	Text   string          `json:"text"`
	// Link is what a deliver points at, or the request a redirect names.
	Link string `json:"link,omitempty"`
}

// DraftParams are the params of a sendRequest action: everything the
// answering client needs to carry out the chosen draft.
type DraftParams struct {
	// Request is the request replied to; empty for an opener.
	Request string
	// Session is the drafting session.
	Session string
	// To, Kind and Title describe a new request (opener only).
	To    string
	Kind  agentsv1.RequestKind
	Title string
	// Proposal is the pending proposal when the draft was made. An accept
	// accepts this one, so a proposal replaced meanwhile is not accepted
	// unread.
	Proposal  string
	Drafts    []Draft
	Suggested string
}

// Param keys of a sendRequest action.
const (
	paramRequest   = "request"
	paramSession   = "session"
	paramTo        = "to"
	paramKind      = "kind"
	paramTitle     = "title"
	paramProposal  = "proposal"
	paramDrafts    = "drafts"
	paramSuggested = "suggested"
)

var intents = []agentsv1.Intent{
	agentsv1.IntentComment, agentsv1.IntentPropose, agentsv1.IntentAccept, agentsv1.IntentAnswer,
	agentsv1.IntentDeliver, agentsv1.IntentReopen, agentsv1.IntentDecline, agentsv1.IntentRedirect,
}

var kinds = []agentsv1.RequestKind{agentsv1.RequestBug, agentsv1.RequestFeature, agentsv1.RequestQuestion}

// Opener reports whether the draft starts a new request.
func (p DraftParams) Opener() bool { return p.Request == "" }

// Map renders the params for a Question's action.
func (p DraftParams) Map() map[string]string {
	m := map[string]string{}
	set := func(k, v string) {
		if v != "" {
			m[k] = v
		}
	}
	set(paramRequest, p.Request)
	set(paramSession, p.Session)
	set(paramTo, p.To)
	set(paramKind, string(p.Kind))
	set(paramTitle, p.Title)
	set(paramProposal, p.Proposal)
	set(paramSuggested, p.Suggested)
	raw, _ := json.Marshal(p.Drafts) // a slice of plain strings always marshals
	m[paramDrafts] = string(raw)
	return m
}

// DraftParamsFrom reads and checks a sendRequest action's params.
func DraftParamsFrom(m map[string]string) (DraftParams, error) {
	p := DraftParams{
		Request:   m[paramRequest],
		Session:   m[paramSession],
		To:        m[paramTo],
		Kind:      agentsv1.RequestKind(m[paramKind]),
		Title:     m[paramTitle],
		Proposal:  m[paramProposal],
		Suggested: m[paramSuggested],
	}
	if raw := m[paramDrafts]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &p.Drafts); err != nil {
			return p, fmt.Errorf("drafts are not valid JSON: %w", err)
		}
	}
	return p, p.check()
}

// reservedAnswer reports whether a label would be read as a card answer
// word (allow, yes, deny) rather than as a draft.
func reservedAnswer(label string) bool {
	for _, w := range []string{agentsv1.AnswerAllow, agentsv1.AnswerYes, agentsv1.AnswerDeny} {
		if strings.EqualFold(label, w) {
			return true
		}
	}
	return false
}

// webLink reports whether link is an absolute http(s) URL with a host. A
// link opens on the other person's machine, so no other scheme passes.
func webLink(link string) bool {
	u, err := url.Parse(link)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// checkLink: a redirect names the request that took over (an object
// name); any other link is a web address.
func (d Draft) checkLink() error {
	switch {
	case d.Link == "":
		return nil
	case strings.ContainsFunc(d.Link, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }):
		return fmt.Errorf("draft %q has a link with whitespace or a control character", d.Label)
	case d.Intent == agentsv1.IntentRedirect:
		if len(validation.IsDNS1123Subdomain(d.Link)) > 0 {
			return fmt.Errorf("draft %q has link %q: a redirect's link is the name of the request that took over", d.Label, d.Link)
		}
	case !webLink(d.Link):
		return fmt.Errorf("draft %q has link %q: a link must be a full http:// or https:// address", d.Label, d.Link)
	}
	return nil
}

func (p DraftParams) check() error {
	if p.Session == "" {
		return fmt.Errorf("a draft names the session that drafted it")
	}
	if len(p.Drafts) == 0 {
		return fmt.Errorf("a draft offers at least one message")
	}
	if len(p.Drafts) > MaxOptions {
		return fmt.Errorf("a card offers at most %d drafts, got %d", MaxOptions, len(p.Drafts))
	}
	seen := map[string]bool{}
	for _, d := range p.Drafts {
		switch {
		case strings.TrimSpace(d.Label) == "":
			return fmt.Errorf("a draft's label is empty")
		case d.Label == DontSend || d.Label == Edited || reservedAnswer(d.Label):
			return fmt.Errorf("the label %q is reserved", d.Label)
		case strings.ContainsFunc(d.Label, unicode.IsControl) || strings.ContainsAny(d.Label, "[]"):
			return fmt.Errorf("the label %q has a control character, '[' or ']'", d.Label)
		case seen[d.Label]:
			return fmt.Errorf("the label %q is used twice", d.Label)
		case !slices.Contains(intents, d.Intent):
			return fmt.Errorf("draft %q has unknown intent %q", d.Label, d.Intent)
		case strings.TrimSpace(d.Text) == "":
			return fmt.Errorf("draft %q has no text", d.Label)
		case utf8.RuneCountInString(d.Text) > maxText:
			return fmt.Errorf("draft %q is longer than %d characters; put long material behind a link", d.Label, maxText)
		}
		if err := d.checkLink(); err != nil {
			return err
		}
		seen[d.Label] = true
	}
	if !seen[p.Suggested] {
		return fmt.Errorf("the suggested draft %q is not one of the drafts", p.Suggested)
	}
	if !p.Opener() {
		if p.To != "" || p.Kind != "" || p.Title != "" {
			return fmt.Errorf("a reply needs no title, kind or target: request %s has them", p.Request)
		}
		return nil
	}
	switch {
	case p.To == "":
		return fmt.Errorf("a new request names the session it goes to")
	case !slices.Contains(kinds, p.Kind):
		return fmt.Errorf("a new request's kind is bug, feature or question, not %q", p.Kind)
	case strings.TrimSpace(p.Title) == "":
		return fmt.Errorf("a new request needs a title")
	case utf8.RuneCountInString(p.Title) > maxTitle:
		return fmt.Errorf("a title is at most %d characters", maxTitle)
	}
	return nil
}

// Pick turns a card's answer into the message to send. send is false for
// "Don't send", a plain deny (any case) and blank text. A draft's label picks that draft; a
// plain allow picks the suggested one; any other text is the person's own
// words, sent with the suggested draft's intent and link.
func (p DraftParams) Pick(answer string) (d Draft, chosen string, send bool) {
	if answer == DontSend {
		return Draft{}, "", false
	}
	// An exact label wins over the answer words.
	for _, d := range p.Drafts {
		if d.Label == answer {
			return d, d.Label, true
		}
	}
	// Then the answer words, whatever their case; an edit with no words
	// is no message.
	switch {
	case strings.TrimSpace(answer) == "", strings.EqualFold(answer, agentsv1.AnswerDeny):
		return Draft{}, "", false
	}
	suggested := p.Suggested
	if strings.EqualFold(answer, agentsv1.AnswerAllow) || strings.EqualFold(answer, agentsv1.AnswerYes) {
		answer = suggested
	}
	for _, d := range p.Drafts {
		if d.Label == answer {
			return d, d.Label, true
		}
	}
	for _, d := range p.Drafts {
		if d.Label == suggested {
			d.Text = answer
			return d, Edited, true
		}
	}
	return Draft{}, "", false
}
