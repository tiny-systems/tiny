package fleet

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/runtimeinstall"
	"github.com/tiny-systems/tiny/internal/settings"
)

// Stamped namespaces and pre-stamp installs (a switchboard ConfigMap) are
// found, with their helper counts; other namespaces are not.
func TestDiscoverFindsStampedAndOlderGreenhouses(t *testing.T) {
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, agentsv1.AddToScheme} {
		if err := add(s); err != nil {
			t.Fatal(err)
		}
	}
	ns := func(name string, ann map[string]string) *corev1.Namespace {
		return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Annotations: ann}}
	}
	c := clientfake.NewClientBuilder().WithScheme(s).WithObjects(
		ns("team-a", map[string]string{runtimeinstall.StampVersionKey: "v0.19.45", runtimeinstall.StampHashKey: "h"}),
		ns("team-b", nil), ns("kube-system", nil),
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "team-b", Name: settings.Name}},
		&agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "s-1"}},
		&agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "s-2"}},
	).Build()
	got, err := DiscoverWith(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != (Found{Namespace: "team-a", Version: "v0.19.45", Helpers: 2}) ||
		got[1] != (Found{Namespace: "team-b", Helpers: 0}) {
		t.Fatalf("found %+v", got)
	}
}
