package transcript

import (
	"strings"
	"testing"
)

func TestGeminiChat(t *testing.T) {
	lines := []string{
		`{"sessionId":"s1","projectHash":"h","startTime":"2026-11-30T01:00:00Z","kind":"main"}`,
		`{"id":"u1","timestamp":"2026-11-30T01:00:01Z","type":"user","content":[{"text":"Fix the flaky test"}]}`,
		// The reply first arrives with its call pending, then again whole.
		`{"id":"g1","timestamp":"2026-11-30T01:00:02Z","type":"gemini","content":"Looking.","model":"gemini-3-pro",` +
			`"toolCalls":[{"id":"c1","name":"run_shell_command","args":{"command":"go test ./..."},"status":"executing"}]}`,
		`{"id":"g1","timestamp":"2026-11-30T01:00:02Z","type":"gemini","content":"Looking.","model":"gemini-3-pro",` +
			`"tokens":{"input":5200,"output":40},` +
			`"toolCalls":[{"id":"c1","name":"run_shell_command","args":{"command":"go test ./..."},"status":"error",` +
			`"result":[{"functionResponse":{"response":{"output":"FAIL x_test.go"}}}]},` +
			`{"id":"c2","name":"replace","args":{"file_path":"/workspace/repo/x.go","old_string":"a","new_string":"b"},` +
			`"status":"success","resultDisplay":{"fileDiff":"..."}},` +
			`{"id":"c3","name":"mcp_tiny_set_title","args":{"title":"fixing"},"status":"success"},` +
			`{"id":"c4","name":"write_todos","args":{"todos":[{"description":"rerun","status":"pending"}]},"status":"success"}]}`,
		`{"$set":{"lastUpdated":"2026-11-30T01:00:03Z"}}`,
	}
	var l Log
	for _, ln := range lines {
		l.Feed([]byte(ln))
	}
	var kinds strings.Builder
	for _, e := range l.Entries {
		kinds.WriteString(e.Kind + " ")
	}
	if kinds.String() != "you text tool tool todo " {
		t.Fatalf("entries: %s", kinds.String())
	}
	run := l.Entries[2].Tool
	if run.Verb != verbRan || run.Target != "go test ./..." || !run.Error || run.Output != "FAIL x_test.go" {
		t.Errorf("run: %+v", run)
	}
	edit := l.Entries[3].Tool
	if edit.Verb != verbEdited || edit.Target != "x.go" || edit.Added != 1 || edit.Removed != 1 || !edit.Done {
		t.Errorf("edit: %+v", edit)
	}
	if l.Usage.Model != "gemini-3-pro" || l.Usage.Context != 5200 || l.Usage.Output != 40 {
		t.Errorf("usage: %+v", l.Usage)
	}
}
