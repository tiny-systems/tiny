package sessions

import (
	"errors"
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/workload"
)

// An allow-list written before Gemini existed lacks its hosts: Create
// refuses up front, naming them, instead of starting a session that
// stalls at Gemini's own sign-in. AllowHosts adds them and goes on.
func TestCreateRefusesAnAgentTheAllowListCutsOff(t *testing.T) {
	s, _ := modelAuthStore(t, switchboard(map[string]string{"egress": trueWord, "egressProxy": trueWord}),
		allowList("api.anthropic.com\n.openai.com\nchatgpt.com\noauth2.googleapis.com\n"))
	ctx := t.Context()

	_, err := s.Create(ctx, CreateOpts{Name: "g", Agent: workload.AgentGemini, Task: "x"})
	var missing *MissingHostsError
	if !errors.As(err, &missing) || strings.Join(missing.Hosts, ",") != "cloudcode-pa.googleapis.com,generativelanguage.googleapis.com" {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "a gemini session needs") {
		t.Errorf("message %q", err)
	}
	if err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: "agents", Name: "g"}, &agentsv1.Session{}); err == nil {
		t.Fatal("a refused create must not leave a session behind")
	}

	// Claude and Codex have what they need.
	for _, agent := range []string{"", workload.AgentClaude, workload.AgentCodex} {
		if got := s.MissingAgentHosts(ctx, agent); got != nil {
			t.Errorf("%q: missing %v", agent, got)
		}
	}

	if _, err := s.Create(ctx, CreateOpts{Name: "g", Agent: workload.AgentGemini, Task: "x", AllowHosts: true}); err != nil {
		t.Fatalf("create with AllowHosts: %v", err)
	}
	if got := s.MissingAgentHosts(ctx, workload.AgentGemini); got != nil {
		t.Errorf("still missing %v", got)
	}
}

// No allow-list, nothing to check.
func TestMissingAgentHostsWithoutAnAllowList(t *testing.T) {
	s, _ := modelAuthStore(t, switchboard(map[string]string{"egress": trueWord}))
	if got := s.MissingAgentHosts(t.Context(), workload.AgentGemini); got != nil {
		t.Errorf("fenced namespace: missing %v", got)
	}
}
