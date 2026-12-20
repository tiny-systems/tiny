package sessions

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/settings"
	"github.com/tiny-systems/tiny/internal/workload"
)

// TestRowsShowAnOldSidecar: a helper still running the tiny-mcp from
// before the update is marked, so the app can offer a restart; one on the
// recorded release, or with nothing recorded to compare with, isn't.
func TestRowsShowAnOldSidecar(t *testing.T) {
	helper := func(name string) *agentsv1.Session {
		return &agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: name}}
	}
	pod := func(session, sidecar string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: session + "-agent-abc-def",
				Labels: map[string]string{appLabelKey: sessionApp, workload.SessionLabel: session}},
			Spec: corev1.PodSpec{Containers: []corev1.Container{
				{Name: agentContainer, Image: "ghcr.io/tiny-systems/agent:0.3.0"},
				{Name: workload.SidecarContainer, Image: sidecar},
			}},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		}
	}
	objs := []client.Object{
		helper("old"), pod("old", "ghcr.io/tiny-systems/tiny-mcp:0.2.1"),
		helper("new"), pod("new", "ghcr.io/tiny-systems/tiny-mcp:0.3.0"),
		helper("asleep"),
	}
	load := func(data map[string]string) map[string]bool {
		t.Helper()
		list := append([]client.Object{}, objs...)
		if data != nil {
			list = append(list, switchboard(data))
		}
		s, _ := modelAuthStore(t, list...)
		snap, err := s.Load(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		for _, r := range snap.Rows {
			got[r.Name] = r.OldSidecar
		}
		return got
	}
	got := load(map[string]string{settings.KeyHelperSidecar: "ghcr.io/tiny-systems/tiny-mcp:0.3.0"})
	if !got["old"] || got["new"] || got["asleep"] {
		t.Errorf("recorded 0.3.0: %v, want only old marked", got)
	}
	// A person's override is what helpers should run.
	got = load(map[string]string{settings.KeyHelperSidecar: "ghcr.io/tiny-systems/tiny-mcp:0.3.0",
		"sidecarImage": "ghcr.io/tiny-systems/tiny-mcp:0.2.1"})
	if got["old"] || !got["new"] {
		t.Errorf("override 0.2.1: %v, want only new marked", got)
	}
	if got := load(nil); got["old"] || got["new"] {
		t.Errorf("nothing recorded: %v, want none marked", got)
	}
}
