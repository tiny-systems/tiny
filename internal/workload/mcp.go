package workload

import (
	"encoding/json"
	"maps"
	"strings"

	corev1 "k8s.io/api/core/v1"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
)

// MCPCallbackPort is where Claude Code, in the agent container, waits for
// the browser to come back from signing in to the i-th MCP server.
func MCPCallbackPort(i int) int { return mcpCallbackBase + i }

const mcpCallbackBase = 47101

// MCPEnv is mcpEnv for callers outside the package: the env vars to swap
// on a running session's agent container.
func MCPEnv(servers []agentsv1.MCPServer) []corev1.EnvVar { return mcpEnv(servers) }

// MCPEnvNames are the env vars mcpEnv may set.
var MCPEnvNames = []string{"TINY_MCP_CONFIG", "TINY_CODEX_MCP_ARGS", "TINY_GEMINI_MCP"}

// mcpEnv renders spec.mcpServers into the env vars the agent entrypoint
// consumes: claude's --mcp-config JSON, codex's -c overrides, and gemini's
// settings entries (JSON members with a leading comma, spliced in after
// tiny's own server). The CRD
// patterns exclude whitespace, quotes and backslashes, so values go in
// without escaping. Nothing is added for an empty list.
func mcpEnv(servers []agentsv1.MCPServer) []corev1.EnvVar {
	if len(servers) == 0 {
		return nil
	}
	claude := map[string]map[string]any{}
	var codex []string
	for i, m := range servers {
		p := "mcp_servers." + m.Name
		if m.URL != "" {
			// A fixed sign-in return port, so a person's browser can reach
			// it through a port-forward while they sign in.
			claude[m.Name] = map[string]any{"type": "http", "url": m.URL,
				"oauth": map[string]any{"callbackPort": MCPCallbackPort(i)}}
			codex = append(codex, "-c "+p+`.url="`+m.URL+`"`)
			continue
		}
		entry := map[string]any{"command": m.Command}
		codex = append(codex, "-c "+p+`.command="`+m.Command+`"`)
		if len(m.Args) > 0 {
			entry["args"] = m.Args
			codex = append(codex, "-c "+p+`.args=["`+strings.Join(m.Args, `","`)+`"]`)
		}
		claude[m.Name] = entry
	}
	cfg, _ := json.Marshal(map[string]any{"mcpServers": claude})
	var gemini strings.Builder
	for _, m := range servers {
		// Gemini signs in its own way; the callback port is Claude's.
		g := maps.Clone(claude[m.Name])
		delete(g, "oauth")
		entry, _ := json.Marshal(g)
		name, _ := json.Marshal(m.Name)
		gemini.WriteString("," + string(name) + ":" + string(entry))
	}
	return []corev1.EnvVar{
		{Name: "TINY_MCP_CONFIG", Value: string(cfg)},
		{Name: "TINY_CODEX_MCP_ARGS", Value: strings.Join(codex, " ")},
		{Name: "TINY_GEMINI_MCP", Value: gemini.String()},
	}
}
