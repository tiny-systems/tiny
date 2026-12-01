package sessions

import (
	"context"
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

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

// An old CRD prunes the queued flag; queuing then says the message went
// at once instead of pretending it waits.
func TestQueueOnOldCRD(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := agentsv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	se := &agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: "s"}}
	base := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(se).Build()
	fc := interceptor.NewClient(base, interceptor.Funcs{
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			if s, ok := obj.(*agentsv1.Session); ok {
				for i := range s.Spec.Inbox {
					s.Spec.Inbox[i].Queued = false
				}
			}
			return c.Update(ctx, obj, opts...)
		},
	})
	s := &Store{Kube: &kube.Client{Client: fc, Namespace: "agents"}}
	if err := s.QueueText(t.Context(), "s", "later"); !errors.Is(err, ErrQueueUnsupported) {
		t.Fatalf("err = %v", err)
	}
}
