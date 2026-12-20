package cli

import (
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/addons"
	"github.com/tiny-systems/tiny/internal/kube"
	"github.com/tiny-systems/tiny/internal/roles"
	"github.com/tiny-systems/tiny/internal/sessions"
	"github.com/tiny-systems/tiny/internal/settings"
)

func deliverStore(t *testing.T, username string, objs ...client.Object) (*sessions.Store, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, appsv1.AddToScheme, rbacv1.AddToScheme, agentsv1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	objs = append(objs,
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "agents"}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: settings.Name},
			Data: map[string]string{"egress": "true", "egressProxy": "true",
				settings.KeyFederationRule: "r", settings.KeyFederationOrganization: "o"}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: addons.ProxyAllowConfigMap},
			Data: map[string]string{"hosts": "api.anthropic.com\n"}},
		&corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: "tiny-egress"},
			Spec: corev1.ServiceSpec{ClusterIP: "10.96.0.77"}},
	)
	c := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	s := &sessions.Store{Kube: &kube.Client{Client: c, Namespace: "agents"}}
	s.SetIdentity(sessions.Identity{Username: username})
	return s, c
}

// TestDeliverEnsureFindsHerHelper: a member's deliver --ensure looks up and
// makes the helper named after her, the same one either way; the owner's
// is named as given.
func TestDeliverEnsureFindsHerHelper(t *testing.T) {
	member := roles.MemberUsername("agents", "y")
	ctx := t.Context()

	// Hers exists: found, nothing new made.
	s, c := deliverStore(t, member, &agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: "m-y--inbox"}})
	name, err := deliverTarget(ctx, s, "inbox", true)
	if err != nil || name != "m-y--inbox" {
		t.Fatalf("target = %q, %v; want m-y--inbox", name, err)
	}
	if err := ensureSession(ctx, s, name, "", false); err != nil {
		t.Fatal(err)
	}
	list := &agentsv1.SessionList{}
	if err := c.List(ctx, list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 {
		t.Fatalf("a second helper was made: %d sessions", len(list.Items))
	}

	// Hers doesn't exist yet: made under the name the lookup used.
	s, c = deliverStore(t, member)
	name, err = deliverTarget(ctx, s, "inbox", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureSession(ctx, s, name, "", false); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, client.ObjectKey{Namespace: "agents", Name: "m-y--inbox"}, &agentsv1.Session{}); err != nil {
		t.Fatalf("her helper wasn't made as m-y--inbox: %v", err)
	}

	// A name hers already is stays as it is; a nested or -agent one is refused.
	if name, err := deliverTarget(ctx, s, "m-y--inbox", true); err != nil || name != "m-y--inbox" {
		t.Fatalf("target = %q, %v", name, err)
	}
	for _, bad := range []string{"m-ann--x", "x-agent"} {
		if _, err := deliverTarget(ctx, s, bad, true); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	// Without --ensure the name is as given: she may deliver to an open
	// helper of someone else's.
	if name, _ := deliverTarget(ctx, s, "owners", false); name != "owners" {
		t.Fatalf("target without --ensure = %q", name)
	}

	// The owner's name is as given.
	s, _ = deliverStore(t, "system:admin")
	if name, err := deliverTarget(ctx, s, "inbox", true); err != nil || name != "inbox" {
		t.Fatalf("owner's target = %q, %v", name, err)
	}
}
