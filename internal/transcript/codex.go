package transcript

import (
	"encoding/json"
	"strings"
)

// Codex's rollout: {"timestamp", "type", "payload"} per line. The
// conversation is the user_message events, the assistant's messages, and
// its function and custom tool calls with their outputs; exec_command_end
// events carry exit codes.
type codexLine struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

type codexPayload struct {
	Type      string          `json:"type"`
	Role      string          `json:"role"`
	Message   string          `json:"message"`
	Content   json.RawMessage `json:"content"`
	Name      string          `json:"name"`
	Arguments string          `json:"arguments"`
	Input     string          `json:"input"`
	CallID    string          `json:"call_id"`
	Output    json.RawMessage `json:"output"`
	ExitCode  *int            `json:"exit_code"`
	Reason    string          `json:"reason"`
	Model     string          `json:"model"`
	Info      *struct {
		Total struct {
			Output int `json:"output_tokens"`
		} `json:"total_token_usage"`
		Last struct {
			Total int `json:"total_tokens"`
		} `json:"last_token_usage"`
		Window int `json:"model_context_window"`
	} `json:"info"`
}

func (l *Log) feedCodex(line []byte) {
	var c codexLine
	var p codexPayload
	if json.Unmarshal(line, &c) != nil || json.Unmarshal(c.Payload, &p) != nil {
		return
	}
	at := parseTime(c.Timestamp)
	if c.Type == "turn_context" && p.Model != "" {
		l.Usage.Model = p.Model
		l.Version++
		return
	}
	switch c.Type + ":" + p.Type {
	case "event_msg:token_count":
		if p.Info != nil {
			l.Usage.Context, l.Usage.Output = p.Info.Last.Total, p.Info.Total.Output
			if p.Info.Window > 0 {
				l.Usage.Window = p.Info.Window
			}
			l.Version++
		}
	case "event_msg:user_message":
		if t := strings.TrimSpace(p.Message); people(t) {
			l.add(Entry{Kind: KindYou, At: at, Text: t})
		}
	case "response_item:message":
		if p.Role != assistant {
			return // user and developer items are the environment, not you
		}
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		_ = json.Unmarshal(p.Content, &parts)
		var b strings.Builder
		for _, part := range parts {
			if part.Type == "output_text" {
				b.WriteString(part.Text)
			}
		}
		if t := strings.TrimSpace(b.String()); t != "" {
			l.add(Entry{Kind: KindText, At: at, Text: t})
		}
	case "response_item:function_call":
		if hidden(p.Name) {
			return
		}
		if p.Name == "update_plan" {
			l.add(Entry{ID: p.CallID, Kind: KindTodo, At: at, Todos: codexPlan(p.Arguments)})
			return
		}
		l.add(Entry{ID: p.CallID, Kind: KindTool, At: at, Tool: codexTool(p.Name, p.Arguments)})
	case "response_item:custom_tool_call":
		if p.Name == "apply_patch" {
			l.add(Entry{ID: p.CallID, Kind: KindTool, At: at, Tool: codexPatch(p.Input)})
			return
		}
		t := &Tool{Name: p.Name, Verb: verbUsed, Target: friendlyTool(p.Name), Detail: capText(p.Input, maxDetail)}
		peerStep(t, p.Name, json.RawMessage(p.Input))
		l.add(Entry{ID: p.CallID, Kind: KindTool, At: at, Tool: t})
	case "response_item:function_call_output", "response_item:custom_tool_call_output":
		out, failed := codexOutput(p.Output)
		l.result(p.CallID, out, failed)
	case "event_msg:exec_command_end":
		if p.ExitCode != nil && *p.ExitCode != 0 {
			if i, ok := l.byID[p.CallID]; ok && l.Entries[i].Tool != nil {
				t := *l.Entries[i].Tool
				t.Error = true
				l.Entries[i].Tool = &t
				l.Version++
			}
		}
	case "event_msg:context_compacted":
		l.add(Entry{Kind: KindNote, At: at, Text: "Conversation compacted"})
	case "event_msg:turn_aborted":
		l.add(Entry{Kind: KindNote, At: at, Text: noteStopped})
	}
}

