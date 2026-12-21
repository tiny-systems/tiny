package sessions

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/settings"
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

var signInLink = regexp.MustCompile(`https://[^\s"'<>\x00-\x1f\x7f]+`)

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
	ctx, cancel := context.WithCancel(ctx) // the listener ends with the sign-in
	defer cancel()
	entry, _ := json.Marshal(map[string]any{"type": "http", "url": m.URL, "oauth": map[string]any{"callbackPort": port}})
	pr, pw := io.Pipe()
	stdin, hold := io.Pipe() // kept open: the login may prompt for a pasted link
	defer func() { _ = hold.Close() }()
	done := make(chan error, 1)
	go func() {
		// Claude Code signs in only on a terminal: without one it quits
		// at once ("this isn't an interactive terminal").
		err := s.execTTY(ctx, pod, agentContainer, []string{"sh", "-c", mcpLoginScript, "sh", m.Name, string(entry)}, stdin, pw)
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
		// The browser comes back to this machine: catch it here and type
		// the link it came back with into the sign-in, which waits for it.
		back, err := catchCallback(ctx, port)
		if err != nil {
			return err
		}
		go func() {
			select {
			case u := <-back:
				_, _ = io.WriteString(hold, u+"\r")
			case <-ctx.Done():
			}
		}()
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

// The loopback addresses a browser may reach "localhost" on.
const (
	loopback4 = "127.0.0.1"
	loopback6 = "::1"
)

// catchCallback listens on this machine's port, on both loopback
// families (browsers resolve "localhost" either way), for the browser's
// return from a sign-in page. It sends the full link it came back with,
// once, and stops listening when ctx ends.
func catchCallback(ctx context.Context, port int) (<-chan string, error) {
	back := make(chan string, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("code") == "" && r.URL.Query().Get("error") == "" {
			http.NotFound(w, r)
			return
		}
		select {
		case back <- fmt.Sprintf("http://localhost:%d%s", port, r.URL.RequestURI()):
		default:
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<!doctype html><meta charset="utf-8"><title>Signed in</title><body style="font:16px -apple-system,sans-serif;margin:4em auto;max-width:32em">Signed in. You can close this tab and go back to Tiny Systems.</body>`)
	})
	var servers []*http.Server
	for _, host := range []string{loopback4, loopback6} {
		l, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
		if err != nil {
			if host == loopback6 && len(servers) > 0 {
				continue // no IPv6 loopback here: IPv4 alone will do
			}
			for _, sv := range servers {
				_ = sv.Close()
			}
			return nil, fmt.Errorf("port %d on this machine is busy, so the sign-in cannot come back to it: %w", port, err)
		}
		sv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		servers = append(servers, sv)
		go func() { _ = sv.Serve(l) }()
	}
	go func() {
		<-ctx.Done()
		for _, sv := range servers {
			_ = sv.Close()
		}
	}()
	return back, nil
}

// MCPInheritedAnnotation says which of a session's MCP servers came from
// its greenhouse or its channel: JSON, server name to "greenhouse" or
// "channel".
const MCPInheritedAnnotation = "tinysystems.io/mcp-inherited"

// Where an inherited server came from.
const (
	MCPFromGreenhouse = "greenhouse"
	MCPFromChannel    = "channel"
)

// withInheritedMCP gives a new session its own servers plus those of its
// channel and greenhouse, noting which it took. A command session runs no
// agent to register them with.
func (s *Store) withInheritedMCP(ctx context.Context, se *agentsv1.Session, o CreateOpts, channel []agentsv1.MCPServer) error {
	se.Spec.MCPServers = o.MCPServers
	if len(o.Command) > 0 {
		return nil
	}
	servers, from, err := s.inheritMCP(ctx, o.MCPServers, channel, o.MCPSkip)
	if err != nil {
		return err
	}
	se.Spec.MCPServers = servers
	if len(from) > 0 {
		raw, _ := json.Marshal(from)
		if se.Annotations == nil {
			se.Annotations = map[string]string{}
		}
		se.Annotations[MCPInheritedAnnotation] = string(raw)
	}
	return nil
}

// maxSessionMCP matches the Session CRD's cap on spec.mcpServers.
const maxSessionMCP = 16

// inheritMCP adds the channel's and then the greenhouse's servers for
// every helper to a new session's own, leaving out those it skips and
// those whose name it already has. It returns where each added one came
// from. A client that may not read the greenhouse's settings gets the
// channel's servers only.
func (s *Store) inheritMCP(ctx context.Context, own, channel []agentsv1.MCPServer, skip []string) ([]agentsv1.MCPServer, map[string]string, error) {
	cfg, err := settings.Load(ctx, s.Kube.Client, s.Kube.Namespace)
	if err != nil && !apierrors.IsForbidden(err) {
		return nil, nil, fmt.Errorf("read the greenhouse's MCP servers: %w", err)
	}
	return mergeMCP(own, channel, cfg.MCPServers, skip)
}

func mergeMCP(own, channel, greenhouse []agentsv1.MCPServer, skip []string) ([]agentsv1.MCPServer, map[string]string, error) {
	out := slices.Clone(own)
	have := map[string]bool{}
	for _, m := range own {
		have[m.Name] = true
	}
	from := map[string]string{}
	add := func(list []agentsv1.MCPServer, where string) {
		for _, m := range list {
			if have[m.Name] || slices.Contains(skip, m.Name) {
				continue
			}
			have[m.Name] = true
			from[m.Name] = where
			out = append(out, m)
		}
	}
	// A channel's commands are never inherited, however they got there
	// (SetChannelMCP refuses them; kubectl doesn't).
	add(slices.DeleteFunc(slices.Clone(channel), func(m agentsv1.MCPServer) bool { return m.Command != "" }), MCPFromChannel)
	add(greenhouse, MCPFromGreenhouse)
	if len(out) > maxSessionMCP {
		return nil, nil, fmt.Errorf("this helper would have %d MCP servers with the greenhouse's and the project's; a helper can have %d, so leave some out", len(out), maxSessionMCP)
	}
	return out, from, nil
}

// GreenhouseMCP returns the MCP servers every new helper in the
// greenhouse starts with.
func (s *Store) GreenhouseMCP(ctx context.Context) ([]agentsv1.MCPServer, error) {
	cfg, err := settings.Load(ctx, s.Kube.Client, s.Kube.Namespace)
	return cfg.MCPServers, err
}

// SetGreenhouseMCP replaces the MCP servers every new helper in the
// greenhouse starts with. Helpers already running keep theirs.
func (s *Store) SetGreenhouseMCP(ctx context.Context, servers []agentsv1.MCPServer) error {
	if err := agentsv1.CheckMCPList(servers, settings.MaxMCPServers); err != nil {
		return err
	}
	raw := ""
	if len(servers) > 0 {
		b, err := json.Marshal(servers)
		if err != nil {
			return err
		}
		raw = string(b)
	}
	return s.setSettingKeys(ctx, map[string]string{settings.KeyMCPServers: raw})
}

// SetChannelMCP replaces the MCP servers every new helper in a channel
// starts with. Helpers already in it keep theirs.
//
// Only servers reached by address: a channel can be edited by more people
// than the greenhouse's settings, and a command would run inside every
// helper created in it, its owner's too.
func (s *Store) SetChannelMCP(ctx context.Context, name string, servers []agentsv1.MCPServer) error {
	if err := agentsv1.CheckMCPList(servers, 8); err != nil {
		return err
	}
	if err := webOnly(servers); err != nil {
		return err
	}
	return s.editChannel(ctx, name, func(c *agentsv1.Channel) { c.Spec.MCPServers = servers })
}

// webOnly refuses servers started as a command.
func webOnly(servers []agentsv1.MCPServer) error {
	for _, m := range servers {
		if m.Command != "" {
			return fmt.Errorf("MCP server %s runs a command; a channel can only list servers reached by address (put commands on the greenhouse with tiny mcp add)", m.Name)
		}
	}
	return nil
}
