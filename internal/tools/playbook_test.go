package tools

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	tinyv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/config"
	"github.com/tiny-systems/tiny/internal/playbook"
)

const councilLead = "s-lead"

// runServer is a council run: lead s-lead and agent seats s-0..s-(n-1).
// The server acts as session `as`.
func runServer(t *testing.T, as string, seats int, rounds int32) *Server {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := tinyv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	src, err := config.Playbooks.ReadFile("playbooks/council.yaml")
	if err != nil {
		t.Fatal(err)
	}
	run := &tinyv1.PlaybookRun{Name: "council", Input: "Underscores?", Definition: string(src),
		StartedAt: metav1.Now(), MaxMinutes: 30, Quorum: 3, Rounds: rounds}
	objs := make([]client.Object, 0, seats+2)
	for i := range seats {
		name := fmt.Sprintf("s-%d", i)
		run.Seats = append(run.Seats, tinyv1.RunSeat{Name: name, Role: "member", Agent: "claude", Weight: 1})
		objs = append(objs, &tinyv1.Session{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "agents",
			Labels: map[string]string{playbook.RunLabel: councilLead, playbook.RoleLabel: playbook.RoleSeat, playbook.RunLeadLabel: councilLead}}})
	}
	objs = append(objs, &tinyv1.Session{ObjectMeta: metav1.ObjectMeta{Name: councilLead, Namespace: "agents",
		Labels: map[string]string{playbook.RunLabel: councilLead, playbook.RoleLabel: playbook.RoleLead}},
		Spec: tinyv1.SessionSpec{Playbook: run}},
		&tinyv1.Session{ObjectMeta: metav1.ObjectMeta{Name: "outsider", Namespace: "agents"}})
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).WithStatusSubresource(objs...).Build()
	t.Setenv("TINY_SESSION_NAME", as)
	return &Server{Client: c, Namespace: "agents", PollInterval: 10 * time.Millisecond}
}

func session(t *testing.T, s *Server, name string) *tinyv1.Session {
	t.Helper()
	se := &tinyv1.Session{}
	if err := s.Client.Get(context.Background(), client.ObjectKey{Namespace: "agents", Name: name}, se); err != nil {
		t.Fatal(err)
	}
	return se
}

func vote(t *testing.T, s *Server, seat, decision string) {
	t.Helper()
	_ = os.Setenv("TINY_SESSION_NAME", seat)
	if _, _, err := s.submitVerdict(context.Background(), nil, VerdictInput{Decision: decision, Confidence: 80}); err != nil {
		t.Fatalf("%s votes %s: %v", seat, decision, err)
	}
}

func TestSubmitVerdictValidates(t *testing.T) {
	s := runServer(t, "s-0", 3, 0)
	ctx := context.Background()
	if _, _, err := s.submitVerdict(ctx, nil, VerdictInput{Decision: "lgtm", Confidence: 80}); err == nil || !strings.Contains(err.Error(), "yes, no") {
		t.Errorf("unknown option: %v", err)
	}
	if _, _, err := s.submitVerdict(ctx, nil, VerdictInput{Decision: "yes", Confidence: 120}); err == nil {
		t.Error("confidence 120 accepted")
	}
	lead := session(t, s, councilLead)
	lead.Status.Run = &tinyv1.RunState{Round: 1}
	if err := s.Client.Status().Update(ctx, lead); err != nil {
		t.Fatal(err)
	}
	in := VerdictInput{Decision: "yes", Confidence: 70, Findings: []FindingInput{{File: "a.go", Line: 3, Problem: "names\x1b[31m clash"}}}
	if _, _, err := s.submitVerdict(ctx, nil, in); err != nil {
		t.Fatal(err)
	}
	v := session(t, s, "s-0").Status.Verdict
	if v == nil || v.Decision != "yes" || v.Round != 1 || len(v.Findings) != 1 || strings.ContainsRune(v.Findings[0].Problem, 0x1b) {
		t.Errorf("verdict %+v", v)
	}
}

func TestSubmitVerdictOnlySeats(t *testing.T) {
	s := runServer(t, "outsider", 3, 0)
	if _, _, err := s.submitVerdict(context.Background(), nil, VerdictInput{Decision: "yes", Confidence: 50}); err == nil ||
		!strings.Contains(err.Error(), "only seats in a playbook run can submit a verdict") {
		t.Errorf("err = %v", err)
	}
}

