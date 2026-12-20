package cli

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/tiny-systems/tiny/internal/settings"
	"github.com/tiny-systems/tiny/internal/workload"
)

// tiny init records the sidecar this release's helpers run, over the one
// an older release recorded: a member's helper may run no other.
func TestInitRecordsTheHelperSidecar(t *testing.T) {
	s, c := deliverStore(t, "system:admin")
	cm := &corev1.ConfigMap{}
	key := client.ObjectKey{Namespace: "agents", Name: settings.Name}
	if err := c.Get(t.Context(), key, cm); err != nil {
		t.Fatal(err)
	}
	cm.Data[settings.KeyHelperSidecar] = "ghcr.io/tiny-systems/controller:0.1.0"
	if err := c.Update(t.Context(), cm); err != nil {
		t.Fatal(err)
	}
	if err := initNamespace(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(t.Context(), key, cm); err != nil {
		t.Fatal(err)
	}
	if got := cm.Data[settings.KeyHelperSidecar]; got != workload.DefaultSidecarImage() {
		t.Fatalf("recorded %q, want %q", got, workload.DefaultSidecarImage())
	}
	// And labels the namespace (it wasn't): the member sandbox binds there.
	ns := &corev1.Namespace{}
	if err := c.Get(t.Context(), client.ObjectKey{Name: "agents"}, ns); err != nil {
		t.Fatal(err)
	}
	if ns.Labels[settings.RuntimeLabel] != "true" {
		t.Fatalf("namespace labels %v, want %s=true", ns.Labels, settings.RuntimeLabel)
	}
}
