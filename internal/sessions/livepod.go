package sessions

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/tiny-systems/tiny/internal/workload"
)

// LivePod is the pod that currently is the session, picked the same way
// the fleet screen picks it, or nil when it has none (paused, finished,
// or not created yet).
func (s *Store) LivePod(ctx context.Context, session string) (*corev1.Pod, error) {
	pods := &corev1.PodList{}
	if err := s.Kube.Client.List(ctx, pods, client.InNamespace(s.Kube.Namespace),
		client.MatchingLabels{appLabelKey: "tiny-session", workload.SessionLabel: session}); err != nil {
		return nil, fmt.Errorf("list pods: %w", err)
	}
	var cur *corev1.Pod
	for i := range pods.Items {
		if p := &pods.Items[i]; cur == nil || betterPod(p, cur) {
			cur = p
		}
	}
	return cur, nil
}
