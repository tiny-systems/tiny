package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/playbook"
)

/* Playbook runs, from inside the pods. The client that started the run
   wrote the roster and the rules into the lead's spec with a human's
   credentials; these tools read them from there, write only the calling
   session's own status, and park anything that acts as a question. */

func (s *Server) self(ctx context.Context) (*agentsv1.Session, error) {
	name := s.sessionFor(ctx).Name
	if name == "" {
		return nil, fmt.Errorf("cannot determine which session this is")
	}
	se := &agentsv1.Session{}
	if err := s.Client.Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: name}, se); err != nil {
		return nil, fmt.Errorf("read this session: %w", err)
	}
	return se, nil
}

func isSeat(se *agentsv1.Session) bool { return se.Labels[playbook.RoleLabel] == playbook.RoleSeat }

func isLead(se *agentsv1.Session) bool {
	return se.Labels[playbook.RoleLabel] == playbook.RoleLead && se.Spec.Playbook != nil
}

// leadReady refuses a lead whose run is still being set up: the client
// writes the roster and the run label last, after every seat started.
func leadReady(se *agentsv1.Session, what string) error {
	if !isLead(se) {
		return fmt.Errorf("only the lead of a playbook run can %s", what)
	}
	if se.Labels[playbook.RunLabel] != se.Name {
		return fmt.Errorf("the run is still being set up (its seats are starting); try again in a minute")
	}
	return nil
}

// leadOf reads a seat's lead and its playbook.
func (s *Server) leadOf(ctx context.Context, seat *agentsv1.Session) (*agentsv1.Session, *playbook.Playbook, error) {
	name := seat.Labels[playbook.RunLeadLabel]
	lead := &agentsv1.Session{}
	if err := s.Client.Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: name}, lead); err != nil || lead.Spec.Playbook == nil {
		return nil, nil, fmt.Errorf("the run has ended: its lead %s is gone", name)
	}
	p, err := playbook.Parse([]byte(lead.Spec.Playbook.Definition))
	if err != nil {
		return nil, nil, fmt.Errorf("the run's playbook can't be read: %w", err)
	}
	return lead, p, nil
}

// FindingInput is one problem a seat found.
type FindingInput struct {
	File    string `json:"file,omitempty" jsonschema:"File the problem is in, relative to the repository."`
	Line    int32  `json:"line,omitempty" jsonschema:"Line number, if there is one."`
	Problem string `json:"problem" jsonschema:"The problem in one or two sentences."`
}

// VerdictInput is a seat's vote.
type VerdictInput struct {
	Decision   string         `json:"decision" jsonschema:"One of the options your brief lists."`
	Confidence int32          `json:"confidence" jsonschema:"How sure you are, 0 to 100."`
	Findings   []FindingInput `json:"findings,omitempty" jsonschema:"What you found, at most 30."`
}

// VerdictOutput confirms the vote.
type VerdictOutput struct {
	Result string `json:"result"`
}

func (s *Server) submitVerdict(ctx context.Context, _ *mcp.CallToolRequest, in VerdictInput) (*mcp.CallToolResult, VerdictOutput, error) {
	me, err := s.self(ctx)
	if err != nil {
		return nil, VerdictOutput{}, err
	}
	if !isSeat(me) {
		return nil, VerdictOutput{}, fmt.Errorf("only seats in a playbook run can submit a verdict")
	}
	lead, p, err := s.leadOf(ctx, me)
	if err != nil {
		return nil, VerdictOutput{}, err
	}
	if playbook.RunOver(lead, time.Now()) {
		return nil, VerdictOutput{}, fmt.Errorf("the run has ended; your verdict wasn't recorded")
	}
	decision := strings.ToLower(strings.TrimSpace(in.Decision))
	if !slices.Contains(p.Verdict.Options, decision) {
		return nil, VerdictOutput{}, fmt.Errorf("decision %q: use one of %s", in.Decision, strings.Join(p.Verdict.Options, ", "))
	}
	if in.Confidence < 0 || in.Confidence > 100 {
		return nil, VerdictOutput{}, fmt.Errorf("confidence %d: from 0 to 100", in.Confidence)
	}
	if len(in.Findings) > 30 {
		return nil, VerdictOutput{}, fmt.Errorf("%d findings; keep the 30 that matter most", len(in.Findings))
	}
	v := &agentsv1.Verdict{Decision: decision, Confidence: in.Confidence, At: metav1.Now()}
	if lead.Status.Run != nil {
		v.Round = lead.Status.Run.Round
	}
	if old := me.Status.Verdict; old != nil && old.Round >= v.Round {
		return nil, VerdictOutput{}, fmt.Errorf("you already voted in this round (%s); you can revise after your lead sends the other side's points", old.Decision)
	}
	for _, f := range in.Findings {
		problem := clip(strings.TrimSpace(stripControlKeepNewlines(f.Problem)), 2000)
		if problem == "" {
			continue
		}
		v.Findings = append(v.Findings, agentsv1.Finding{File: clip(stripControlKeepNewlines(f.File), 512), Line: max(f.Line, 0), Problem: problem})
	}
	if err := s.updateOwnStatus(ctx, me.Name, func(se *agentsv1.Session) { se.Status.Verdict = v }); err != nil {
		return nil, VerdictOutput{}, fmt.Errorf("record the verdict: %w", err)
	}
	return nil, VerdictOutput{Result: fmt.Sprintf("recorded: %s (confidence %d, %d findings). Your lead %s may send you "+
		"the other side's points; you can submit a revised verdict then.", decision, in.Confidence, len(v.Findings), lead.Name)}, nil
}

