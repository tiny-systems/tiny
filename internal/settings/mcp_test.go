package settings

import "testing"

// A bad entry in the stored list is left out, never handed to a session
// create the API server would then refuse.
func TestParseMCPServersKeepsOnlyValid(t *testing.T) {
	got := ParseMCPServers(`[{"name":"linear","url":"https://mcp.linear.app/mcp"},
		{"name":"tiny","url":"https://x.example.com"},
		{"name":"sp ace","url":"https://x.example.com"},
		{"name":"linear","url":"https://other.example.com"},
		{"name":"local","command":"npx","args":["-y","pkg"]}]`)
	if len(got) != 2 || got[0].Name != "linear" || got[1].Name != "local" {
		t.Fatalf("got %+v", got)
	}
	if ParseMCPServers("not json") != nil || ParseMCPServers("") != nil {
		t.Fatal("garbage parsed into servers")
	}
}
