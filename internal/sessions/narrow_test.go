package sessions

import (
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/tiny-systems/tiny/internal/workload"
)

// oldTemplate is a helper's pod as tiny built it before the token moved
// to the sidecar: the cluster mounts its token in every container.
func oldTemplate(t *testing.T, c client.Client) {
	t.Helper()
	var d appsv1.Deployment
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "nap-agent"}, &d); err != nil {
		t.Fatal(err)
	}
	d.Spec.Template.Spec.AutomountServiceAccountToken = nil
	d.Spec.Template.Spec.Containers = append(d.Spec.Template.Spec.Containers,
		corev1.Container{Name: "tiny-mcp", Image: "ghcr.io/tiny-systems/controller:main"})
	if err := c.Update(t.Context(), &d); err != nil {
		t.Fatal(err)
	}
}

func narrowed(t *testing.T, c client.Client) bool {
	t.Helper()
	var d appsv1.Deployment
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "nap-agent"}, &d); err != nil {
		t.Fatal(err)
	}
	spec := d.Spec.Template.Spec.DeepCopy()
	return !workload.NarrowToken(spec) && spec.AutomountServiceAccountToken != nil && !*spec.AutomountServiceAccountToken
}

// An owner's helper made before the update keeps the cluster's token in
// its agent container until it next wakes, resumes or restarts: then it
// comes back with the token in its sidecar only. A live helper isn't
// restarted for it.
func TestWakeNarrowsOldHelper(t *testing.T) {
	for _, step := range []struct {
		name string
		do   func(*Store) error
	}{
		{"wake", func(s *Store) error { _, err := s.Wake(t.Context(), "nap"); return err }},
		{"resume", func(s *Store) error { return s.Resume(t.Context(), "nap") }},
		{"restart", func(s *Store) error { return s.Restart(t.Context(), "nap") }},
	} {
		t.Run(step.name, func(t *testing.T) {
			s, c := sleepFixture(t, false)
			oldTemplate(t, c)
			if narrowed(t, c) {
				t.Fatal("the fixture is already narrowed")
			}
			if err := step.do(s); err != nil {
				t.Fatal(err)
			}
			if !narrowed(t, c) {
				t.Fatalf("%s left the agent container with the cluster's token", step.name)
			}
		})
	}
	// Going to sleep restarts nothing and changes no template.
	s, c := sleepFixture(t, false)
	oldTemplate(t, c)
	if err := s.Pause(t.Context(), "nap"); err != nil {
		t.Fatal(err)
	}
	if narrowed(t, c) {
		t.Error("pausing reshaped the helper's pods")
	}
}