func (s *Server) updateOwnStatus(ctx context.Context, name string, mutate func(*agentsv1.Session)) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		se := &agentsv1.Session{}
		if err := s.Client.Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: name}, se); err != nil {
			return err
		}
		mutate(se)
		return s.Client.Status().Update(ctx, se)
	})
}

// RunStatusInput takes nothing.
type RunStatusInput struct{}

// SeatLine is one seat in run_status.
type SeatLine struct {
	Name       string `json:"name"`
	Role       string `json:"role"`
	Assistant  string `json:"assistant,omitempty"`
	Human      bool   `json:"human,omitempty"`
	State      string `json:"state"`
	Decision   string `json:"decision,omitempty"`
	Confidence int32  `json:"confidence,omitempty"`
	Findings   int    `json:"findings,omitempty"`
}

// RunStatusOutput is the tally as code counts it.
type RunStatusOutput struct {
	Summary  string           `json:"summary"`
	Seats    []SeatLine       `json:"seats"`
	Votes    map[string]int32 `json:"votes"`
	Quorum   int32            `json:"quorum"`
	Decided  bool             `json:"decided"`
	Decision string           `json:"decision,omitempty"`
	Open     bool             `json:"open"`
	Over     bool             `json:"over"`
	Findings string           `json:"findings,omitempty"`
}

func (s *Server) countRun(ctx context.Context, lead *agentsv1.Session) (playbook.Tally, *playbook.Playbook, error) {
	run := *lead.Spec.Playbook
	p, err := playbook.Parse([]byte(run.Definition))
	if err != nil {
		return playbook.Tally{}, nil, fmt.Errorf("the run's playbook can't be read: %w", err)
	}
	var seats []agentsv1.Session
	var qs []agentsv1.Question
	for _, seat := range run.Seats {
		key := client.ObjectKey{Namespace: s.Namespace, Name: seat.Name}
		if seat.Human {
			q := &agentsv1.Question{}
			if s.Client.Get(ctx, key, q) == nil {
				qs = append(qs, *q)
			}
			continue
		}
		se := &agentsv1.Session{}
		if s.Client.Get(ctx, key, se) == nil && se.Labels[playbook.RunLabel] == lead.Name {
			seats = append(seats, *se)
		}
	}
	return playbook.Count(run, p.Verdict.Options, seats, qs, time.Now()), p, nil
}

func (s *Server) runStatus(ctx context.Context, _ *mcp.CallToolRequest, _ RunStatusInput) (*mcp.CallToolResult, RunStatusOutput, error) {
	me, err := s.self(ctx)
	if err != nil {
		return nil, RunStatusOutput{}, err
	}
	if err := leadReady(me, "read its tally"); err != nil {
		return nil, RunStatusOutput{}, err
	}
	t, _, err := s.countRun(ctx, me)
	if err != nil {
		return nil, RunStatusOutput{}, err
	}
	out := RunStatusOutput{Votes: t.Votes, Quorum: t.Quorum, Decided: t.Decided, Decision: t.Decision, Open: t.Open,
		Over: playbook.RunOver(me, time.Now())}
	var lines, findings []string
	for _, r := range t.Seats {
		l := SeatLine{Name: r.Name, Role: r.Role, Human: r.Human, State: string(r.State), Decision: r.Decision,
			Confidence: r.Confidence, Findings: len(r.Findings)}
		if !r.Human {
			l.Assistant = playbook.DisplayName(r.Agent + modelSuffix(r.Model))
		}
		out.Seats = append(out.Seats, l)
		who := l.Assistant
		if r.Human {
			who = "teammate"
		}
		lines = append(lines, fmt.Sprintf("%s (%s, %s): %s %s", r.Name, r.Role, who, r.State, r.Decision))
		for _, f := range r.Findings {
			findings = append(findings, fmt.Sprintf("- [%s, %s] %s:%d %s", r.Name, r.Decision, f.File, f.Line, f.Problem))
		}
	}
	verdict := "no decision yet"
	switch {
	case t.Decided:
		verdict = "decided: " + t.Decision
	case !t.Open:
		verdict = "no decision: every seat is in and no option has the quorum alone"
	}
	votes, _ := json.Marshal(t.Votes)
	out.Summary = fmt.Sprintf("%s\nvotes %s, quorum %d; %s", strings.Join(lines, "\n"), votes, t.Quorum, verdict)
	out.Findings = clip(strings.Join(findings, "\n"), 20000)
	return nil, out, nil
}

