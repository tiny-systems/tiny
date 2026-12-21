package transcript

import (
	"encoding/json"
	"strings"
	"testing"
)

func feed(lines ...string) *Log {
	var l Log
	for _, s := range lines {
		l.Feed([]byte(s))
	}
	return &l
}

func TestClaude(t *testing.T) {
	l := feed(
		`{"type":"user","uuid":"u1","timestamp":"2026-11-28T10:00:00Z","message":{"content":"Fix the flaky test"}}`,
		`{"type":"user","uuid":"u0","isMeta":true,"message":{"content":"<command-name>/model</command-name>"}}`,
		`{"type":"assistant","uuid":"a1","timestamp":"2026-11-28T10:00:01Z","message":{"content":[{"type":"thinking","thinking":"secret"},{"type":"text","text":"Looking at it."},{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"go test ./...","description":"Run tests"}}]}}`,
		`{"type":"assistant","uuid":"a2","message":{"content":[{"type":"tool_use","id":"t2","name":"Edit","input":{"file_path":"/workspace/repo/app.go","old_string":"a\nb","new_string":"c"}}]}}`,
		`{"type":"assistant","uuid":"a3","message":{"content":[{"type":"tool_use","id":"t3","name":"mcp__tiny__ask_human","input":{}},{"type":"tool_use","id":"t4","name":"ToolSearch","input":{}},{"type":"tool_use","id":"t6","name":"mcp__tiny__set_title","input":{}}]}}`,
		`{"type":"assistant","uuid":"a4","isSidechain":true,"message":{"content":[{"type":"text","text":"sub-agent chatter"}]}}`,
		`{"type":"assistant","uuid":"a5","message":{"content":[{"type":"tool_use","id":"t5","name":"TodoWrite","input":{"todos":[{"content":"Fix it","status":"in_progress"}]}}]}}`,
		`{"type":"user","uuid":"r1","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"FAIL x","is_error":true}]}}`,
		`{"type":"user","uuid":"s1","message":{"content":[{"type":"text","text":"[Request interrupted by user]"}]}}`,
	)
	kinds := make([]string, 0, len(l.Entries))
	for _, e := range l.Entries {
		kinds = append(kinds, e.Kind)
	}
	if got := strings.Join(kinds, ","); got != "you,text,tool,tool,todo,note" {
		t.Fatalf("kinds %s", got)
	}
	run := l.Entries[2].Tool
	if run.Verb != "Ran" || run.Target != "go test ./..." || !run.Done || !run.Error || run.Output != "FAIL x" {
		t.Errorf("bash step: %+v", run)
	}
	ed := l.Entries[3].Tool
	if ed.Target != "app.go" || ed.Added != 1 || ed.Removed != 2 || ed.Done {
		t.Errorf("edit step: %+v", ed)
	}
	if len(l.Entries[4].Todos) != 1 || l.Entries[4].Todos[0].Status != "in_progress" {
		t.Errorf("todo: %+v", l.Entries[4])
	}
	for _, e := range l.Entries {
		if strings.Contains(e.Text, "secret") || strings.Contains(e.Text, "sub-agent") {
			t.Errorf("hidden text leaked: %q", e.Text)
		}
	}
}

func TestCodex(t *testing.T) {
	l := feed(
		`{"timestamp":"2026-11-28T10:00:00Z","type":"event_msg","payload":{"type":"user_message","message":"Add a README"}}`,
		`{"timestamp":"2026-11-28T10:00:00Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>"}]}}`,
		`{"timestamp":"2026-11-28T10:00:01Z","type":"response_item","payload":{"type":"reasoning","summary":[]}}`,
		`{"timestamp":"2026-11-28T10:00:02Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"On it."}]}}`,
		`{"timestamp":"2026-11-28T10:00:03Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","arguments":"{\"cmd\":\"ls\"}","call_id":"c1"}}`,
		`{"timestamp":"2026-11-28T10:00:04Z","type":"response_item","payload":{"type":"function_call_output","call_id":"c1","output":"Command: /bin/bash -lc ls\nChunk ID: 1\nProcess exited with code 2\nOutput:\nnope\n"}}`,
		`{"timestamp":"2026-11-28T10:00:05Z","type":"response_item","payload":{"type":"custom_tool_call","name":"apply_patch","call_id":"c2","input":"*** Begin Patch\n*** Add File: /workspace/repo/README.md\n+# Hi\n+there\n*** End Patch"}}`,
		`{"timestamp":"2026-11-28T10:00:06Z","type":"response_item","payload":{"type":"function_call","name":"update_plan","arguments":"{\"plan\":[{\"step\":\"Write it\",\"status\":\"completed\"}]}","call_id":"c3"}}`,
		`{"timestamp":"2026-11-28T10:00:07Z","type":"event_msg","payload":{"type":"turn_aborted","reason":"interrupted"}}`,
	)
	kinds := make([]string, 0, len(l.Entries))
	for _, e := range l.Entries {
		kinds = append(kinds, e.Kind)
	}
	if got := strings.Join(kinds, ","); got != "you,text,tool,tool,todo,note" {
		t.Fatalf("kinds %s", got)
	}
	if r := l.Entries[2].Tool; r.Target != "ls" || r.Output != "nope\n" || !r.Error {
		t.Errorf("exec step: %+v", r)
	}
	if p := l.Entries[3].Tool; p.Verb != "Wrote" || p.Target != "README.md" || p.Added != 2 {
		t.Errorf("patch step: %+v", p)
	}
}

