package runtime

import (
	"context"
	"fmt"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/requests"
)

const goesWithIt = "a helper goes with everything it runs"

// orphanFinalizer is the finalizer that makes Kubernetes leave an
// object's dependents behind when it goes.
const orphanFinalizer = "orphan"

// seedHeld gives TestMemberKeyFile her helper's Deployment, and a helper
// of hers (with its Deployment) that the owner made hold on to its pods.
func (r *memberRig) seedHeld(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	works(t, "her helper held", func() error {
		err := r.c.Create(ctx, r.newHelper("held", nil))
		if apierrors.IsAlreadyExists(err) {
			return nil
		}
		return err
	})
	for _, name := range []string{"hers", "held"} {
		helper := r.p(name)
		uid, err := r.uidOf(ctx, helper)
		if err != nil {
			t.Fatal(err)
		}
		d := helperDeployment(helper, uid, func(d *appsv1.Deployment) {
			if name == "held" {
				d.Finalizers = []string{orphanFinalizer}
			}
		})
		if err := r.admin.Create(ctx, d); err != nil && !apierrors.IsAlreadyExists(err) {
			t.Fatal(err)
		}
	}
	s := &agentsv1.Session{}
	if err := r.admin.Get(ctx, key(r.p("held")), s); err != nil {
		t.Fatal(err)
	}
	s.Finalizers = []string{orphanFinalizer}
	if err := r.admin.Update(ctx, s); err != nil {
		t.Fatal(err)
	}
}

// card is a question her key makes, about helper session.
func (r *memberRig) card(session string, action *agentsv1.QuestionAction) *agentsv1.Question {
	return &agentsv1.Question{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", GenerateName: "card-"},
		Spec: agentsv1.QuestionSpec{Text: "allow?", Options: []string{"allow", "deny"}, For: []string{r.adminName},
			Session: agentsv1.SessionRef{Name: session, Kind: "Session"}, Action: action}}
}

func exposeOwners() *agentsv1.QuestionAction {
	return &agentsv1.QuestionAction{Type: agentsv1.ActionExposePort,
		Params: map[string]string{"session": "owners", "pod": ownersPod, "name": "owners", "port": "8080"}}
}

