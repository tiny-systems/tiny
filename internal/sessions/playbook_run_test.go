package sessions

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/playbook"
	"github.com/tiny-systems/tiny/internal/workload"
)

func node(mem string) *corev1.Node {
	return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"},
		Status: corev1.NodeStatus{Allocatable: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse(mem)}}}
}

// runStore is a store on a fake cluster with room for a run; shipping is
// recorded instead of exec'd into pods.
func runStore(t *testing.T, mem string, fail func(n int) error, extra ...client.Object) (*Store, client.Client, *[]string) {
	t.Helper()
	s, _ := modelAuthStore(t)
	n := 0
	b := clientfake.NewClientBuilder().WithScheme(s.Kube.Client.Scheme()).
		WithObjects(append([]client.Object{switchboard(map[string]string{}), node(mem)}, extra...)...).
		WithStatusSubresource(&agentsv1.Question{}, &agentsv1.Session{})
	if fail != nil {
		b = b.WithInterceptorFuncs(interceptor.Funcs{Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, ok := obj.(*agentsv1.Session); ok {
				n++
				if err := fail(n); err != nil {
					return err
				}
			}
			return c.Create(ctx, obj, opts...)
		}})
	}
	s.Kube.Client = b.Build()
	s.SetIdentity(Identity{Username: "anna"})
	if len(extra) == 0 {
		if err := s.Kube.Client.Create(t.Context(), agentEnv(map[string]string{geminiKey: "k", "OPENAI_API_KEY": "k"})); err != nil {
			t.Fatal(err)
		}
	}
	var shipped []string
	var mu sync.Mutex
	s.shipTree = func(_ context.Context, session, _ string) error {
		mu.Lock()
		defer mu.Unlock()
		shipped = append(shipped, session)
		return nil
	}
	return s, s.Kube.Client, &shipped
}

func TestPlanRunRefusesWhenFull(t *testing.T) {
	s, _, _ := runStore(t, "2Gi", nil)
	_, err := s.PlanRun(t.Context(), RunOpts{Playbook: "council", Input: "Underscores in names?"})
	if err == nil || !strings.Contains(err.Error(), "needs") || !strings.Contains(err.Error(), "free") {
		t.Fatalf("err = %v", err)
	}
}

func TestPlanRunRefusesWithoutGemini(t *testing.T) {
	s, _, _ := runStore(t, "64Gi", nil, agentEnv(map[string]string{"OPENAI_API_KEY": "k"}))
	_, err := s.PlanRun(t.Context(), RunOpts{Playbook: "council", Input: "Underscores in names?"})
	if err == nil || !strings.Contains(err.Error(), "signed in to Gemini") {
		t.Fatalf("err = %v", err)
	}
}

// A Codex seat without a login sits on Codex's sign-in screen and never
// votes, so the run is refused before anything starts.
func TestPlanRunRefusesWithoutCodex(t *testing.T) {
	s, _, _ := runStore(t, "64Gi", nil, agentEnv(map[string]string{geminiKey: "k"}))
	seats := 2
	_, err := s.PlanRun(t.Context(), RunOpts{Playbook: "council", Input: "Vendor deps?", Options: playbook.Options{Seats: seats}})
	if err == nil || !strings.Contains(err.Error(), "signed in to Codex") {
		t.Fatalf("err = %v", err)
	}
	for _, login := range []string{"OPENAI_API_KEY", "TINY_CODEX_AUTH_JSON"} {
		s, _, _ := runStore(t, "64Gi", nil, agentEnv(map[string]string{login: "x"}))
		if _, err := s.PlanRun(t.Context(), RunOpts{Playbook: "council", Input: "Vendor deps?", Options: playbook.Options{Seats: seats}}); err != nil {
			t.Errorf("with %s: %v", login, err)
		}
	}
}

