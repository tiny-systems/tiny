package sessions

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

// FreeMemory is the greenhouse's allocatable memory minus what running
// pods already request: what a new run can count on.
func (s *Store) FreeMemory(ctx context.Context) (resource.Quantity, error) {
	nodes := &corev1.NodeList{}
	if err := s.Kube.Client.List(ctx, nodes); err != nil {
		return resource.Quantity{}, fmt.Errorf("list nodes: %w", err)
	}
	free := resource.Quantity{}
	for _, n := range nodes.Items {
		free.Add(*n.Status.Allocatable.Memory())
	}
	pods := &corev1.PodList{}
	if err := s.Kube.Client.List(ctx, pods); err != nil {
		return resource.Quantity{}, fmt.Errorf("list pods: %w", err)
	}
	for _, p := range pods.Items {
		if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		for _, c := range p.Spec.Containers {
			if m, ok := c.Resources.Requests[corev1.ResourceMemory]; ok {
				free.Sub(m)
			}
		}
	}
	return free, nil
}

// gib formats a memory size the way people read it: 5 GiB, 2.1 GiB.
func gib(q resource.Quantity) string {
	v := float64(q.Value()) / (1 << 30)
	if v == float64(int64(v)) {
		return fmt.Sprintf("%d GiB", int64(v))
	}
	return fmt.Sprintf("%.1f GiB", v)
}