func TestSubmitVerdictAfterRunEnded(t *testing.T) {
	s := runServer(t, "s-0", 3, 0)
	lead := session(t, s, councilLead)
	lead.Status.Run = &tinyv1.RunState{Outcome: "decided"}
	if err := s.Client.Status().Update(context.Background(), lead); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.submitVerdict(context.Background(), nil, VerdictInput{Decision: "yes", Confidence: 50}); err == nil ||
		!strings.Contains(err.Error(), "the run has ended") {
		t.Errorf("err = %v", err)
	}
}

func TestRunStatusCounts(t *testing.T) {
	s := runServer(t, councilLead, 3, 0)
	for i := range 3 {
		vote(t, s, fmt.Sprintf("s-%d", i), "yes")
	}
	_ = os.Setenv("TINY_SESSION_NAME", councilLead)
	_, out, err := s.runStatus(context.Background(), nil, RunStatusInput{})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Decided || out.Decision != "yes" || !strings.Contains(out.Summary, "decided: yes") {
		t.Errorf("status %+v", out)
	}
	_ = os.Setenv("TINY_SESSION_NAME", "s-0")
	if _, _, err := s.runStatus(context.Background(), nil, RunStatusInput{}); err == nil {
		t.Error("a seat read the tally")
	}
}

func TestRunFinishWritesOutcome(t *testing.T) {
	s := runServer(t, councilLead, 2, 0)
	vote(t, s, "s-0", "yes")
	vote(t, s, "s-1", "no")
	_ = os.Setenv("TINY_SESSION_NAME", councilLead)
	if _, _, err := s.runFinish(context.Background(), nil, FinishInput{Summary: "Split evenly."}); err != nil {
		t.Fatal(err)
	}
	r := session(t, s, councilLead).Status.Run
	if r == nil || r.Outcome != "no-decision" || r.Decision != "" || r.Summary != "Split evenly." {
		t.Errorf("run %+v", r)
	}
	if _, _, err := s.runFinish(context.Background(), nil, FinishInput{Summary: "again"}); err == nil {
		t.Error("finished twice")
	}
}

func TestSeatCannotSpawnOrMessageOthers(t *testing.T) {
	s := runServer(t, "s-0", 3, 0)
	ctx := context.Background()
	if _, _, err := s.sessionCreate(ctx, nil, CreateInput{Task: "help me"}); err == nil || !strings.Contains(err.Error(), "seat") {
		t.Errorf("seat spawned: %v", err)
	}
	if _, _, err := s.playbookRun(ctx, nil, PlaybookRunInput{Name: "council", Input: "x"}); err == nil {
		t.Error("seat started a run")
	}
	if _, _, err := s.sessionSend(ctx, nil, SendInput{To: "s-1", Text: "what did you vote?"}); err == nil ||
		!strings.Contains(err.Error(), "seats can only message their run's lead (s-lead)") {
		t.Errorf("seat messaged a seat: %v", err)
	}
	if _, _, err := s.sessionSend(ctx, nil, SendInput{To: councilLead, Text: "question about the brief"}); err != nil {
		t.Errorf("seat to lead: %v", err)
	}
}

