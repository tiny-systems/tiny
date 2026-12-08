package fleet

import (
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/config"
	"github.com/tiny-systems/tiny/internal/kube"
	"github.com/tiny-systems/tiny/internal/playbook"
	"github.com/tiny-systems/tiny/internal/sessions"
)

func runClient(t *testing.T, objs ...client.Object) *Client {
	t.Helper()
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, agentsv1.AddToScheme} {
		if err := add(s); err != nil {
			t.Fatal(err)
		}
	}
	kc := clientfake.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build()
	st := &sessions.Store{Kube: &kube.Client{Client: kc, Namespace: "agents"}}
	st.SetIdentity(sessions.Identity{Username: "anna", Groups: []string{"backend"}})
	return &Client{Store: st}
}

func TestPlaybooksListsTheBuiltInsWithTheirShape(t *testing.T) {
	list, err := runClient(t).Playbooks(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(list, func(p PlaybookInfo) bool { return p.Name == "council" })
	if i < 0 {
		t.Fatalf("no council in %+v", list)
	}
	c := list[i]
	if c.Seats != 3 || c.Quorum != 2 || c.Input != playbook.InputText || c.Team {
		t.Fatalf("council = %+v, want 3 seats, quorum 2, text input, built in", c)
	}
	if !slices.Contains(c.Assistants, "codex") || !slices.Contains(c.Assistants, "gemini") {
		t.Fatalf("assistants %v, want codex and gemini among them", c.Assistants)
	}
	r := list[slices.IndexFunc(list, func(p PlaybookInfo) bool { return p.Name == "review-panel" })]
	if r.People != 1 || r.Input != playbook.InputPR {
		t.Fatalf("review-panel = %+v, want one teammate seat on a PR", r)
	}
}

func TestPlaybooksKeepsABrokenTeamPlaybookWithItsError(t *testing.T) {
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: playbook.TeamConfigMap},
		Data: map[string]string{"broken.yaml": "name: broken\n"}}
	list, err := runClient(t, cm).Playbooks(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(list, func(p PlaybookInfo) bool { return p.Team })
	if i < 0 || list[i].Error == "" {
		t.Fatalf("team entry %+v, want it listed with an error", list)
	}
}

func TestCheckRunRefusesAnEmptyQuestion(t *testing.T) {
	_, err := runClient(t).CheckRun(t.Context(), RunRequest{Playbook: "council", Input: "  "})
	if err == nil || !strings.Contains(err.Error(), "needs a question") {
		t.Fatalf("err = %v, want the empty input refused", err)
	}
}

// A run whose seats were cleaned up still shows its kept count.
func TestRunsShowsACleanedRunFromItsKeptCount(t *testing.T) {
	src, err := config.Playbooks.ReadFile("playbooks/council.yaml")
	if err != nil {
		t.Fatal(err)
	}
	started := metav1.NewTime(time.Now().Add(-2 * time.Hour))
	lead := &agentsv1.Session{
		ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: "s-lead",
			Labels: map[string]string{playbook.RoleLabel: playbook.RoleLead, playbook.RunLabel: "s-lead"}},
		Spec: agentsv1.SessionSpec{Task: "lead", Playbook: &agentsv1.PlaybookRun{Name: "council", Input: "Vendor?",
			Definition: string(src), StartedAt: started, MaxMinutes: 30, Quorum: 2,
			Result: &agentsv1.RunResult{Votes: map[string]int32{"no": 2}, Decided: true, Decision: "no", At: started,
				Seats: []agentsv1.SeatOutcome{{Name: "s-a", Agent: "claude", State: "voted", Decision: "no"},
					{Name: "s-b", Agent: "codex", State: "voted", Decision: "no"}}}}},
		Status: agentsv1.SessionStatus{Run: &agentsv1.RunState{Summary: "Both said no."}},
	}
	runs, err := runClient(t, lead).Runs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 {
		t.Fatalf("runs = %+v, want one", runs)
	}
	r := runs[0]
	if !r.Decided || r.Decision != "no" || !r.Cleaned || !r.Over || r.Title != "Council" || r.Summary != "Both said no." {
		t.Fatalf("run = %+v", r)
	}
	if len(r.Seats) != 2 || r.Seats[1].Who != "Codex" || r.Seats[1].Decision != "no" {
		t.Fatalf("seats = %+v", r.Seats)
	}
}

func TestForMe(t *testing.T) {
	c := runClient(t)
	for _, tc := range []struct {
		for_ []string
		want bool
	}{
		{nil, true},
		{[]string{"anna"}, true},
		{[]string{"group:backend"}, true},
		{[]string{"bob", "group:design"}, false},
	} {
		q := &agentsv1.Question{Spec: agentsv1.QuestionSpec{For: tc.for_}}
		if got := c.ForMe(t.Context(), q); got != tc.want {
			t.Errorf("ForMe(%v) = %v, want %v", tc.for_, got, tc.want)
		}
	}
}
