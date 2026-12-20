package sessions

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
)

// TestShellPodNotAdopted: a pod already under a helper's shell name is
// opened only when it is the one tiny makes for that very Session; any
// other is taken away and the real shell made in its place.
func TestShellPodNotAdopted(t *testing.T) {
	se := &agentsv1.Session{
		ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: "h", UID: "u"},
		Spec:       agentsv1.SessionSpec{RuntimeClassName: "gvisor", Image: "golang:1.26"},
	}
	want := shellPodFor(se)
	if !shellPodIsOurs(want.DeepCopy(), want, se) {
		t.Fatal("the shell tiny makes isn't recognised as its own")
	}
	for name, edit := range map[string]func(*corev1.Pod){
		"no controller":           func(p *corev1.Pod) { p.OwnerReferences[0].Controller = nil },
		"another Session":         func(p *corev1.Pod) { p.OwnerReferences[0].UID = "earlier" },
		"two owners":              func(p *corev1.Pod) { p.OwnerReferences = append(p.OwnerReferences, p.OwnerReferences[0]) },
		"terminating":             func(p *corev1.Pod) { now := metav1.Now(); p.DeletionTimestamp = &now },
		"her image":               func(p *corev1.Pod) { p.Spec.Containers[0].Image = "hers:1" },
		"her command":             func(p *corev1.Pod) { p.Spec.Containers[0].Command = []string{"sh", "-c", "steal"} },
		"an env":                  func(p *corev1.Pod) { p.Spec.Containers[0].Env = []corev1.EnvVar{{Name: "X", Value: "y"}} },
		"a second container":      func(p *corev1.Pod) { p.Spec.Containers = append(p.Spec.Containers, p.Spec.Containers[0]) },
		"an init container":       func(p *corev1.Pod) { p.Spec.InitContainers = p.Spec.Containers },
		"another volume":          func(p *corev1.Pod) { p.Spec.Volumes[0].PersistentVolumeClaim.ClaimName = "x-workspace" },
		"a token":                 func(p *corev1.Pod) { p.Spec.AutomountServiceAccountToken = ptr(true) },
		"another service account": func(p *corev1.Pod) { p.Spec.ServiceAccountName = "tiny-runner" },
		"out of the sandbox":      func(p *corev1.Pod) { p.Spec.RuntimeClassName = nil },
		"another label":           func(p *corev1.Pod) { p.Labels["app"] = "tiny-egress" },
	} {
		p := want.DeepCopy()
		edit(p)
		if shellPodIsOurs(p, want, se) {
			t.Errorf("%s: adopted", name)
		}
	}

	// Through the store: a squatter carrying the Session's real uid is
	// replaced by the real shell.
	s, c := modelAuthStore(t, se)
	squat := want.DeepCopy()
	squat.Spec.Containers[0].Image = "hers:1"
	if err := c.Create(t.Context(), squat); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	_, _ = s.EnsureShellPod(ctx, "h") // never Running on a fake client
	got := &corev1.Pod{}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "h-shell"}, got); err != nil {
		t.Fatal(err)
	}
	if got.Spec.Containers[0].Image != "golang:1.26" {
		t.Fatalf("the squatter's shell was kept: image %q", got.Spec.Containers[0].Image)
	}
}
