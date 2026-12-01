package sessions

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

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

// mcpLoginScript registers the server in the agent's own Claude config
// (where `claude mcp login` looks; the session's --mcp-config is not) and
// runs the login, which prints the sign-in link and waits for the browser
// to come back to the server's callback port.
const mcpLoginScript = `export PATH="/tiny/bin:/opt/tiny/bin:$PATH" HOME=/workspace CLAUDE_CONFIG_DIR=/workspace/.claude
claude mcp add-json -s user "$1" "$2" >/dev/null 2>&1 || true
exec claude mcp login "$1" --no-browser`

var signInLink = regexp.MustCompile(`https://[^\s"'<>\x1b]+`)

// MCPLogin signs the agent in to its i-th MCP server from this machine:
// it starts the login in the pod, forwards the server's callback port
// here, hands the sign-in link to open, and returns once the login is
// saved in the workspace (it outlives restarts). The running agent picks
// it up when it restarts.
func (s *Store) MCPLogin(ctx context.Context, pod string, servers []agentsv1.MCPServer, i int, open func(string) error) error {
	if i < 0 || i >= len(servers) || servers[i].URL == "" {
		return errors.New("no such web MCP server")
	}
	m := servers[i]
	port := MCPCallbackPort(i)
	entry, _ := json.Marshal(map[string]any{"type": "http", "url": m.URL, "oauth": map[string]any{"callbackPort": port}})
	pr, pw := io.Pipe()
	stdin, hold := io.Pipe() // kept open: the login may prompt for a pasted link
	defer func() { _ = hold.Close() }()
	done := make(chan error, 1)
	go func() {
		err := s.execStream(ctx, pod, agentContainer, []string{"sh", "-c", mcpLoginScript, "sh", m.Name, string(entry)}, stdin, pw, pw)
		_ = pw.CloseWithError(err)
		done <- err
	}()
	opened := false
	var tail []string
	sc := bufio.NewScanner(pr)
	for sc.Scan() {
		line := sc.Text()
		tail = append(tail[max(0, len(tail)-4):], line)
		link := signInLink.FindString(line)
		if opened || link == "" || !strings.Contains(link, "redirect_uri") {
			continue
		}
		if p, err := callbackPort(link); err != nil || p != port {
			return fmt.Errorf("the sign-in comes back to an unexpected address: %v", err)
		}
		if err := s.forwardPort(ctx, pod, port); err != nil {
			return err
		}
		if err := open(link); err != nil {
			return fmt.Errorf("open the sign-in page: %w", err)
		}
		opened = true
	}
	if err := <-done; err != nil {
		if ctx.Err() != nil {
			return errors.New("the sign-in wasn't finished in time")
		}
		return fmt.Errorf("signing in to %s failed: %s", m.Name, strings.Join(tail, " "))
	}
	if !opened {
		return fmt.Errorf("%s gave no sign-in link: %s", m.Name, strings.Join(tail, " "))
	}
	return nil
}
