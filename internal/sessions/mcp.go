package sessions

import (
	"context"
	"slices"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/workload"
)

// MCPCallbackPort is where the agent waits for the browser after signing
// in to the session's i-th MCP server; forward it to sign in from a
// laptop.
func MCPCallbackPort(i int) int { return workload.MCPCallbackPort(i) }

// SetMCPServers replaces a session's extra MCP servers. The agent reads
// them at start, so its pod restarts, keeping files and conversation.
func (s *Store) SetMCPServers(ctx context.Context, name string, servers []agentsv1.MCPServer) error {
	if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		se, err := s.session(ctx, name)
		if err != nil {
			return err
		}
		se.Spec.MCPServers = servers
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
				cs[i].Env = withMCPEnv(cs[i].Env, servers)
			}
		}
		return s.Kube.Client.Update(ctx, dep)
	})
}

// withMCPEnv swaps the MCP env vars in env for those of servers.
func withMCPEnv(env []corev1.EnvVar, servers []agentsv1.MCPServer) []corev1.EnvVar {
	env = slices.DeleteFunc(env, func(e corev1.EnvVar) bool { return slices.Contains(workload.MCPEnvNames, e.Name) })
	return append(env, workload.MCPEnv(servers)...)
}

// ForwardMCPSignIn forwards the sign-in return port of the session's
// i-th MCP server from this machine into its pod, until ctx ends, so a
// browser sign-in started there can finish here.
func (s *Store) ForwardMCPSignIn(ctx context.Context, pod string, i int) error {
	return s.forwardPort(ctx, pod, MCPCallbackPort(i))
}