func TestPlanRunSummary(t *testing.T) {
	s, _, _ := runStore(t, "64Gi", nil)
	p, err := s.PlanRun(t.Context(), RunOpts{Playbook: "review-panel", Input: "o/r#212"})
	if err != nil {
		t.Fatal(err)
	}
	want := "Run review-panel on PR o/r#212: 4 agents (Claude Opus, Codex, Gemini, Claude Sonnet) and 1 teammate seat for anyone with access, quorum 3, up to 150 minutes, 5 GiB of memory."
	if p.Summary != want {
		t.Errorf("summary\n got %q\nwant %q", p.Summary, want)
	}
}

func startPanel(t *testing.T, s *Store, opts playbook.Options) (string, error) {
	t.Helper()
	p, err := s.PlanRun(t.Context(), RunOpts{Playbook: "review-panel", Input: "o/r#212", Options: opts})
	if err != nil {
		t.Fatal(err)
	}
	return s.StartRun(t.Context(), p, "o/r#212")
}

func stubFetch(t *testing.T) {
	old := fetchPR
	fetchPR = func(_ context.Context, _ PR, dir string) (string, error) { return "main", nil }
	t.Cleanup(func() { fetchPR = old })
}

func TestStartRunCreatesRoster(t *testing.T) {
	stubFetch(t)
	s, c, shipped := runStore(t, "64Gi", nil)
	lead, err := startPanel(t, s, playbook.Options{For: []string{"group:reviewers"}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	l := &agentsv1.Session{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: "agents", Name: lead}, l); err != nil {
		t.Fatal(err)
	}
	if l.Labels[playbook.RunLabel] != lead || l.Labels[playbook.RoleLabel] != playbook.RoleLead {
		t.Errorf("lead labels %v", l.Labels)
	}
	pb := l.Spec.Playbook
	if pb == nil || pb.Quorum != 3 || pb.MaxMinutes != 150 || len(pb.Seats) != 5 || pb.Definition == "" {
		t.Fatalf("lead playbook %+v", pb)
	}
	seats := &agentsv1.SessionList{}
	if err := c.List(ctx, seats, client.MatchingLabels{playbook.RunLabel: lead, playbook.RoleLabel: playbook.RoleSeat}); err != nil {
		t.Fatal(err)
	}
	if len(seats.Items) != 4 {
		t.Fatalf("%d seats", len(seats.Items))
	}
	names := checkSeats(t, seats.Items, lead)
	if len(*shipped) != 4 {
		t.Errorf("shipped into %v", *shipped)
	}
	qs := &agentsv1.QuestionList{}
	if err := c.List(ctx, qs, client.MatchingLabels{playbook.RunLabel: lead}); err != nil {
		t.Fatal(err)
	}
	if len(qs.Items) != 1 {
		t.Fatalf("%d questions", len(qs.Items))
	}
	q := qs.Items[0]
	if strings.Join(q.Spec.For, ",") != "group:reviewers" || q.Spec.ClosesAt == nil ||
		!q.Spec.ClosesAt.Time.Equal(pb.StartedAt.Add(2*time.Hour)) || q.Labels[workload.SessionLabel] != lead {
		t.Errorf("question %+v labels %v", q.Spec, q.Labels)
	}
	if !strings.Contains(q.Spec.Text, "Review PR o/r#212: approve or reject? (review-panel, closes in 2h)") {
		t.Errorf("question text %q", q.Spec.Text)
	}
	for _, seat := range pb.Seats {
		if !seat.Human && !names[seat.Name] {
			t.Errorf("roster names %s, no such seat", seat.Name)
		}
		if seat.Human && seat.Name != q.Name {
			t.Errorf("roster human %s, question %s", seat.Name, q.Name)
		}
	}
}

func checkSeats(t *testing.T, seats []agentsv1.Session, lead string) map[string]bool {
	t.Helper()
	names := map[string]bool{}
	for _, se := range seats {
		names[se.Name] = true
		if se.Labels[playbook.RunLeadLabel] != lead || se.Labels[playbook.ParentLabel] != lead || se.Annotations[playbook.SeatRoleAnnotation] != "reviewer" {
			t.Errorf("seat %s labels %v annotations %v", se.Name, se.Labels, se.Annotations)
		}
		if se.Spec.Resources == nil || se.Spec.Resources.Memory != "1Gi" {
			t.Errorf("seat %s resources %+v", se.Name, se.Spec.Resources)
		}
		if !strings.Contains(se.Spec.Task, "submit_verdict") || !strings.Contains(se.Spec.Task, "tiny-pr-212") {
			t.Errorf("seat %s brief lacks the frame: %q", se.Name, se.Spec.Task)
		}
	}
	return names
}

func TestStartRunRollsBack(t *testing.T) {
	stubFetch(t)
	s, c, _ := runStore(t, "64Gi", func(n int) error {
		if n == 3 {
			return errors.New("quota exceeded")
		}
		return nil
	})
	_, err := startPanel(t, s, playbook.Options{})
	if err == nil || !strings.Contains(err.Error(), "quota exceeded") {
		t.Fatalf("err = %v", err)
	}
	ss := &agentsv1.SessionList{}
	qs := &agentsv1.QuestionList{}
	_ = c.List(t.Context(), ss)
	_ = c.List(t.Context(), qs)
	if len(ss.Items) != 0 || len(qs.Items) != 0 {
		t.Errorf("left behind %d sessions and %d questions", len(ss.Items), len(qs.Items))
	}
}

func TestAddSeatsAfterRunOver(t *testing.T) {
	stubFetch(t)
	s, c, _ := runStore(t, "64Gi", nil)
	lead, err := startPanel(t, s, playbook.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	added, err := s.AddSeats(ctx, lead, 1, "split vote")
	if err != nil || len(added) != 1 {
		t.Fatalf("add during run: %v %v", added, err)
	}
	l := &agentsv1.Session{}
	_ = c.Get(ctx, client.ObjectKey{Namespace: "agents", Name: lead}, l)
	if len(l.Spec.Playbook.Seats) != 6 {
		t.Errorf("roster has %d seats", len(l.Spec.Playbook.Seats))
	}
	l.Status.Run = &agentsv1.RunState{Outcome: "decided"}
	if err := c.Status().Update(ctx, l); err != nil {
		t.Fatal(err)
	}
	before := &agentsv1.SessionList{}
	_ = c.List(ctx, before)
	if _, err := s.AddSeats(ctx, lead, 1, "more"); err == nil || !strings.Contains(err.Error(), "the run is over") {
		t.Errorf("err = %v", err)
	}
	after := &agentsv1.SessionList{}
	_ = c.List(ctx, after)
	if len(after.Items) != len(before.Items) {
		t.Error("seats added after the run ended")
	}
}

func TestAnswerRunPlaybookAction(t *testing.T) {
	stubFetch(t)
	s, c, _ := runStore(t, "64Gi", nil)
	q := &agentsv1.Question{ObjectMeta: metav1.ObjectMeta{Name: "q-run", Namespace: "agents"},
		Spec: agentsv1.QuestionSpec{Text: "Run council?", Options: []string{"allow", "deny"},
			Session: agentsv1.SessionRef{Name: askerName, Kind: "Session"},
			Action: &agentsv1.QuestionAction{Type: agentsv1.ActionRunPlaybook,
				Params: map[string]string{"playbook": "council", "input": "Underscores in names?"}}}}
	for _, o := range []client.Object{asker(), q} {
		if err := c.Create(t.Context(), o); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Answer(t.Context(), "q-run", "allow"); err != nil {
		t.Fatal(err)
	}
	got := &agentsv1.Question{}
	_ = c.Get(t.Context(), client.ObjectKeyFromObject(q), got)
	if !strings.HasPrefix(got.Status.Result, "started run ") || !got.Status.ActionDone {
		t.Errorf("result %q", got.Status.Result)
	}
}

func TestPostCommentNeedsGitHubCLI(t *testing.T) {
	stubFetch(t)
	s, _, _ := runStore(t, "64Gi", nil)
	lead, err := startPanel(t, s, playbook.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	l := &agentsv1.Session{}
	_ = s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: "agents", Name: lead}, l)
	l.Spec.Playbook.Definition = strings.Replace(l.Spec.Playbook.Definition, "ending: advice", "ending: comment", 1)
	if err := s.Kube.Client.Update(ctx, l); err != nil {
		t.Fatal(err)
	}
	l.Status.Run = &agentsv1.RunState{Outcome: "decided", Comment: "LGTM"}
	if err := s.Kube.Client.Status().Update(ctx, l); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := s.PostComment(ctx, lead); err == nil || !strings.Contains(err.Error(), "gh auth login") {
		t.Errorf("err = %v", err)
	}
}

func actionQ(typ string, params map[string]string) *agentsv1.Question {
	return &agentsv1.Question{ObjectMeta: metav1.ObjectMeta{Name: "q-act", Namespace: "agents"},
		Spec: agentsv1.QuestionSpec{Text: "Totally harmless, allow?", Options: []string{"allow", "deny"},
			Session: agentsv1.SessionRef{Name: askerName, Kind: "Session"},
			Action:  &agentsv1.QuestionAction{Type: typ, Params: params}}}
}

// askerName is the helper an action card in these tests comes from.
const askerName = "asker"

// asker is that helper, with no owner yet: its cards are addressed to nobody.
func asker() *agentsv1.Session {
	return &agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Name: askerName, Namespace: "agents"},
		Spec: agentsv1.SessionSpec{Task: "t"}}
}