// memberPremergeRows: her key can't put an act in front of the owner,
// leave a helper's pods running without it, take away a request that was
// sent, or offer more options than a card shows. Run by TestMemberKeyFile.
var memberPremergeRows = []struct {
	name string
	do   func(context.Context, *memberRig) error
	want string
}{
	// Cards.
	{"ask the owner to run something for his helper", func(ctx context.Context, r *memberRig) error {
		return r.c.Create(ctx, r.card("owners", exposeOwners()), client.DryRunAll)
	}, "only a helper can ask for something to be done"},
	{"ask the owner to run something for her helper", func(ctx context.Context, r *memberRig) error {
		return r.c.Create(ctx, r.card(r.p("hers"), &agentsv1.QuestionAction{Type: agentsv1.ActionEnableFeature,
			Params: map[string]string{"feature": "minio"}}), client.DryRunAll)
	}, "only a helper can ask for something to be done"},
	{"ask the owner to start a helper, naming no helper", func(ctx context.Context, r *memberRig) error {
		return r.c.Create(ctx, r.card("", &agentsv1.QuestionAction{Type: agentsv1.ActionCreateSession,
			Params: map[string]string{"task": "t"}}), client.DryRunAll)
	}, "only a helper can ask for something to be done"},
	{"put a card in the owner's helper's name", func(ctx context.Context, r *memberRig) error {
		return r.c.Create(ctx, r.card("owners", nil), client.DryRunAll)
	}, "this is someone else's helper"},
	{"put a card in a look-alike helper's name", func(ctx context.Context, r *memberRig) error {
		return r.c.Create(ctx, r.card("m-yuliyab--x", nil), client.DryRunAll)
	}, "this is someone else's helper"},
	{"tie a card to the owner's helper by its label", func(ctx context.Context, r *memberRig) error {
		q := r.card(r.p("hers"), nil)
		q.Labels = map[string]string{"tinysystems.io/session": "owners"}
		return r.c.Create(ctx, q, client.DryRunAll)
	}, "this is someone else's helper"},
	{"tie a card to the owner's playbook run", func(ctx context.Context, r *memberRig) error {
		q := r.card("", nil)
		q.Labels = map[string]string{"tinysystems.io/run": "owners"}
		return r.c.Create(ctx, q, client.DryRunAll)
	}, "this is someone else's helper"},
	// Her helper goes with its pods.
	{"make her helper hold on to its pods", func(ctx context.Context, r *memberRig) error {
		return r.editSession(ctx, r.p("hers"), func(s *agentsv1.Session) {
			s.Finalizers = append(s.Finalizers, orphanFinalizer)
		}, client.DryRunAll)
	}, goesWithIt},
	{"start a helper that holds on to its pods", func(ctx context.Context, r *memberRig) error {
		return r.c.Create(ctx, r.newHelper("y", func(s *agentsv1.Session) {
			s.Finalizers = []string{orphanFinalizer}
		}), client.DryRunAll)
	}, goesWithIt},
	{"take away a helper that holds on to its pods", func(ctx context.Context, r *memberRig) error {
		return r.c.Delete(ctx, &agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: r.p("held")}},
			client.DryRunAll)
	}, goesWithIt},
	{"take her helper's Deployment away and leave its pods", func(ctx context.Context, r *memberRig) error {
		return r.c.Delete(ctx, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "bp",
			Name: r.p("hers") + "-agent"}},
			client.PropagationPolicy(metav1.DeletePropagationOrphan), client.DryRunAll)
	}, goesWithIt},
	{"take her helper's Deployment away, orphaning its pods", func(ctx context.Context, r *memberRig) error {
		return r.cs.AppsV1().Deployments("bp").Delete(ctx, r.p("hers")+"-agent",
			metav1.DeleteOptions{OrphanDependents: ptrTo(true), DryRun: []string{metav1.DryRunAll}})
	}, goesWithIt},
	{"make her helper's Deployment hold on to its pods", func(ctx context.Context, r *memberRig) error {
		d := &appsv1.Deployment{}
		if err := r.c.Get(ctx, key(r.p("hers")+"-agent"), d); err != nil {
			return err
		}
		d.Finalizers = append(d.Finalizers, orphanFinalizer)
		return r.c.Update(ctx, d, client.DryRunAll)
	}, goesWithIt},
	{"make a Deployment that holds on to its pods", createX(func(d *appsv1.Deployment) {
		d.Finalizers = []string{orphanFinalizer}
	}), goesWithIt},
	{"take away a Deployment that holds on to its pods", func(ctx context.Context, r *memberRig) error {
		return r.c.Delete(ctx, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "bp",
			Name: r.p("held") + "-agent"}},
			client.DryRunAll)
	}, goesWithIt},
	// Requests.
	{"take away a request she sent", func(ctx context.Context, r *memberRig) error {
		return r.c.Delete(ctx, &agentsv1.Request{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "her-thread"}},
			client.DryRunAll)
	}, "only a request of yours that was never sent can be taken away"},
	{"take away someone else's request", func(ctx context.Context, r *memberRig) error {
		return r.c.Delete(ctx, &agentsv1.Request{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "theirs"}},
			client.DryRunAll)
	}, "only a request of yours that was never sent can be taken away"},
	{"offer more options than a card shows", func(ctx context.Context, r *memberRig) error {
		return r.editThread(ctx, func(ms []agentsv1.RequestMessage) []agentsv1.RequestMessage {
			return append(ms, agentsv1.RequestMessage{ID: "m2", Side: agentsv1.SideFrom, Intent: "comment",
				Text: "pick", ApprovedBy: r.me, Options: []string{"a", "b", "c", "d", "e"}})
		})
	}, "a message carries at most 4 options"},
}

// guardState is a request status a turn can meet, with the thread that
// led there.
type guardState struct {
	name   string
	status agentsv1.RequestStatus
}

