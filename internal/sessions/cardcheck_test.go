package sessions

import (
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
)

// A card that would act runs only when it comes from a helper that is
// still here and is addressed to that helper's owner: the greenhouse can't
// hold a gone helper's pod to its owner, so the client does.
func TestActionCardsNeedTheirHelper(t *testing.T) {
	owned := &agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Name: "mine", Namespace: "agents"},
		Spec: agentsv1.SessionSpec{Task: "t", Owner: "anna"}}
	card := func(name, session string, for_ ...string) *agentsv1.Question {
		return &agentsv1.Question{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "agents"},
			Spec: agentsv1.QuestionSpec{Text: "allow?", Options: []string{"allow", "deny"}, For: for_,
				Session: agentsv1.SessionRef{Name: session, Kind: "Session"},
				Action:  &agentsv1.QuestionAction{Type: agentsv1.ActionRunPlaybook, Params: map[string]string{"playbook": "council"}}}}
	}
	cases := map[string]*agentsv1.Question{
		"from a helper that's gone":       card("q-gone", "gone", "anna"),
		"from no helper":                  card("q-none", ""),
		"addressed past its owner":        card("q-past", "mine", "anna", "bob"),
		"addressed to nobody, but owned":  card("q-nobody", "mine"),
		"from an unowned helper, to anna": card("q-unowned", askerName, "anna"),
	}
	objs := make([]client.Object, 0, 2+len(cases))
	objs = append(objs, owned, asker())
	for _, q := range cases {
		objs = append(objs, q)
	}
	s, c := modelAuthStore(t, objs...)
	s.SetIdentity(Identity{Username: "anna"})
	for what, q := range cases {
		err := s.Answer(t.Context(), q.Name, "allow")
		if !errors.Is(err, ErrUnverifiedCard) {
			t.Errorf("%s: %v", what, err)
		}
		got := &agentsv1.Question{}
		if err := c.Get(t.Context(), client.ObjectKeyFromObject(q), got); err != nil || got.Answered() {
			t.Errorf("%s: the card was answered: %+v %v", what, got.Status, err)
		}
	}
	for _, q := range []*agentsv1.Question{card("q-ok", "mine", "anna"), card("q-ok2", askerName)} {
		if err := s.VerifyCard(t.Context(), q); err != nil {
			t.Errorf("%s: %v", q.Name, err)
		}
	}
}
