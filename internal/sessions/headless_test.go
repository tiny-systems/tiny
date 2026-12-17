package sessions

import (
	"context"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
)

// A run-once helper is a headless session: its task runs as one turn of
// claude -p, and its row says so.
func TestCreateHeadless(t *testing.T) {
	s, c := channelStore(t, nil)
	se, err := s.Create(t.Context(), CreateOpts{Name: "once", Task: "fix the test", Headless: true})
	if err != nil {
		t.Fatal(err)
	}
	got := &agentsv1.Session{}
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(se), got); err != nil {
		t.Fatal(err)
	}
	if !got.Spec.Headless {
		t.Fatal("spec.headless not set")
	}
	snap, err := s.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Rows) != 1 || !snap.Rows[0].Headless {
		t.Fatalf("rows = %+v", snap.Rows)
	}
}

func TestCreateHeadlessRefusals(t *testing.T) {
	s, _ := channelStore(t, nil)
	for why, o := range map[string]CreateOpts{
		"no task": {Name: "a", Headless: true},
		"codex":   {Name: "b", Task: "t", Agent: "codex", Headless: true},
		"gemini":  {Name: "c", Task: "t", Agent: "gemini", Headless: true},
		"command": {Name: "d", Headless: true, Command: []string{"true"}},
	} {
		if _, err := s.Create(t.Context(), o); err == nil {
			t.Errorf("%s: accepted", why)
		}
	}
}

// A greenhouse whose runtime predates headless drops the field: the
// refusal says to update the runtime, and nothing is left behind.
func TestCreateHeadlessOnOldRuntime(t *testing.T) {
	s, c := channelStore(t, &interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if se, ok := obj.(*agentsv1.Session); ok {
				se.Spec.Headless = false
			}
			return c.Create(ctx, obj, opts...)
		},
	})
	_, err := s.Create(t.Context(), CreateOpts{Name: "old", Task: "t", Headless: true})
	if err == nil || !strings.Contains(err.Error(), "predates run-once helpers") || !strings.Contains(err.Error(), "update its runtime") {
		t.Fatalf("err = %v", err)
	}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: s.Kube.Namespace, Name: "old"}, &agentsv1.Session{}); !apierrors.IsNotFound(err) {
		t.Fatalf("session left behind: %v", err)
	}
}
