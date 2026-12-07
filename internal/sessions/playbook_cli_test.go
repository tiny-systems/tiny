package sessions

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/playbook"
	"github.com/tiny-systems/tiny/internal/workload"
)

// The tally people see comes from the seats, whatever the lead narrates.
func TestRunTallyIgnoresTheLeadsNarration(t *testing.T) {
	stubFetch(t)
	s, c, _ := runStore(t, "64Gi", nil)
	ctx := t.Context()
	lead, err := startPanel(t, s, playbook.Options{})
	if err != nil {
		t.Fatal(err)
	}
	seats := &agentsv1.SessionList{}
	_ = c.List(ctx, seats, client.MatchingLabels{playbook.RoleLabel: playbook.RoleSeat})
	for i := range seats.Items[:3] {
		se := &seats.Items[i]
		se.Status.Verdict = &agentsv1.Verdict{Decision: "approve", Confidence: 90, At: metav1.Now()}
		if err := c.Status().Update(ctx, se); err != nil {
			t.Fatal(err)
		}
	}
	l := &agentsv1.Session{}
	_ = c.Get(ctx, client.ObjectKey{Namespace: "agents", Name: lead}, l)
	l.Status.Run = &agentsv1.RunState{Outcome: "decided", Decision: "reject", Summary: "Rejected."}
	_ = c.Status().Update(ctx, l)
	tally, got, err := s.RunTally(ctx, lead)
	if err != nil {
		t.Fatal(err)
	}
	if !tally.Decided || tally.Decision != "approve" || got.Status.Run.Decision != "reject" {
		t.Errorf("tally %+v", tally)
	}
	runs, err := s.Runs(ctx)
	if err != nil || len(runs) != 1 || runs[0].Name != lead {
		t.Errorf("runs %v %v", runs, err)
	}
}

func TestCleanRunsRemovesFinishedSeats(t *testing.T) {
	stubFetch(t)
	s, c, _ := runStore(t, "64Gi", nil)
	ctx := t.Context()
	open, err := startPanel(t, s, playbook.Options{})
	if err != nil {
		t.Fatal(err)
	}
	done, err := startPanel(t, s, playbook.Options{})
	if err != nil {
		t.Fatal(err)
	}
	l := &agentsv1.Session{}
	_ = c.Get(ctx, client.ObjectKey{Namespace: "agents", Name: done}, l)
	l.Status.Run = &agentsv1.RunState{Outcome: "no-decision"}
	_ = c.Status().Update(ctx, l)
	cleaned, err := s.CleanRuns(ctx, time.Now())
	if err != nil || len(cleaned) != 5 { // 4 seats + 1 teammate question
		t.Fatalf("cleaned %v, %v", cleaned, err)
	}
	left := &agentsv1.SessionList{}
	_ = c.List(ctx, left, client.MatchingLabels{playbook.RunLabel: done})
	if len(left.Items) != 1 || left.Items[0].Name != done {
		t.Errorf("finished run kept %d sessions; the lead must stay", len(left.Items))
	}
	_ = c.List(ctx, left, client.MatchingLabels{playbook.RunLabel: open})
	if len(left.Items) != 5 {
		t.Errorf("open run lost sessions: %d", len(left.Items))
	}
}

func TestPullRefusesSeat(t *testing.T) {
	stubFetch(t)
	s, c, _ := runStore(t, "64Gi", nil)
	ctx := t.Context()
	if _, err := startPanel(t, s, playbook.Options{}); err != nil {
		t.Fatal(err)
	}
	seats := &agentsv1.SessionList{}
	_ = c.List(ctx, seats, client.MatchingLabels{playbook.RoleLabel: playbook.RoleSeat})
	seat := seats.Items[0].Name
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: seat + "-agent-abc-1", Namespace: "agents",
		Labels: map[string]string{workload.SessionLabel: seat}}}
	if err := c.Create(ctx, pod); err != nil {
		t.Fatal(err)
	}
	_, err := s.PullTree(ctx, pod.Name, "/workspace/repo", t.TempDir()+"/out", nil)
	if err == nil || !strings.Contains(err.Error(), "seats' changes never leave their workspace") {
		t.Errorf("pull: %v", err)
	}
	if _, err := s.ListOutbox(ctx, pod.Name); err == nil {
		t.Error("a seat's outbox was listed")
	}
}
