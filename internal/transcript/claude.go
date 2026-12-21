package transcript

import (
	"encoding/json"
	"path"
	"strconv"
	"strings"
	"time"
)

// Claude Code's log: one JSON object per line. Only "user" and
// assistant lines on the main thread make the conversation; the rest
// (hooks, titles, snapshots, side chains of sub-agents) are bookkeeping.
type claudeLine struct {
	Type        string `json:"type"`
	Subtype     string `json:"subtype"`
	UUID        string `json:"uuid"`
	Timestamp   string `json:"timestamp"`
	IsSidechain bool   `json:"isSidechain"`
	IsMeta      bool   `json:"isMeta"`
	// Effort is the effort level the turn ran at (low … max), on each
	// assistant line of newer Claude Code versions.
	Effort  string `json:"effort"`
	Message struct {
		ID      string          `json:"id"`
		Model   string          `json:"model"`
		Content json.RawMessage `json:"content"`
		Usage   *struct {
			Input     int `json:"input_tokens"`
			CacheNew  int `json:"cache_creation_input_tokens"`
			CacheRead int `json:"cache_read_input_tokens"`
			Output    int `json:"output_tokens"`
		} `json:"usage"`
	} `json:"message"`
}

type claudeBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

func (l *Log) feedClaude(line []byte) {
	var c claudeLine
	if json.Unmarshal(line, &c) != nil || c.IsSidechain {
		return
	}
	at := parseTime(c.Timestamp)
	switch c.Type {
	case "system":
		if c.Subtype == "compact_boundary" {
			l.add(Entry{ID: c.UUID, Kind: KindNote, At: at, Text: "Conversation compacted"})
		}
		return
	case userRole, assistant:
	default:
		return
	}
	if u := c.Message.Usage; c.Type == assistant && u != nil {
		id := c.Message.ID
		if id == "" {
			id = c.UUID
		}
		l.claudeUsage(id, c.Message.Model, u.Input, u.CacheNew, u.CacheRead, u.Output)
	}
	if c.Type == assistant && c.Effort != "" {
		l.Usage.Effort = c.Effort
	}
	// A user message is a plain string or a list of blocks.
	var s string
	if json.Unmarshal(c.Message.Content, &s) == nil {
		if c.Type == userRole && interrupted(s) {
			l.add(Entry{ID: c.UUID, Kind: KindNote, At: at, Text: noteStopped})
			return
		}
		if c.Type == userRole && !c.IsMeta && people(s) {
			l.add(Entry{ID: c.UUID, Kind: KindYou, At: at, Text: strings.TrimSpace(s)})
		}
		return
	}
	var blocks []claudeBlock
	if json.Unmarshal(c.Message.Content, &blocks) != nil {
		return
	}
	l.claudeBlocks(c, at, blocks)
}

// claudeBlocks reads a message's content blocks: text, tool calls and
// tool results.
func (l *Log) claudeBlocks(c claudeLine, at time.Time, blocks []claudeBlock) {
	for i, b := range blocks {
		id := c.UUID
		if i > 0 {
			id = c.UUID + "#" + itoa(i)
		}
		switch {
		case c.Type == userRole && b.Type == textBlock && interrupted(b.Text):
			l.add(Entry{ID: id, Kind: KindNote, At: at, Text: noteStopped})
		case c.Type == userRole && b.Type == textBlock:
			if !c.IsMeta && people(b.Text) {
				l.add(Entry{ID: id, Kind: KindYou, At: at, Text: strings.TrimSpace(b.Text)})
			}
		case c.Type == userRole && b.Type == "tool_result":
			l.result(b.ToolUseID, blockText(b.Content), b.IsError)
		case c.Type == assistant && b.Type == textBlock:
			if t := strings.TrimSpace(b.Text); t != "" {
				l.add(Entry{ID: id, Kind: KindText, At: at, Text: t})
			}
		case c.Type == assistant && b.Type == "tool_use":
			if hidden(b.Name) {
				continue
			}
			if b.Name == "TodoWrite" {
				l.add(Entry{ID: b.ID, Kind: KindTodo, At: at, Todos: claudeTodos(b.Input)})
				continue
			}
			l.add(Entry{ID: b.ID, Kind: KindTool, At: at, Tool: claudeTool(b.Name, b.Input)})
		case (c.Type == assistant || !c.IsMeta) && b.Type != textBlock && b.Type != "tool_use" && b.Type != "tool_result" && !privateBlock(b.Type):
			who := "The helper"
			if c.Type == userRole {
				who = "You"
			}
			l.add(Entry{ID: id, Kind: KindOther, At: at, Text: who + " " + blockWords(b.Type)})
		}
	}
}

// privateBlock is a block that is never shown: the model's own thinking.
func privateBlock(t string) bool {
	return t == "thinking" || t == "redacted_thinking"
}

