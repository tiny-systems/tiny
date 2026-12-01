package workload

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
)

func envValue(env []corev1.EnvVar, name string) (string, bool) {
	for _, e := range env {
		if e.Name == name {
			return e.Value, true
		}
	}
	return "", false
}

func TestMCPEnvEmptyListAddsNothing(t *testing.T) {
	if got := mcpEnv(nil); got != nil {
		t.Fatalf("mcpEnv(nil) = %v, want nil", got)
	}
	spec := podFor(t, testSession("u1"))
	for _, c := range spec.Containers {
		if c.Name != "agent" {
			continue
		}
		if _, ok := envValue(c.Env, "TINY_MCP_CONFIG"); ok {
			t.Fatal("agent container has TINY_MCP_CONFIG with no mcpServers")
		}
		return
	}
	t.Fatal("no agent container")
}

func TestMCPEnvHTTPAndStdio(t *testing.T) {
	servers := []agentsv1.MCPServer{
		{Name: "bp", URL: "http://director:8080/mcp/run/abc"},
		{Name: "pw", Command: "npx", Args: []string{"@playwright/mcp", "--headless"}},
	}
	env := mcpEnv(servers)

	cfg, ok := envValue(env, "TINY_MCP_CONFIG")
	if !ok {
		t.Fatal("TINY_MCP_CONFIG missing")
	}
	var got, want any
	if err := json.Unmarshal([]byte(cfg), &got); err != nil {
		t.Fatal(err)
	}
	wantJSON := `{"mcpServers":{"bp":{"type":"http","url":"http://director:8080/mcp/run/abc","oauth":{"callbackPort":47101}},"pw":{"command":"npx","args":["@playwright/mcp","--headless"]}}}`
	if err := json.Unmarshal([]byte(wantJSON), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("TINY_MCP_CONFIG = %s", cfg)
	}

	args, _ := envValue(env, "TINY_CODEX_MCP_ARGS")
	wantArgs := `-c mcp_servers.bp.url="http://director:8080/mcp/run/abc" -c mcp_servers.pw.command="npx" -c mcp_servers.pw.args=["@playwright/mcp","--headless"]`
	if args != wantArgs {
		t.Fatalf("TINY_CODEX_MCP_ARGS = %s\nwant %s", args, wantArgs)
	}

	// Gemini's entries splice into its settings.json after tiny's own
	// server: wrapped in braces they must be the same servers.
	gem, _ := envValue(env, "TINY_GEMINI_MCP")
	var gemGot any
	if err := json.Unmarshal([]byte(`{"tiny":{}`+gem+`}`), &gemGot); err != nil {
		t.Fatalf("TINY_GEMINI_MCP = %s: %v", gem, err)
	}
	wantGem := want.(map[string]any)["mcpServers"].(map[string]any)
	wantGem["tiny"] = map[string]any{}
	delete(wantGem["bp"].(map[string]any), "oauth") // Claude's sign-in port only
	if !reflect.DeepEqual(gemGot, wantGem) {
		t.Fatalf("TINY_GEMINI_MCP = %s", gem)
	}

	s := testSession("u2")
	s.Spec.MCPServers = servers
	for _, c := range podFor(t, s).Containers {
		if c.Name == "agent" {
			if _, ok := envValue(c.Env, "TINY_MCP_CONFIG"); !ok {
				t.Fatal("agent container missing TINY_MCP_CONFIG")
			}
		}
	}
}

// node/ is a few hundred MB: only gemini sessions copy it.
func TestInjectCopiesNodeOnlyForGemini(t *testing.T) {
	s := testSession("u3")
	if got := injectScript(s); !strings.Contains(got, `[ "$f" = /opt/tiny/node ]`) {
		t.Fatalf("claude session copies node: %s", got)
	}
	s.Spec.Agent = AgentGemini
	if got := injectScript(s); got != "cp -a /opt/tiny/* /tiny/" {
		t.Fatalf("gemini session: %s", got)
	}
}

// tiny-agent-env reaches every session whole; each one blanks the other
// agents' sign-ins so a Claude session never holds the Google login.
func TestSessionHoldsOnlyItsOwnAgentsCredentials(t *testing.T) {
	blanked := func(s *agentsv1.Session) map[string]bool {
		out := map[string]bool{}
		for _, c := range podFor(t, s).Containers {
			if c.Name != "agent" {
				continue
			}
			for _, e := range c.Env {
				if e.Value == "" && e.ValueFrom == nil {
					out[e.Name] = true
				}
			}
		}
		return out
	}
	claude := testSession("c1")
	b := blanked(claude)
	if !b["TINY_GEMINI_OAUTH_JSON"] || !b["TINY_CODEX_AUTH_JSON"] || !b["GEMINI_API_KEY"] || b["CLAUDE_CODE_OAUTH_TOKEN"] {
		t.Fatalf("claude session blanks %v", b)
	}
	gemini := testSession("g1")
	gemini.Spec.Agent = AgentGemini
	b = blanked(gemini)
	if b["TINY_GEMINI_OAUTH_JSON"] || b["GEMINI_API_KEY"] || !b["CLAUDE_CODE_OAUTH_TOKEN"] || !b["ANTHROPIC_AUTH_TOKEN"] || !b["OPENAI_API_KEY"] {
		t.Fatalf("gemini session blanks %v", b)
	}
}