func TestRunCaps(t *testing.T) {
	s := runServer(t, councilLead, 2, 1) // cap 2 × (1+1) = 4
	ctx := context.Background()
	for i := range 4 {
		if _, _, err := s.sessionSend(ctx, nil, SendInput{To: fmt.Sprintf("s-%d", i%2), Text: "rebuttal"}); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	if _, _, err := s.sessionSend(ctx, nil, SendInput{To: "s-0", Text: "one more"}); err == nil || !strings.Contains(err.Error(), "this run's message budget") {
		t.Errorf("5th: %v", err)
	}
	if r := session(t, s, councilLead).Status.Run; r == nil || r.Round != 1 {
		t.Errorf("round not advanced: %+v", r)
	}

	big := runServer(t, councilLead, 7, 1) // cap 14, beyond the hourly 12
	for i := range 13 {
		if _, _, err := big.sessionSend(ctx, nil, SendInput{To: fmt.Sprintf("s-%d", i%7), Text: "rebuttal"}); err != nil {
			t.Fatalf("send %d hit a cap: %v", i, err)
		}
	}

	seat := runServer(t, "s-0", 2, 1)
	for i := range 3 {
		if _, _, err := seat.sessionSend(ctx, nil, SendInput{To: councilLead, Text: "q"}); err != nil {
			t.Fatalf("seat send %d: %v", i, err)
		}
	}
	if _, _, err := seat.sessionSend(ctx, nil, SendInput{To: councilLead, Text: "q"}); err == nil {
		t.Error("seat sent a 4th message to its lead")
	}
}

func TestPlaybookRunParksQuestion(t *testing.T) {
	s := runServer(t, "outsider", 1, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, _, _ = s.playbookRun(ctx, nil, PlaybookRunInput{Name: "review-panel", Input: "o/r#212"})
	qs := &tinyv1.QuestionList{}
	if err := s.Client.List(context.Background(), qs); err != nil {
		t.Fatal(err)
	}
	if len(qs.Items) != 1 {
		t.Fatalf("%d questions", len(qs.Items))
	}
	q := qs.Items[0]
	if q.Spec.Action == nil || q.Spec.Action.Type != tinyv1.ActionRunPlaybook || q.Spec.Action.Params["playbook"] != "review-panel" {
		t.Errorf("action %+v", q.Spec.Action)
	}
	if !strings.Contains(q.Spec.Text, "4 agents (Claude Opus, Codex, Gemini, Claude Sonnet) and 1 teammate seat") {
		t.Errorf("text %q", q.Spec.Text)
	}
}

func TestAddSeatsParksQuestion(t *testing.T) {
	s := runServer(t, councilLead, 3, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, _, _ = s.playbookAddSeats(ctx, nil, AddSeatsInput{N: 2, Reason: "split vote"})
	qs := &tinyv1.QuestionList{}
	_ = s.Client.List(context.Background(), qs)
	if len(qs.Items) != 1 || qs.Items[0].Spec.Action.Type != tinyv1.ActionAddSeats || qs.Items[0].Spec.Action.Params["n"] != "2" {
		t.Fatalf("questions %+v", qs.Items)
	}
}

// The lead's roster is written last; until then its run tools wait.
func TestLeadWaitsForRoster(t *testing.T) {
	s := runServer(t, councilLead, 3, 0)
	ctx := context.Background()
	l := session(t, s, councilLead)
	delete(l.Labels, playbook.RunLabel)
	if err := s.Client.Update(ctx, l); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.runStatus(ctx, nil, RunStatusInput{}); err == nil || !strings.Contains(err.Error(), "still being set up") {
		t.Errorf("run_status: %v", err)
	}
	if _, _, err := s.runFinish(ctx, nil, FinishInput{Summary: "done"}); err == nil || !strings.Contains(err.Error(), "still being set up") {
		t.Errorf("run_finish: %v", err)
	}
}

func TestVerdictOncePerRound(t *testing.T) {
	s := runServer(t, "s-0", 3, 1)
	ctx := context.Background()
	if _, _, err := s.submitVerdict(ctx, nil, VerdictInput{Decision: "yes", Confidence: 60}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.submitVerdict(ctx, nil, VerdictInput{Decision: "no", Confidence: 60}); err == nil || !strings.Contains(err.Error(), "already voted in this round") {
		t.Errorf("second vote in round 0: %v", err)
	}
	lead := session(t, s, councilLead)
	lead.Status.Run = &tinyv1.RunState{Round: 1}
	_ = s.Client.Status().Update(ctx, lead)
	if _, _, err := s.submitVerdict(ctx, nil, VerdictInput{Decision: "no", Confidence: 60}); err != nil {
		t.Errorf("revision after the rebuttal: %v", err)
	}
}

func TestSpawnRefusedWhenSessionUnknown(t *testing.T) {
	s := runServer(t, "s-missing", 1, 0)
	if _, _, err := s.sessionCreate(context.Background(), nil, CreateInput{Task: "x"}); err == nil {
		t.Error("a session tiny can't read was allowed to spawn")
	}
}