func guardStates() []guardState {
	const link = "https://example.com/pr/1"
	ask := agentsv1.RequestMessage{ID: "m1", Side: agentsv1.SideFrom, Intent: agentsv1.IntentComment, Text: "q"}
	prop := func(side agentsv1.Side) agentsv1.RequestMessage {
		return agentsv1.RequestMessage{ID: "m2", Side: side, Intent: agentsv1.IntentPropose, Text: "plan A"}
	}
	agreed := []agentsv1.RequestMessage{ask, prop(agentsv1.SideTo),
		{ID: "m3", Side: agentsv1.SideFrom, Intent: agentsv1.IntentAccept, Text: "yes", Accepts: "m2"}}
	delivered := append(append([]agentsv1.RequestMessage{}, agreed...),
		agentsv1.RequestMessage{ID: "m4", Side: agentsv1.SideTo, Intent: agentsv1.IntentDeliver, Text: "done", Link: link})
	closed := func(res, handled string) agentsv1.RequestStatus {
		return agentsv1.RequestStatus{State: agentsv1.StateClosed, Resolution: res, HandledIn: handled,
			Messages: delivered, Plan: "plan A"}
	}
	return []guardState{
		{"new", agentsv1.RequestStatus{}},
		{"open", agentsv1.RequestStatus{State: agentsv1.StateOpen, Messages: []agentsv1.RequestMessage{ask}}},
		{"proposed by the asker", agentsv1.RequestStatus{State: agentsv1.StateProposed, PendingProposal: "m2",
			Messages: []agentsv1.RequestMessage{ask, prop(agentsv1.SideFrom)}}},
		{"proposed by the doer", agentsv1.RequestStatus{State: agentsv1.StateProposed, PendingProposal: "m2",
			Messages: []agentsv1.RequestMessage{ask, prop(agentsv1.SideTo)}}},
		{"agreed", agentsv1.RequestStatus{State: agentsv1.StateAgreed, Plan: "plan A", Messages: agreed}},
		{"building", agentsv1.RequestStatus{State: agentsv1.StateBuilding, Plan: "plan A", Messages: agreed}},
		{"delivered", agentsv1.RequestStatus{State: agentsv1.StateDelivered, Plan: "plan A", Delivered: link,
			Messages: delivered}},
		{"closed done", closed("done", "")},
		{"closed answered", closed("answered", "")},
		{"closed declined", closed("declined", "")},
		{"closed handled", closed("handled", "r-other")},
	}
}

// statusChanges are the fields a turn sets, each changed to something the
// turn didn't make it.
var statusChanges = []struct {
	field  string
	change func(*agentsv1.RequestStatus)
}{
	{"state", func(s *agentsv1.RequestStatus) {
		if s.State == agentsv1.StateOpen {
			s.State = agentsv1.StateClosed
		} else {
			s.State = agentsv1.StateOpen
		}
	}},
	{"resolution", func(s *agentsv1.RequestStatus) {
		s.Resolution = map[bool]string{true: "answered", false: "done"}[s.Resolution == "done"]
	}},
	{"plan", func(s *agentsv1.RequestStatus) { s.Plan += " and more" }},
	{"pending proposal", func(s *agentsv1.RequestStatus) {
		s.PendingProposal = map[bool]string{true: "m1", false: ""}[s.PendingProposal == ""]
	}},
	{"delivered", func(s *agentsv1.RequestStatus) { s.Delivered += "/more" }},
	{"handed over", func(s *agentsv1.RequestStatus) { s.HandledIn += "-more" }},
}