// FinishInput ends a run.
type FinishInput struct {
	Summary string `json:"summary" jsonschema:"What the seats agree on and where they differ, in a few sentences. Don't pick a side the votes didn't pick."`
	Comment string `json:"comment,omitempty" jsonschema:"For playbooks that end with a PR comment: the comment to propose. The operator approves it before it's posted."`
}

// FinishOutput reports the outcome.
type FinishOutput struct {
	Outcome  string `json:"outcome"`
	Decision string `json:"decision,omitempty"`
	Result   string `json:"result"`
}

func (s *Server) runFinish(ctx context.Context, _ *mcp.CallToolRequest, in FinishInput) (*mcp.CallToolResult, FinishOutput, error) {
	me, err := s.self(ctx)
	if err != nil {
		return nil, FinishOutput{}, err
	}
	if err := leadReady(me, "finish it"); err != nil {
		return nil, FinishOutput{}, err
	}
	if me.Status.Run != nil && me.Status.Run.Outcome != "" {
		return nil, FinishOutput{}, fmt.Errorf("the run already ended (%s)", me.Status.Run.Outcome)
	}
	summary := clip(strings.TrimSpace(stripControlKeepNewlines(in.Summary)), 8000)
	if summary == "" {
		return nil, FinishOutput{}, fmt.Errorf("summary is required")
	}
	t, p, err := s.countRun(ctx, me)
	if err != nil {
		return nil, FinishOutput{}, err
	}
	out := FinishOutput{Outcome: "no-decision"}
	if t.Decided {
		out.Outcome, out.Decision = "decided", t.Decision
	}
	comment := clip(strings.TrimSpace(stripControlKeepNewlines(in.Comment)), 8000)
	if err := s.updateOwnStatus(ctx, me.Name, func(se *agentsv1.Session) {
		r := se.Status.Run
		if r == nil {
			r = &agentsv1.RunState{}
		}
		r.Outcome, r.Decision, r.Summary, r.Comment = out.Outcome, out.Decision, summary, comment
		se.Status.Run = r
	}); err != nil {
		return nil, FinishOutput{}, fmt.Errorf("record the outcome: %w", err)
	}
	out.Result = fmt.Sprintf("run finished: %s %s (votes %v, quorum %d). The seats stop now.", out.Outcome, out.Decision, t.Votes, t.Quorum)
	if p.Ending == playbook.EndingComment && comment != "" {
		q, err := s.createQuestion(ctx, agentsv1.QuestionSpec{
			Text:    fmt.Sprintf("Post this comment on %s for the %s run?\n\n%s", me.Spec.Playbook.Input, p.Name, comment),
			Options: []string{agentsv1.AnswerAllow, agentsv1.AnswerDeny},
			Session: s.sessionFor(ctx), Reason: ReasonTool,
			Action: &agentsv1.QuestionAction{Type: agentsv1.ActionPostComment, Params: map[string]string{"run": me.Name}},
		})
		if err != nil {
			return nil, out, fmt.Errorf("the run finished, but proposing the comment failed: %w", err)
		}
		out.Result += fmt.Sprintf(" The comment waits for the operator's approval (question %s).", q.Name)
	}
	return nil, out, nil
}

// PlaybookRunInput starts a run.
type PlaybookRunInput struct {
	Name   string `json:"name" jsonschema:"The playbook, e.g. review-panel, dispute or council."`
	Input  string `json:"input" jsonschema:"What the run is about: a PR (owner/repo#123 or its URL) or the question in plain words."`
	Seats  int    `json:"seats,omitempty" jsonschema:"Agent seats, if not the playbook's number."`
	Quorum int    `json:"quorum,omitempty" jsonschema:"Votes the winning option needs, if not the playbook's."`
}

