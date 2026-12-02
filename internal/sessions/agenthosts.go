package sessions

import (
	"context"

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
	if agent == workload.AgentClaude {
		// With the model gateway on, the proxy itself carries Claude's
		// traffic to the API.
		if cfg, err := settings.Load(ctx, s.Kube.Client, s.Kube.Namespace); err == nil && cfg.ModelGateway != "" {
			return nil
		}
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
	for _, h := range missing {
		if _, err := s.AllowHost(ctx, h); err != nil {
			return err
		}
	}
	return nil
}
