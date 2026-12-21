package v1alpha1

import (
	"errors"
	"fmt"
	"regexp"
)

// The patterns MCPServer's validation markers hold, for lists kept outside
// a Session (the greenhouse's, in its settings) that the API server never
// checks: one that slipped in would make every new session's create fail.
var (
	mcpNamePattern  = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	mcpURLPattern   = regexp.MustCompile(`^https?://[^\s"'\\]+$`)
	mcpPlainPattern = regexp.MustCompile(`^[^\s"'\\]+$`)
)

// BuiltinMCPName is the name of tiny's own server in every session.
const BuiltinMCPName = "tiny"

// Check reports what the API server would refuse in m.
func (m MCPServer) Check() error {
	switch {
	case !mcpNamePattern.MatchString(m.Name):
		return fmt.Errorf("MCP server name %q: use lowercase letters, digits and dashes, starting with a letter (up to 32)", m.Name)
	case m.Name == BuiltinMCPName:
		return errors.New("the MCP server name tiny is reserved for the built-in server")
	case (m.URL == "") == (m.Command == ""):
		return fmt.Errorf("MCP server %s: set exactly one of url or command", m.Name)
	case m.URL != "" && !mcpURLPattern.MatchString(m.URL):
		return fmt.Errorf("MCP server %s: the address must start with http:// or https:// and have no spaces or quotes", m.Name)
	case m.Command != "" && !mcpPlainPattern.MatchString(m.Command):
		return fmt.Errorf("MCP server %s: the command has spaces or quotes in it", m.Name)
	case len(m.Args) > 0 && m.Command == "":
		return fmt.Errorf("MCP server %s: args need a command", m.Name)
	}
	for _, a := range m.Args {
		if !mcpPlainPattern.MatchString(a) {
			return fmt.Errorf("MCP server %s: argument %q has spaces or quotes in it", m.Name, a)
		}
	}
	return nil
}

// CheckMCPList reports what is wrong with a list of servers meant for
// every helper: a bad server, a name used twice, or more than max.
func CheckMCPList(servers []MCPServer, max int) error {
	if len(servers) > max {
		return fmt.Errorf("up to %d MCP servers here; this list has %d", max, len(servers))
	}
	seen := map[string]bool{}
	for _, m := range servers {
		if err := m.Check(); err != nil {
			return err
		}
		if seen[m.Name] {
			return fmt.Errorf("two MCP servers are called %s", m.Name)
		}
		seen[m.Name] = true
	}
	return nil
}
