package transcript

import (
	"encoding/json"
	"strings"
)

// Gemini CLI's chat log ($HOME/.gemini/tmp/<project>/chats/session-*.jsonl):
// a metadata line, then one line per message. A message is written again,
// whole, each time it changes (its tool calls finish, its token count
// arrives), so entries are keyed by the message's and each call's id and
// the newest copy wins. {"$set": …} lines update metadata and are skipped.
type geminiMessage struct {
	ID        string          `json:"id"`
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Content   json.RawMessage `json:"content"`
	Model     string          `json:"model"`
	Tokens    *struct {
		Input  int `json:"input"`
		Output int `json:"output"`
	} `json:"tokens"`
	ToolCalls []geminiCall `json:"toolCalls"`
}

type geminiCall struct {
	ID            string          `json:"id"`
	Name          string          `json:"name"`
	Args          json.RawMessage `json:"args"`
	Result        json.RawMessage `json:"result"`
	ResultDisplay json.RawMessage `json:"resultDisplay"`
	Status        string          `json:"status"`
	Timestamp     string          `json:"timestamp"`
}

// Gemini message types.
const (
	geminiUser  = "user"
	geminiReply = "gemini"
)

// isGemini tells a gemini chat line from Claude's (which wraps everything
// in "message") and Codex's (which wraps it in "payload").
func isGemini(typ string, content, message json.RawMessage) bool {
	return len(message) == 0 && len(content) > 0 && (typ == geminiUser || typ == geminiReply)
}

func (l *Log) feedGemini(line []byte) {
	var m geminiMessage
	if json.Unmarshal(line, &m) != nil || m.ID == "" {
		return
	}
	at := parseTime(m.Timestamp)
	switch m.Type {
	case geminiUser:
		if t := strings.TrimSpace(geminiText(m.Content)); people(t) {
			l.add(Entry{ID: m.ID, Kind: KindYou, At: at, Text: t})
		}
	case geminiReply:
		if m.Tokens != nil {
			l.claudeUsage(m.ID, m.Model, m.Tokens.Input, 0, 0, m.Tokens.Output)
		} else if m.Model != "" {
			l.Usage.Model = m.Model
		}
		if t := strings.TrimSpace(geminiText(m.Content)); t != "" {
			l.add(Entry{ID: m.ID, Kind: KindText, At: at, Text: t})
		}
		for _, c := range m.ToolCalls {
			l.geminiCall(c)
		}
	}
}

func (l *Log) geminiCall(c geminiCall) {
	if c.ID == "" || hidden(c.Name) {
		return
	}
	at := parseTime(c.Timestamp)
	if c.Name == "write_todos" {
		l.add(Entry{ID: c.ID, Kind: KindTodo, At: at, Todos: geminiTodos(c.Args)})
		return
	}
	l.add(Entry{ID: c.ID, Kind: KindTool, At: at, Tool: geminiTool(c.Name, c.Args)})
	switch c.Status {
	case "success", "error":
		l.result(c.ID, geminiOutput(c), c.Status == "error")
	case "cancelled":
		l.result(c.ID, noteStopped, false)
	}
}

// geminiText reads content: a string, or parts with text.
func geminiText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(raw, &parts)
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

// geminiOutput is what a call returned: the text it showed, else the
// output or error the model was given.
func geminiOutput(c geminiCall) string {
	var shown string
	if json.Unmarshal(c.ResultDisplay, &shown) == nil && strings.TrimSpace(shown) != "" {
		return shown
	}
	var parts []struct {
		FunctionResponse struct {
			Response struct {
				Output string `json:"output"`
				Error  string `json:"error"`
			} `json:"response"`
		} `json:"functionResponse"`
	}
	_ = json.Unmarshal(c.Result, &parts)
	var b strings.Builder
	for _, p := range parts {
		r := p.FunctionResponse.Response
		b.WriteString(r.Output)
		b.WriteString(r.Error)
	}
	return b.String()
}

func geminiTool(name string, raw json.RawMessage) *Tool {
	var in map[string]any
	_ = json.Unmarshal(raw, &in)
	str := func(k string) string { v, _ := in[k].(string); return v }
	path := func() string {
		for _, k := range []string{"file_path", "absolute_path", "path", "dir_path"} {
			if v := str(k); v != "" {
				return rel(v)
			}
		}
		return ""
	}
	t := &Tool{Name: name}
	switch name {
	case "run_shell_command":
		t.Verb, t.Target = verbRan, short(str("command"), 160)
		t.Detail = str("description")
	case "replace":
		t.Verb, t.Target = verbEdited, path()
		t.Detail, t.Added, t.Removed = diff(str("old_string"), str("new_string"))
	case "write_file":
		t.Verb, t.Target = verbWrote, path()
		t.Detail, t.Added, _ = diff("", str("content"))
	case "read_file":
		t.Verb, t.Target = verbRead, path()
	case "read_many_files":
		t.Verb, t.Target = verbRead, "several files"
	case "list_directory":
		t.Verb, t.Target = verbRead, path()
	case "grep_search":
		t.Verb, t.Target = "Searched for", short(str("pattern"), 80)
	case "glob":
		t.Verb, t.Target = "Looked for files", short(str("pattern"), 80)
	case "web_fetch":
		t.Verb, t.Target = "Opened", short(str("prompt"), 120)
	case "google_web_search":
		t.Verb, t.Target = "Searched the web for", short(str("query"), 120)
	case "invoke_agent":
		t.Verb, t.Target = "Started a sub-agent", short(str("name"), 80)
	default:
		if peerStep(t, name, raw) {
			break
		}
		t.Verb, t.Target = verbUsed, friendlyTool(strings.TrimPrefix(name, "mcp_"))
		if len(raw) > 2 {
			t.Detail = capText(string(raw), maxDetail)
		}
	}
	return t
}

func geminiTodos(raw json.RawMessage) []Todo {
	var in struct {
		Todos []struct {
			Description string `json:"description"`
			Status      string `json:"status"`
		} `json:"todos"`
	}
	_ = json.Unmarshal(raw, &in)
	out := make([]Todo, 0, len(in.Todos))
	for _, t := range in.Todos {
		out = append(out, Todo{Text: t.Description, Status: t.Status})
	}
	return out
}
