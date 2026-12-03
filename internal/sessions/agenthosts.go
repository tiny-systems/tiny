package sessions

import (
	"bufio"
	"context"
	"errors"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/tiny-systems/tiny/internal/addons"
	"github.com/tiny-systems/tiny/internal/egressproxy"
	"github.com/tiny-systems/tiny/internal/settings"
	"github.com/tiny-systems/tiny/internal/workload"
)

// AgentHosts are the hosts a running session of each agent talks to. An
// allow-list without them lets the session start and then stall at the
// agent's own sign-in, which nobody sees until they look. Allow-lists
// written before an agent existed are the usual case: the list is the
// namespace's own and upgrades never widen it.
var AgentHosts = map[string][]string{
	workload.AgentClaude: {"api.anthropic.com"},
	workload.AgentCodex:  {"api.openai.com", "chatgpt.com"},
	// Google sign-in refreshes at oauth2 and runs through Code Assist
	// (cloudcode-pa); an API key goes to generativelanguage.
	workload.AgentGemini: {"oauth2.googleapis.com", "cloudcode-pa.googleapis.com", "generativelanguage.googleapis.com"},
}

// MissingAgentHosts lists the hosts agent needs that the namespace's
// allow-list refuses. Nil when the allow-list is off or unreadable.
func (s *Store) MissingAgentHosts(ctx context.Context, agent string) []string {
	if agent == "" {
		agent = workload.AgentClaude
	}
	eg, err := s.EgressState(ctx)
	if err != nil || eg.Mode != EgressAllowList {
		return nil
	}
	// With the model gateway on, the proxy itself carries the agent's
	// traffic to its API.
	if cfg, err := settings.Load(ctx, s.Kube.Client, s.Kube.Namespace); err == nil &&
		(agent == workload.AgentClaude && cfg.ModelGateway != "" || agent == workload.AgentGemini && cfg.GeminiGateway) {
		return nil
	}
	return missingHosts(egressproxy.NewRules(eg.Hosts), AgentHosts[agent])
}

func missingHosts(rules *egressproxy.Rules, want []string) []string {
	var missing []string
	for _, h := range want {
		if !rules.Allows(h) {
			missing = append(missing, h)
		}
	}
	return missing
}

// allowAgentHosts refuses a create whose agent the allow-list would cut
// off, or, with allow, adds the missing hosts first.
func (s *Store) allowAgentHosts(ctx context.Context, agent string, allow bool) error {
	missing := s.MissingAgentHosts(ctx, agent)
	if len(missing) == 0 {
		return nil
	}
	if !allow {
		if agent == "" {
			agent = workload.AgentClaude
		}
		return &MissingHostsError{Hosts: missing, For: "a " + agent + " session"}
	}
	since := metav1.Now()
	for _, h := range missing {
		if _, err := s.AllowHost(ctx, h); err != nil {
			return err
		}
	}
	// The proxy sees the edit only when the ConfigMap's file changes in its
	// pod, up to a minute later. An agent started before that is refused
	// at its own sign-in and does not try again.
	return s.waitForAllowListReload(ctx, since, allowListReloadWait)
}

// allowListReloadWait bounds the wait for the proxy to pick up an edit:
// the kubelet's ConfigMap sync plus the proxy's own re-read.
var allowListReloadWait = 2 * time.Minute

// ErrAllowListNotReloaded means the hosts were added but the proxy had
// not picked them up in time.
var ErrAllowListNotReloaded = errors.New("the sites were allowed, but the egress proxy has not picked them up yet: start the session again in a minute")

// waitForAllowListReload waits until every running proxy pod logs a
// reload after since.
func (s *Store) waitForAllowListReload(ctx context.Context, since metav1.Time, limit time.Duration) error {
	if s.Kube.RESTConfig == nil {
		return nil // a fake client in tests: nothing to wait for
	}
	cs, err := kubernetes.NewForConfig(s.Kube.RESTConfig)
	if err != nil {
		return err
	}
	deadline := time.Now().Add(limit)
	for {
		if done, err := proxiesReloaded(ctx, cs, s.Kube.Namespace, since); err != nil || done {
			return err
		}
		if time.Now().After(deadline) {
			return ErrAllowListNotReloaded
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
}

func proxiesReloaded(ctx context.Context, cs kubernetes.Interface, ns string, since metav1.Time) (bool, error) {
	pods, err := cs.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: "app=" + addons.ProxyName})
	if err != nil {
		return false, err
	}
	running := 0
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.Status.Phase != corev1.PodRunning {
			continue
		}
		running++
		if !reloadedSince(ctx, cs, ns, p.Name, since) {
			return false, nil
		}
	}
	return running > 0, nil
}

func reloadedSince(ctx context.Context, cs kubernetes.Interface, ns, pod string, since metav1.Time) bool {
	stream, err := cs.CoreV1().Pods(ns).GetLogs(pod, &corev1.PodLogOptions{SinceTime: &since}).Stream(ctx)
	if err != nil {
		return false
	}
	defer func() { _ = stream.Close() }()
	sc := bufio.NewScanner(stream)
	for sc.Scan() {
		if strings.Contains(sc.Text(), reloadedLine) {
			return true
		}
	}
	return false
}

// reloadedLine is what the proxy logs when it takes up an edited list
// (egressproxy.WatchRules).
const reloadedLine = "egress allow-list reloaded"
