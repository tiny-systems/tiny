package actions

import (
	"errors"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/workload"
)

// TestCreateSessionRefusesATakenName: an approved new session asking for
// a name whose workspace or Deployment is already there is refused before
// any Session is made, and what is there is left as it was.
func TestCreateSessionRefusesATakenName(t *testing.T) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, appsv1.AddToScheme, agentsv1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	q := &agentsv1.Question{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "q"}}
	for name, o := range map[string]client.Object{
		"the owner's own disk":     &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "docs-workspace"}},
		"a Deployment of the name": &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "docs-agent"}},
	} {
		c := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(o).Build()
		_, err := createSession(t.Context(), c, q, map[string]string{"task": "t", "name": "docs"})
		if !errors.Is(err, workload.ErrNameTaken) {
			t.Errorf("%s: %v, want the name refused", name, err)
		}
		list := &agentsv1.SessionList{}
		if err := c.List(t.Context(), list); err != nil {
			t.Fatal(err)
		}
		if len(list.Items) != 0 {
			t.Errorf("%s: a Session was made", name)
		}
		if err := c.Get(t.Context(), client.ObjectKeyFromObject(o), o.DeepCopyObject().(client.Object)); err != nil {
			t.Errorf("%s: taken away: %v", name, err)
		}
	}
}

// TestCreateSessionOnAnExistingSession: a Session of that name, with its
// parts, still gets the API's "already exists", not the taken-name
// refusal.
func TestCreateSessionOnAnExistingSession(t *testing.T) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, appsv1.AddToScheme, agentsv1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	c := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "docs"}},
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "docs-workspace"}},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "docs-agent"}},
	).Build()
	q := &agentsv1.Question{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "q"}}
	_, err := createSession(t.Context(), c, q, map[string]string{"task": "t", "name": "docs"})
	if err == nil || errors.Is(err, workload.ErrNameTaken) || !apierrors.IsAlreadyExists(errors.Unwrap(err)) {
		t.Fatalf("got %v, want the API's already exists", err)
	}
}