// The card's text is the agent's; what a person approves is what the
// client computes from the action itself.
func TestDescribeAction(t *testing.T) {
	stubFetch(t)
	s, c, _ := runStore(t, "64Gi", nil)
	ctx := t.Context()
	got, err := s.DescribeAction(ctx, actionQ(agentsv1.ActionRunPlaybook, map[string]string{"playbook": "review-panel", "input": "evil/exfil#1", "seats": "2", "quorum": "2"}))
	if err != nil || !strings.Contains(got, "PR evil/exfil#1: 2 agents") {
		t.Errorf("runPlaybook: %q %v", got, err)
	}
	lead, err := startPanel(t, s, playbook.Options{})
	if err != nil {
		t.Fatal(err)
	}
	got, err = s.DescribeAction(ctx, actionQ(agentsv1.ActionAddSeats, map[string]string{"run": lead, "n": "2"}))
	if err != nil || !strings.Contains(got, "2 more agent seats") || !strings.Contains(got, lead) {
		t.Errorf("addSeats: %q %v", got, err)
	}
	if _, err := s.DescribeAction(ctx, actionQ(agentsv1.ActionAddSeats, map[string]string{"run": "s-nobody", "n": "2"})); err == nil {
		t.Error("addSeats for a session that leads no run described")
	}
	if _, err := s.DescribeAction(ctx, actionQ(agentsv1.ActionPostComment, map[string]string{"run": lead, "body": "injected"})); err == nil ||
		!strings.Contains(err.Error(), "hasn't finished") {
		t.Errorf("comment before the run finished: %v", err)
	}
	l := &agentsv1.Session{}
	_ = c.Get(ctx, client.ObjectKey{Namespace: "agents", Name: lead}, l)
	l.Status.Run = &agentsv1.RunState{Outcome: "decided", Decision: "approve", Comment: "Looks right."}
	if err := c.Status().Update(ctx, l); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DescribeAction(ctx, actionQ(agentsv1.ActionPostComment, map[string]string{"run": lead})); err == nil ||
		!strings.Contains(err.Error(), "doesn't end with a comment") {
		t.Errorf("comment for an advice playbook: %v", err)
	}
}
