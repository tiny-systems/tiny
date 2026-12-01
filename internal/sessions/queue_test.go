package sessions

import (
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/kube"
)

// A queued message is listed until it goes, can be taken back, or let
// through at once; plain messages never show in the queue.
func TestQueue(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := agentsv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	se := &agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: "s"}}
	fc := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(se).Build()
	s := &Store{Kube: &kube.Client{Client: fc, Namespace: "agents"}}
	ctx := t.Context()

	if err := s.SendText(ctx, "s", "steer"); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"first", "second"} {
		if err := s.QueueText(ctx, "s", text); err != nil {
			t.Fatal(err)
		}
	}
	q, err := s.Queued(ctx, "s")
	if err != nil || len(q) != 2 || q[0].Text != "first" || q[1].Text != "second" {
		t.Fatalf("queued = %+v, %v", q, err)
	}
	if err := s.Unqueue(ctx, "s", q[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := s.SendQueuedNow(ctx, "s", q[1].ID); err != nil {
		t.Fatal(err)
	}
	if q, _ := s.Queued(ctx, "s"); len(q) != 0 {
		t.Fatalf("queue not empty: %+v", q)
	}
	got, _ := s.session(ctx, "s")
	if len(got.Spec.Inbox) != 2 || got.Spec.Inbox[1].Text != "second" || got.Spec.Inbox[1].Queued {
		t.Fatalf("inbox = %+v", got.Spec.Inbox)
	}
	if err := s.Unqueue(ctx, "s", got.Spec.Inbox[0].ID); !errors.Is(err, ErrDelivered) {
		t.Fatalf("unqueue a plain message: %v", err)
	}
}
