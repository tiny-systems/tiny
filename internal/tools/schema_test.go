package tools

import (
	"testing"
)

// TestToolSchemasInfer builds the sidecar's tool server: every tool's input
// and output schema is inferred there, and a type the inference refuses
// panics on the first tool call of every helper.
func TestToolSchemasInfer(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("building the tool server panicked: %v", r)
		}
	}()
	(&Server{}).MCP()
}