// codexOutput reads a call's output: plain text, or {"output", "metadata":
// {"exit_code"}}, or text parts.
func codexOutput(raw json.RawMessage) (string, bool) {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		s = string(raw)
	}
	var wrapped struct {
		Output   string `json:"output"`
		Metadata struct {
			ExitCode *int `json:"exit_code"`
		} `json:"metadata"`
	}
	if json.Unmarshal([]byte(s), &wrapped) == nil && wrapped.Output != "" {
		return wrapped.Output, wrapped.Metadata.ExitCode != nil && *wrapped.Metadata.ExitCode != 0
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal([]byte(s), &parts) == nil && len(parts) > 0 {
		var b strings.Builder
		for _, p := range parts {
			b.WriteString(p.Text)
		}
		return b.String(), false
	}
	return execOutput(s)
}

// execOutput drops the header exec_command puts before a command's
// output ("Command: …", "Process exited with code N", "Output:") and
// reads the exit code from it.
func execOutput(s string) (string, bool) {
	if !strings.HasPrefix(s, "Command: ") && !strings.HasPrefix(s, "Chunk ID: ") {
		return s, false
	}
	failed := false
	if _, after, ok := strings.Cut(s, "Process exited with code "); ok {
		code, _, _ := strings.Cut(after, "\n")
		failed = strings.TrimSpace(code) != "0"
	}
	if _, out, ok := strings.Cut(s, "\nOutput:\n"); ok {
		return out, failed
	}
	return s, failed
}

func codexTool(name, args string) *Tool {
	var in map[string]any
	_ = json.Unmarshal([]byte(args), &in)
	t := &Tool{Name: name}
	switch name {
	case "exec_command", "shell", "local_shell", "container.exec":
		cmd, _ := in["cmd"].(string)
		if parts, ok := in["command"].([]any); ok && cmd == "" {
			words := make([]string, 0, len(parts))
			for _, w := range parts {
				s, _ := w.(string)
				words = append(words, s)
			}
			// ["bash", "-lc", "real command"] reads as the real command.
			if len(words) == 3 && (words[1] == "-lc" || words[1] == "-c") {
				cmd = words[2]
			} else {
				cmd = strings.Join(words, " ")
			}
		}
		t.Verb, t.Target = verbRan, short(cmd, 160)
	case "write_stdin":
		t.Verb, t.Target = "Typed into", "a running command"
	case "view_image":
		p, _ := in["path"].(string)
		t.Verb, t.Target = "Looked at", rel(p)
	default:
		if peerStep(t, name, json.RawMessage(args)) {
			break
		}
		t.Verb, t.Target = verbUsed, friendlyTool(name)
		if len(args) > 2 {
			t.Detail = capText(args, maxDetail)
		}
	}
	return t
}

// codexPatch describes an apply_patch call: which files, and the change.
func codexPatch(patch string) *Tool {
	t := &Tool{Name: "apply_patch", Verb: verbEdited, Detail: capText(capLines(patch, maxLines), maxDetail)}
	var files []string
	for ln := range strings.SplitSeq(patch, "\n") {
		switch {
		case strings.HasPrefix(ln, "*** Add File: "):
			files = append(files, rel(strings.TrimPrefix(ln, "*** Add File: ")))
		case strings.HasPrefix(ln, "*** Update File: "):
			files = append(files, rel(strings.TrimPrefix(ln, "*** Update File: ")))
		case strings.HasPrefix(ln, "*** Delete File: "):
			files = append(files, rel(strings.TrimPrefix(ln, "*** Delete File: ")))
		case strings.HasPrefix(ln, "+") && !strings.HasPrefix(ln, "+++"):
			t.Added++
		case strings.HasPrefix(ln, "-") && !strings.HasPrefix(ln, "---"):
			t.Removed++
		}
	}
	if len(files) == 1 && strings.Contains(patch, "*** Add File: ") {
		t.Verb = verbWrote
	}
	t.Target = strings.Join(files, ", ")
	if len(files) > 3 {
		t.Target = strings.Join(files[:3], ", ") + " and " + itoa(len(files)-3) + " more"
	}
	return t
}

func codexPlan(args string) []Todo {
	var in struct {
		Plan []struct {
			Step   string `json:"step"`
			Status string `json:"status"`
		} `json:"plan"`
	}
	_ = json.Unmarshal([]byte(args), &in)
	out := make([]Todo, 0, len(in.Plan))
	for _, s := range in.Plan {
		out = append(out, Todo{Text: s.Step, Status: s.Status})
	}
	return out
}
