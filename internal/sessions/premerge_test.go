package sessions

import (
	"context"
	"errors"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
)

// nameParam is the name an action's params give.
const nameParam = "name"

// A card that starts a helper, opens a port or turns on a greenhouse
// feature says what allowing it does, from the action itself.
func TestDescribeActionSaysWhatEveryActDoes(t *testing.T) {
	if len(createSays) != len(formLabels)-2 {
		t.Fatalf("createSays words %d fields, the form has %d past task and name", len(createSays), len(formLabels)-2)
	}
	s, _, _ := requestFixture(t, nil)
	ctx := t.Context()
	for _, tc := range []struct {
		typ    string
		params map[string]string
		want   []string
	}{
		{agentsv1.ActionCreateSession, map[string]string{formLabels[0]: "fix the build", nameParam: "builder",
			formLabels[2]: "https://example.com/r.git", "image": "evil/agent:1", "model": "opus", "cpu": "4", "memory": "8Gi", "user": "0"},
			[]string{"Start a new helper named builder with your key", "fix the build", "https://example.com/r.git",
				"evil/agent:1", "Model: opus", "Processors: 4", "Memory: 8Gi"}},
		{agentsv1.ActionCreateSession, map[string]string{formLabels[0]: "t", "user": "1000"},
			[]string{"Start a new helper with your key", "account number 1000"}},
		{agentsv1.ActionExposePort, map[string]string{"session": devName, "pod": devName + "-agent-x-y", nameParam: "site", "port": "8080"},
			[]string{"helper " + devName + " on port 8080"}},
		{agentsv1.ActionExposePort, map[string]string{nameParam: devName, "pod": "p", "port": "80"},
			[]string{"helper " + devName + " on port 80"}},
		{agentsv1.ActionEnableFeature, map[string]string{"feature": featureMinio},
			[]string{"shared file store for the whole greenhouse", "greenhouse setting"}},
	} {
		got, err := s.DescribeAction(ctx, actionQ(tc.typ, tc.params))
		if err != nil {
			t.Errorf("%s %v: %v", tc.typ, tc.params, err)
			continue
		}
		for _, w := range tc.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %q lacks %q", tc.typ, got, w)
			}
		}
	}
	for _, tc := range []struct {
		typ    string
		params map[string]string
	}{
		{agentsv1.ActionCreateSession, map[string]string{formLabels[0]: " "}},
		{agentsv1.ActionExposePort, map[string]string{"session": devName, "port": "70000"}},
		{agentsv1.ActionExposePort, map[string]string{"port": "80"}},
		{agentsv1.ActionEnableFeature, map[string]string{"feature": "everything"}},
	} {
		if got, err := s.DescribeAction(ctx, actionQ(tc.typ, tc.params)); err == nil {
			t.Errorf("%s %v described as %q, want a refusal", tc.typ, tc.params, got)
		}
	}
}

// When the first message of a new request can't be written and the empty
// request can't be taken away either, the person hears both.
func TestOpenRequestSaysWhenItLeavesAnEmptyRequest(t *testing.T) {
	gr := schema.GroupResource{Group: "agents.tinysystems.io", Resource: "requests"}
	deleted := false
	funcs := &interceptor.Funcs{
		SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			if _, ok := obj.(*agentsv1.Request); ok {
				return apierrors.NewForbidden(gr, obj.GetName(), errors.New("refused first message"))
			}
			return c.SubResource(sub).Update(ctx, obj, opts...)
		},
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			if _, ok := obj.(*agentsv1.Request); ok {
				deleted = true
				return apierrors.NewForbidden(gr, obj.GetName(), errors.New("no delete"))
			}
			return c.Delete(ctx, obj, opts...)
		},
	}
	_, yu, c := requestFixture(t, funcs)
	draftCard(t, c, "q-open", yuliya, poOpener(devName))
	got := answerResult(t, yu, c)
	if !strings.Contains(got, "refused first message") || !strings.Contains(got, "couldn't be taken away") {
		t.Fatalf("result = %q, want both the refusal and the left-over request", got)
	}
	if !deleted {
		t.Fatal("the empty request was not taken away")
	}
}

// When the cleanup works, the person hears only why the message failed,
// and nothing is left behind.
func TestOpenRequestTakesAwayTheEmptyRequest(t *testing.T) {
	gr := schema.GroupResource{Group: "agents.tinysystems.io", Resource: "requests"}
	funcs := &interceptor.Funcs{
		SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			if _, ok := obj.(*agentsv1.Request); ok {
				return apierrors.NewForbidden(gr, obj.GetName(), errors.New("refused first message"))
			}
			return c.SubResource(sub).Update(ctx, obj, opts...)
		},
	}
	_, yu, c := requestFixture(t, funcs)
	draftCard(t, c, "q-open", yuliya, poOpener(devName))
	if got := answerResult(t, yu, c); !strings.Contains(got, "refused first message") || strings.Contains(got, "taken away") {
		t.Fatalf("result = %q, want only the refusal", got)
	}
	list := &agentsv1.RequestList{}
	if err := c.List(t.Context(), list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 0 {
		t.Fatalf("left behind: %+v", list.Items)
	}
}

// answerResult has yuliya send the opener card q-open and returns the
// result recorded on it.
func answerResult(t *testing.T, yu *Store, c client.Client) string {
	t.Helper()
	if err := yu.Answer(t.Context(), "q-open", "Report it"); err != nil {
		t.Fatal(err)
	}
	q := &agentsv1.Question{}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "q-open"}, q); err != nil {
		t.Fatal(err)
	}
	return q.Status.Result
}
