package cli

import (
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/roles"
	"github.com/tiny-systems/tiny/internal/workload"
)

// TestCourierSkipsMembersHelpers: the Actions courier pushes bundles with
// the owner's token, so it lifts them only from helpers of people with
// repo access: never a member's, and never a pod whose Session is gone.
func TestCourierSkipsMembersHelpers(t *testing.T) {
	member := roles.MemberUsername("agents", "y")
	helper := func(name, owner string) *agentsv1.Session {
		return &agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: name},
			Spec: agentsv1.SessionSpec{Task: "t", Owner: owner}}
	}
	pod := func(session string, phase corev1.PodPhase) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: session + "-agent-a-b",
			Labels: map[string]string{"app": "tiny-session", workload.SessionLabel: session}},
			Status: corev1.PodStatus{Phase: phase}}
	}
	s, _ := deliverStore(t, "owner",
		helper("owners", "kubernetes-admin"), pod("owners", corev1.PodRunning),
		helper("unowned", ""), pod("unowned", corev1.PodRunning),
		helper("m-y--hers", member), pod("m-y--hers", corev1.PodRunning),
		pod("gone", corev1.PodRunning),
		helper("asleep", "kubernetes-admin"), pod("asleep", corev1.PodPending),
	)
	pods, err := courierPods(t.Context(), s.Kube)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(pods))
	for _, p := range pods {
		got = append(got, p.Labels[workload.SessionLabel])
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"owners", "unowned"}) {
		t.Fatalf("courier lifts bundles from %v, want [owners unowned]", got)
	}
}
