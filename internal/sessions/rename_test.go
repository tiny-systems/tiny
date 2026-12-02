package sessions

import (
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/kube"
)

// A session goes by the operator's name for it, else the agent's; removing
// the operator's name brings the agent's back.
func TestRenameAndDisplayName(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := agentsv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	se := session("s-abcde", "Running", time.Hour, time.Now())
	se.Namespace = "agents"
	se.Status.ConversationName = "Fix flaky checkout test"
	fc := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(&se).Build()
	s := &Store{Kube: &kube.Client{Client: fc, Namespace: "agents"}}

	get := func() *agentsv1.Session {
		var got agentsv1.Session
		if err := fc.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "s-abcde"}, &got); err != nil {
			t.Fatal(err)
		}
		return &got
	}
	if n := humanName(get()); n != "Fix flaky checkout test" {
		t.Fatalf("before a rename: %q", n)
	}
	if err := s.Rename(t.Context(), "s-abcde", "  Checkout\n  tests "); err != nil {
		t.Fatal(err)
	}
	if n := humanName(get()); n != "Checkout tests" {
		t.Fatalf("after a rename: %q", n)
	}
	if err := s.Rename(t.Context(), "s-abcde", ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := get().Annotations[DisplayNameAnnotation]; ok {
		t.Fatal("an empty rename left the annotation")
	}
	if n := humanName(get()); n != "Fix flaky checkout test" {
		t.Fatalf("after removing the name: %q", n)
	}
	if err := s.Rename(t.Context(), "s-abcde", strings.Repeat("x", 81)); err == nil {
		t.Fatal("an 81-character name was accepted")
	}
	if err := s.Rename(t.Context(), "nope", "x"); err == nil {
		t.Fatal("renaming a missing session succeeded")
	}
}