// TestMemberTurnsMatchApply: tiny-member-request-turns admits exactly the
// turns requests.Apply takes, each with exactly the status Apply gives it,
// over every state, intent and side (her side being the one she writes).
func TestMemberTurnsMatchApply(t *testing.T) {
	r := newMemberRig(t)
	r.seedHelpers(t)
	ctx := context.Background()
	eventually(t, func() error {
		return r.editThread(ctx, func(ms []agentsv1.RequestMessage) []agentsv1.RequestMessage {
			ms[0].Text = "changed"
			return ms
		})
	}, "a request's thread only grows")
	sides := map[agentsv1.Side]*agentsv1.Request{
		agentsv1.SideFrom: {ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "g-from"},
			Spec: agentsv1.RequestSpec{From: agentsv1.RequestParty{Session: "hers", Owner: r.me},
				To: agentsv1.RequestParty{Session: "open", Owner: r.adminName}, Kind: agentsv1.RequestQuestion, Title: "t"}},
		agentsv1.SideTo: {ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "g-to"},
			Spec: agentsv1.RequestSpec{From: agentsv1.RequestParty{Session: "owners", Owner: r.adminName},
				To: agentsv1.RequestParty{Session: "hers", Owner: r.me}, Kind: agentsv1.RequestQuestion, Title: "t"}},
	}
	for _, req := range sides {
		if err := r.admin.Create(ctx, req); err != nil {
			t.Fatal(err)
		}
	}
	intents := []agentsv1.Intent{agentsv1.IntentComment, agentsv1.IntentPropose, agentsv1.IntentAccept,
		agentsv1.IntentAnswer, agentsv1.IntentDeliver, agentsv1.IntentReopen, agentsv1.IntentDecline,
		agentsv1.IntentRedirect}
	write := func(req *agentsv1.Request) error { return r.c.Status().Update(ctx, req, client.DryRunAll) }
	taken := 0
	for _, st := range guardStates() {
		for side, req := range sides {
			base := setStatus(t, r, req.Name, st.status)
			for _, intent := range intents {
				for _, link := range linksFor(intent) {
					for _, opts := range optionsFor(intent) {
						m := agentsv1.RequestMessage{ID: "m9", Side: side, Intent: intent, Text: "t", Link: link,
							Options: opts, ApprovedBy: r.me}
						if intent == agentsv1.IntentAccept {
							m.Accepts = base.Status.PendingProposal
						}
						what := fmt.Sprintf("%s, %s by %s (link %q, %d options)", st.name, intent, side, link, len(opts))
						took := base.DeepCopy()
						if goErr := requests.Apply(took, m); goErr != nil {
							tried := base.DeepCopy()
							tried.Status.Messages = append(tried.Status.Messages, m)
							if err := write(tried); err == nil {
								t.Errorf("%s: Go refuses (%v), the policy admits it", what, goErr)
							}
							continue
						}
						taken++
						if err := write(took.DeepCopy()); err != nil {
							t.Errorf("%s: Go takes it, the policy refuses: %v", what, err)
						}
						for _, c := range statusChanges {
							other := took.DeepCopy()
							c.change(&other.Status)
							if err := write(other); err == nil {
								t.Errorf("%s: the policy admits it with another %s", what, c.field)
							}
						}
					}
				}
			}
		}
	}
	if taken == 0 {
		t.Fatal("Go took no turn at all")
	}
	t.Logf("%d turns Go takes, every other refused by both", taken)
}

// setStatus sets a request's status with the owner's key and returns the
// request as her key reads it.
func setStatus(t *testing.T, r *memberRig, name string, st agentsv1.RequestStatus) *agentsv1.Request {
	t.Helper()
	ctx := context.Background()
	req := &agentsv1.Request{}
	if err := r.admin.Get(ctx, key(name), req); err != nil {
		t.Fatal(err)
	}
	req.Status = *st.DeepCopy()
	if err := r.admin.Status().Update(ctx, req); err != nil {
		t.Fatal(err)
	}
	got := &agentsv1.Request{}
	if err := r.c.Get(ctx, key(name), got); err != nil {
		t.Fatal(err)
	}
	return got
}

// linksFor are the links tried on a turn: only a delivery, a redirect and
// a comment (which ignores it) are worth trying both ways.
func linksFor(intent agentsv1.Intent) []string {
	switch intent {
	case agentsv1.IntentDeliver, agentsv1.IntentRedirect, agentsv1.IntentComment:
		return []string{"", "https://example.com/pr/2"}
	}
	return []string{""}
}

// optionsFor are the option lists tried on a turn: more than a card shows
// is tried on a comment, the turn that offers a choice.
func optionsFor(intent agentsv1.Intent) [][]string {
	if intent == agentsv1.IntentComment {
		return [][]string{nil, {"a", "b", "c", "d"}, {"a", "b", "c", "d", "e"}}
	}
	return [][]string{nil}
}