func TestCaps(t *testing.T) {
	big := strings.Repeat("é", 10000)
	if got := capText(big, 4096); len(got) > 4100 || !strings.HasSuffix(got, "…") {
		t.Errorf("cap: %d bytes", len(got))
	}
}

func TestUsage(t *testing.T) {
	l := feed(
		`{"type":"assistant","uuid":"a1","message":{"id":"m1","model":"claude-opus-5-5","usage":{"input_tokens":3,"cache_creation_input_tokens":1000,"cache_read_input_tokens":40000,"output_tokens":120},"content":[{"type":"text","text":"Hi"}]}}`,
		`{"type":"assistant","uuid":"a2","effort":"xhigh","message":{"id":"m1","model":"claude-opus-5-5","usage":{"input_tokens":3,"cache_creation_input_tokens":1000,"cache_read_input_tokens":40000,"output_tokens":120},"content":[{"type":"tool_use","id":"t","name":"Read","input":{}}]}}`,
		`{"type":"assistant","uuid":"a3","message":{"id":"m2","model":"<synthetic>","usage":{"input_tokens":5,"cache_creation_input_tokens":200,"cache_read_input_tokens":41000,"output_tokens":30},"content":[{"type":"text","text":"Done"}]}}`,
	)
	if u := l.Usage; u.Model != "claude-opus-5-5" || u.Context != 41205 || u.Output != 150 || u.Window != 0 || u.Effort != "xhigh" {
		t.Errorf("claude usage: %+v", u)
	}
	c := feed(
		`{"timestamp":"2026-11-28T10:00:00Z","type":"turn_context","payload":{"model":"gpt-5.4"}}`,
		`{"timestamp":"2026-11-28T10:00:01Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"output_tokens":900},"last_token_usage":{"total_tokens":52000},"model_context_window":258400}}}`,
		`{"timestamp":"2026-11-28T10:00:02Z","type":"event_msg","payload":{"type":"token_count","info":null}}`,
	)
	if u := c.Usage; u.Model != "gpt-5.4" || u.Context != 52000 || u.Window != 258400 || u.Output != 900 {
		t.Errorf("codex usage: %+v", u)
	}
}

// What tiny tells an agent started without a task is not the person's
// message: the chat showed it as theirs.
func TestBlankTaskPromptIsNotShown(t *testing.T) {
	var l Log
	l.add(Entry{Kind: KindYou, Text: "No task was given. Call set_title with 'waiting for instructions' now, then wait for the human here."})
	l.add(Entry{Kind: KindYou, Text: "Fix the login page"})
	if len(l.Entries) != 1 || l.Entries[0].Text != "Fix the login page" {
		t.Fatalf("entries %+v", l.Entries)
	}
}

func TestPeerStepsReadAsWords(t *testing.T) {
	send := claudeTool("mcp__tiny__session_send", json.RawMessage(`{"to":"codex-reviewer","text":"Review fix-login."}`))
	if send.Verb != "Messaged" || send.Target != "codex-reviewer" || send.Detail != "Review fix-login." {
		t.Fatalf("send: %+v", send)
	}
	wait := claudeTool("mcp__tiny__await_reply", json.RawMessage(`{"from":"codex-reviewer","id":"m-1"}`))
	if wait.Verb != "Waited for a reply from" || wait.Target != "codex-reviewer" {
		t.Fatalf("wait: %+v", wait)
	}
	if other := claudeTool("mcp__github__create_issue", json.RawMessage(`{}`)); other.Verb != verbUsed {
		t.Fatalf("other MCP tools keep the generic words: %+v", other)
	}
}

// Content a reader can't show is named, never dropped; thinking stays private.
func TestClaudeOther(t *testing.T) {
	l := feed(
		`{"type":"user","uuid":"u1","message":{"content":[{"type":"text","text":"Look at this"},{"type":"image","source":{}}]}}`,
		`{"type":"assistant","uuid":"a1","message":{"content":[{"type":"thinking","thinking":"secret"},{"type":"redacted_thinking"},{"type":"hologram"}]}}`,
		`{"type":"user","uuid":"m1","isMeta":true,"message":{"content":[{"type":"image","source":{}}]}}`,
	)
	got := make([]string, 0, len(l.Entries))
	for _, e := range l.Entries {
		got = append(got, e.Kind+":"+e.Text)
	}
	want := "you:Look at this|other:You shared an image|other:The helper sent something this app can't show yet (hologram)"
	if strings.Join(got, "|") != want {
		t.Fatalf("got %q", strings.Join(got, "|"))
	}
}