// blockWords says what a block the app can't show is.
func blockWords(t string) string {
	switch t {
	case "image":
		return "shared an image"
	case "document":
		return "shared a document"
	case "server_tool_use", "web_search_tool_result", "web_fetch_tool_result":
		return "used a built-in tool"
	}
	return "sent something this app can't show yet (" + t + ")"
}

// interrupted is the marker Claude Code writes when Esc stops a step.
func interrupted(s string) bool {
	return strings.HasPrefix(strings.TrimSpace(s), "[Request interrupted")
}

// people is text a person wrote, not something the CLI injected (command
// echoes, reminders, interruption markers all start with a tag).
func people(s string) bool {
	t := strings.TrimSpace(s)
	return t != "" && !strings.HasPrefix(t, "<") && !strings.HasPrefix(t, "Caveat:") && !strings.HasPrefix(t, "[Request interrupted")
}

// blockText reads a tool result: a string, or text blocks.
func blockText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	var b strings.Builder
	for _, p := range parts {
		switch p.Type {
		case textBlock:
			b.WriteString(p.Text)
		case "image":
			b.WriteString("[image]")
		}
	}
	return b.String()
}

func claudeTodos(raw json.RawMessage) []Todo {
	var in struct {
		Todos []struct {
			Content string `json:"content"`
			Status  string `json:"status"`
		} `json:"todos"`
	}
	_ = json.Unmarshal(raw, &in)
	out := make([]Todo, 0, len(in.Todos))
	for _, t := range in.Todos {
		out = append(out, Todo{Text: t.Content, Status: t.Status})
	}
	return out
}

// claudeTool describes a Claude Code tool call in words.
func claudeTool(name string, raw json.RawMessage) *Tool {
	var in map[string]any
	_ = json.Unmarshal(raw, &in)
	str := func(k string) string { v, _ := in[k].(string); return v }
	t := &Tool{Name: name}
	switch name {
	case "Bash":
		t.Verb, t.Target = verbRan, short(str("command"), 160)
		if d := str("description"); d != "" {
			t.Detail = d
		}
	case "Edit":
		t.Verb, t.Target = verbEdited, rel(str("file_path"))
		t.Detail, t.Added, t.Removed = diff(str("old_string"), str("new_string"))
	case "MultiEdit":
		t.Verb, t.Target = verbEdited, rel(str("file_path"))
		edits, _ := in["edits"].([]any)
		var b strings.Builder
		for _, e := range edits {
			m, _ := e.(map[string]any)
			o, _ := m["old_string"].(string)
			n, _ := m["new_string"].(string)
			d, a, r := diff(o, n)
			b.WriteString(d)
			t.Added += a
			t.Removed += r
		}
		t.Detail = capText(capLines(b.String(), maxLines), maxDetail)
	case "Write":
		t.Verb, t.Target = verbWrote, rel(str("file_path"))
		t.Detail, t.Added, _ = diff("", str("content"))
	case "NotebookEdit":
		t.Verb, t.Target = verbEdited, rel(str("notebook_path"))
	case "Read":
		t.Verb, t.Target = verbRead, rel(str("file_path"))
	case "Grep":
		t.Verb, t.Target = "Searched for", short(str("pattern"), 80)
	case "Glob":
		t.Verb, t.Target = "Looked for files", short(str("pattern"), 80)
	case "WebFetch":
		t.Verb, t.Target = "Opened", short(str("url"), 120)
	case "WebSearch":
		t.Verb, t.Target = "Searched the web for", short(str("query"), 100)
	case "Task", "Agent":
		t.Verb, t.Target = "Asked a sub-agent to", short(str("description"), 100)
		t.Detail = capText(str("prompt"), maxDetail)
	default:
		if peerStep(t, name, raw) {
			break
		}
		t.Verb, t.Target = verbUsed, friendlyTool(name)
		if len(raw) > 2 {
			t.Detail = capText(string(raw), maxDetail)
		}
	}
	return t
}

// friendlyTool names an MCP tool by its own name, not its plumbing.
func friendlyTool(name string) string {
	if rest, ok := strings.CutPrefix(name, "mcp__"); ok {
		parts := strings.SplitN(rest, "__", 2)
		if len(parts) == 2 {
			return strings.ReplaceAll(parts[1], "_", " ") + " (" + parts[0] + ")"
		}
	}
	return name
}

// rel shortens a workspace path to the part a person recognises.
func rel(p string) string {
	for _, pre := range []string{"/workspace/repo/", "/workspace/"} {
		if r, ok := strings.CutPrefix(p, pre); ok {
			return r
		}
	}
	if strings.Count(p, "/") > 4 {
		return ".../" + path.Join(path.Base(path.Dir(path.Dir(p))), path.Base(path.Dir(p)), path.Base(p))
	}
	return p
}

func itoa(i int) string { return strconv.Itoa(i) }