// PlaybookRunOutput is the run that started.
type PlaybookRunOutput struct {
	Result string `json:"result"`
}

func (s *Server) playbookRun(ctx context.Context, _ *mcp.CallToolRequest, in PlaybookRunInput) (*mcp.CallToolResult, PlaybookRunOutput, error) {
	me, err := s.self(ctx)
	if err != nil {
		return nil, PlaybookRunOutput{}, err
	}
	if isSeat(me) {
		return nil, PlaybookRunOutput{}, fmt.Errorf("seats in a playbook run can't start runs")
	}
	name := strings.TrimSpace(in.Name)
	if strings.TrimSpace(in.Input) == "" || len(in.Input) > 8000 {
		return nil, PlaybookRunOutput{}, fmt.Errorf("input is required, at most 8000 characters")
	}
	if in.Seats < 0 || in.Seats > playbook.MaxSeats || in.Quorum < 0 || in.Quorum > 10*playbook.MaxSeats {
		return nil, PlaybookRunOutput{}, fmt.Errorf("seats between 1 and %d", playbook.MaxSeats)
	}
	// Sessions can't read the greenhouse's own playbooks; a name the
	// library lacks goes to the operator's client, which can.
	text := fmt.Sprintf("Session %s wants to run playbook %s on %q (a team playbook: the seats are checked when you allow it).",
		orUnknown(me.Name), name, clip(in.Input, 200))
	if p, _, err := playbook.Find(nil, name); err == nil {
		applied, err := p.Apply(playbook.Options{Seats: in.Seats, Quorum: in.Quorum})
		if err != nil {
			return nil, PlaybookRunOutput{}, err
		}
		text = fmt.Sprintf("Session %s asks: %s.", orUnknown(me.Name), playbook.Describe(applied, in.Input))
	}
	result, err := s.requestAction(ctx, s.sessionFor(ctx), text+" Allow?", agentsv1.QuestionAction{
		Type: agentsv1.ActionRunPlaybook,
		Params: map[string]string{"playbook": name, "input": in.Input,
			"seats": strconv.Itoa(in.Seats), "quorum": strconv.Itoa(in.Quorum)},
	})
	if err != nil {
		return nil, PlaybookRunOutput{}, err
	}
	return nil, PlaybookRunOutput{Result: result}, nil
}

// AddSeatsInput asks for more opinions.
type AddSeatsInput struct {
	N      int    `json:"n" jsonschema:"How many agent seats to add."`
	Reason string `json:"reason" jsonschema:"Why more opinions would help, for the operator."`
}

func (s *Server) playbookAddSeats(ctx context.Context, _ *mcp.CallToolRequest, in AddSeatsInput) (*mcp.CallToolResult, PlaybookRunOutput, error) {
	me, err := s.self(ctx)
	if err != nil {
		return nil, PlaybookRunOutput{}, err
	}
	if err := leadReady(me, "ask for more seats"); err != nil {
		return nil, PlaybookRunOutput{}, err
	}
	if playbook.RunOver(me, time.Now()) {
		return nil, PlaybookRunOutput{}, fmt.Errorf("the run is over")
	}
	if in.N < 1 || len(me.Spec.Playbook.Seats)+in.N > playbook.MaxSeats {
		return nil, PlaybookRunOutput{}, fmt.Errorf("n %d: the run has %d seats and can have at most %d", in.N, len(me.Spec.Playbook.Seats), playbook.MaxSeats)
	}
	reason := clip(strings.TrimSpace(stripControlKeepNewlines(in.Reason)), 1000)
	text := fmt.Sprintf("Lead %s wants %d more agent seats for its %s run: %s. They run until the run ends. Allow?",
		me.Name, in.N, me.Spec.Playbook.Name, reason)
	result, err := s.requestAction(ctx, s.sessionFor(ctx), text, agentsv1.QuestionAction{
		Type:   agentsv1.ActionAddSeats,
		Params: map[string]string{"run": me.Name, "n": strconv.Itoa(in.N), paramReason: reason},
	})
	if err != nil {
		return nil, PlaybookRunOutput{}, err
	}
	return nil, PlaybookRunOutput{Result: result + ". Call run_status; the new seats vote like the others."}, nil
}

// paramReason is the add-seats question's reason parameter.
const paramReason = "reason"

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}

func modelSuffix(m string) string {
	if m == "" {
		return ""
	}
	return ":" + m
}
