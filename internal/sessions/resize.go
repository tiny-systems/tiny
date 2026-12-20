package sessions

import (
	"context"
	"fmt"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/workload"
)

// Resize changes how much CPU and memory a session's agent gets ("2",
// "4Gi"; empty asks for nothing). The session's pod is replaced, about
// half a minute: the workspace and conversation stay, and the agent
// resumes as it does after a wake. A paused session takes the new size
// when it is resumed. A size no node can hold is refused, naming the
// biggest there is.
func (s *Store) Resize(ctx context.Context, name, cpu, memory string) error {
	want := &agentsv1.SessionResources{CPU: cpu, Memory: memory}
	if cpu == "" && memory == "" {
		want = nil
	}
	if err := s.fitsANode(ctx, cpu, memory); err != nil {
		return err
	}
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		se := &agentsv1.Session{}
		if err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: name}, se); err != nil {
			return err
		}
		se.Spec.Resources = want
		return s.Kube.Client.Update(ctx, se)
	}); err != nil {
		return err
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		dep := &appsv1.Deployment{}
		if err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: name + "-agent"}, dep); err != nil {
			return err
		}
		cs := dep.Spec.Template.Spec.Containers
		for i := range cs {
			if cs[i].Name == agentContainer {
				cs[i].Resources = workload.AgentResources(want)
			}
		}
		// The pod is replaced anyway: with the API token in its sidecar.
		workload.NarrowToken(&dep.Spec.Template.Spec)
		return s.Kube.Client.Update(ctx, dep)
	})
}

// fitsANode refuses a size bigger than every node's allocatable CPU or
// memory: its pod would wait forever for a machine. Nodes that can't be
// listed (no permission) don't stop a resize.
func (s *Store) fitsANode(ctx context.Context, cpu, memory string) error {
	var wantCPU, wantMem resource.Quantity
	var err error
	if cpu != "" {
		if wantCPU, err = resource.ParseQuantity(cpu); err != nil {
			return fmt.Errorf("CPU %q isn't a size: try 2 or 500m", cpu)
		}
	}
	if memory != "" {
		if wantMem, err = resource.ParseQuantity(memory); err != nil {
			return fmt.Errorf("memory %q isn't a size: try 4Gi", memory)
		}
	}
	nodes := &corev1.NodeList{}
	if err := s.Kube.Client.List(ctx, nodes); err != nil || len(nodes.Items) == 0 {
		return nil
	}
	var maxCPU, maxMem resource.Quantity
	for _, n := range nodes.Items {
		if c := n.Status.Allocatable.Cpu(); c.Cmp(maxCPU) > 0 {
			maxCPU = c.DeepCopy()
		}
		if m := n.Status.Allocatable.Memory(); m.Cmp(maxMem) > 0 {
			maxMem = m.DeepCopy()
		}
	}
	if cpu != "" && wantCPU.Cmp(maxCPU) > 0 {
		return fmt.Errorf("%s CPUs is more than any machine here has: the biggest has %s", cpu, maxCPU.String())
	}
	if memory != "" && wantMem.Cmp(maxMem) > 0 {
		return fmt.Errorf("%s of memory is more than any machine here has: the biggest has %.1f GB", memory, maxMem.AsApproximateFloat64()/(1<<30))
	}
	return nil
}

// RestartedAtAnnotation, on a session's pod template, is when Restart last
// replaced its pod (as kubectl rollout restart does).
const RestartedAtAnnotation = "tinysystems.io/restarted-at"

// Restart replaces a session's pod with a fresh one, on the release's
// images and the garden's internet route as they are now, the way a wake
// does: for a helper that stopped on an error that's since been fixed
// (a site allowed, a sign-in added). The workspace and conversation stay.
// A paused session is resumed.
func (s *Store) Restart(ctx context.Context, name string) error {
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		dep := &appsv1.Deployment{}
		if err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: name + "-agent"}, dep); err != nil {
			return err
		}
		if dep.Spec.Template.Annotations == nil {
			dep.Spec.Template.Annotations = map[string]string{}
		}
		dep.Spec.Template.Annotations[RestartedAtAnnotation] = time.Now().UTC().Format(time.RFC3339)
		// Its new pod comes with the API token in its sidecar only.
		workload.NarrowToken(&dep.Spec.Template.Spec)
		return s.Kube.Client.Update(ctx, dep)
	}); err != nil {
		return err
	}
	return s.Resume(ctx, name)
}
