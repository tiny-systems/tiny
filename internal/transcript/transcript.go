/*
Package transcript turns an agent's own session log into a conversation a
person can read: what was said, and each step the agent took (a command
it ran, a file it changed, what it read), with the step's result folded
in once it arrives.

It reads the logs tiny's agents write: Claude Code's
($CLAUDE_CONFIG_DIR/projects/<cwd>/<session>.jsonl), Codex's rollout
($CODEX_HOME/sessions/YYYY/MM/DD/rollout-*.jsonl) and Gemini CLI's chat
($HOME/.gemini/tmp/<project>/chats/session-*.jsonl). Lines are fed one at a
time, in order, so a log can be read incrementally as it grows. Hidden
reasoning is never shown; outputs are capped.
*/
package transcript

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Kinds of entry.
const (
	KindYou  = "you"  // a message to the agent
	KindText = "text" // the agent's reply
	KindTool = "tool" // a step the agent took
	KindTodo = "todo" // the agent's to-do list, as it set it
	KindNote = "note" // an event: compacted, interrupted
	// KindOther is something in the conversation a reader can't show
	// yet (an image, a document, a block type added after this parser):
	// Text says what it is in plain words, so it is never just dropped.
	KindOther = "other"
)

// Verbs a step is described with, and the roles and block types read.
const (
	verbRan    = "Ran"
	verbEdited = "Edited"
	verbWrote  = "Wrote"
	verbUsed   = "Used"
	verbRead   = "Read"
	assistant  = "assistant"
	userRole   = "user"
	textBlock  = "text"
	// noteStopped marks a step ended with Esc.
	noteStopped = "Stopped"
)

// Caps on what an entry carries, so a long log stays cheap to send.
const (
	maxOutput = 4 << 10
	maxDetail = 8 << 10
	maxLines  = 200
)

// Entry is one item in the conversation.
type Entry struct {
	ID    string    `json:"id"`
	Kind  string    `json:"kind"`
	At    time.Time `json:"at"`
	Text  string    `json:"text,omitempty"`
	Tool  *Tool     `json:"tool,omitempty"`
	Todos []Todo    `json:"todos,omitempty"`
}

// Tool is a step: what it did, to what, and how it went.
type Tool struct {
	Name string `json:"name"` // the tool's own name
	// Verb and Target say it in words: "Ran" `go test ./...`, "Edited"
	// src/app.ts, "Read" README.md.
	Verb   string `json:"verb"`
	Target string `json:"target"`
	// Detail is the change (a diff) or the input, Output what came back.
	Detail  string `json:"detail,omitempty"`
	Output  string `json:"output,omitempty"`
	Added   int    `json:"added,omitempty"`
	Removed int    `json:"removed,omitempty"`
	Error   bool   `json:"error,omitempty"`
	Done    bool   `json:"done"`
}

// Todo is one item on the agent's list.
type Todo struct {
	Text   string `json:"text"`
	Status string `json:"status"` // pending, in_progress, completed
}

// Usage is how much of the model's memory (its context window) the
// conversation fills, and what it has generated so far.
type Usage struct {
	// Model is the model's ID as the log names it.
	Model string `json:"model,omitempty"`
	// Effort is the effort level of the latest turn, when the log says
	// (Claude Code does: low, medium, high, xhigh, max).
	Effort string `json:"effort,omitempty"`
	// Context is the tokens the latest request carried: roughly what the
	// conversation fills now.
	Context int `json:"context"`
	// Window is the model's context window when the log says (Codex
	// does; Claude Code doesn't).
	Window int `json:"window,omitempty"`
	// Output is the tokens generated in the whole conversation.
	Output int `json:"output"`
}

// Log is a conversation being read.
type Log struct {
	Usage   Usage
	Entries []Entry
	// Version changes whenever Entries do.
	Version int
	byID    map[string]int
	n       int
	// outByMsg is each Claude message's output tokens: a message split
	// over several lines repeats its usage, and must count once.
	outByMsg map[string]int
}

// claudeUsage records one assistant line's usage.
func (l *Log) claudeUsage(msgID, model string, in, cacheNew, cacheRead, out int) {
	if model != "" && model != "<synthetic>" {
		l.Usage.Model = model
	}
	if ctx := in + cacheNew + cacheRead; ctx > 0 {
		l.Usage.Context = ctx
	}
	if l.outByMsg == nil {
		l.outByMsg = map[string]int{}
	}
	if prev := l.outByMsg[msgID]; out > prev {
		l.Usage.Output += out - prev
		l.outByMsg[msgID] = out
	}
	l.Version++
}

// hidden are tools that would only repeat or clutter: tiny's own, whose
// result shows elsewhere in the app (a question or permission card, a
// shown file, the helper's title), and the CLI's tool loader.
func hidden(name string) bool {
	if name == "ToolSearch" {
		return true
	}
	for _, t := range []string{"ask_human", "await_answer", "show_user", "set_title", "expose_port", "session_create", "enable_store"} {
		if isTinyTool(name, t) {
			return true
		}
	}
	return false
}

// isTinyTool says whether a call names one of tiny's own tools. Claude
// names MCP tools mcp__tiny__<tool>, gemini mcp_tiny_<tool>.
func isTinyTool(name, tool string) bool {
	return strings.HasSuffix(name, "__"+tool) || name == tool || name == "mcp_tiny_"+tool
}

// peerStep describes a message to another session, or the wait for its
// answer, in words instead of as a raw tool call. False for other tools.
func peerStep(t *Tool, name string, raw json.RawMessage) bool {
	var in map[string]any
	_ = json.Unmarshal(raw, &in)
	str := func(k string) string { v, _ := in[k].(string); return v }
	switch {
	case isTinyTool(name, "session_send"):
		t.Verb, t.Target = "Messaged", short(str("to"), 80)
		t.Detail = capText(str("text"), maxDetail)
	case isTinyTool(name, "await_reply"):
		t.Verb, t.Target = "Waited for a reply from", short(str("from"), 80)
	default:
		return false
	}
	return true
}

// blankTaskPrompt starts what the entrypoint tells an agent that was
// given no task. It's tiny talking to the agent, not the person: never
// shown as their message.
const blankTaskPrompt = "No task was given. Call set_title with 'waiting for instructions'"

func (l *Log) add(e Entry) {
	if e.Kind == KindYou && strings.HasPrefix(strings.TrimSpace(e.Text), blankTaskPrompt) {
		return
	}
	if l.byID == nil {
		l.byID = map[string]int{}
	}
	l.n++
	if e.ID == "" {
		e.ID = fmt.Sprintf("e%d", l.n)
	}
	if i, ok := l.byID[e.ID]; ok {
		l.Entries[i] = e
	} else {
		l.byID[e.ID] = len(l.Entries)
		l.Entries = append(l.Entries, e)
	}
	l.Version++
}

// result folds a step's outcome into the step.
func (l *Log) result(id, out string, isErr bool) {
	i, ok := l.byID[id]
	if !ok || l.Entries[i].Tool == nil {
		return
	}
	t := *l.Entries[i].Tool
	t.Output, t.Error, t.Done = capText(out, maxOutput), isErr || t.Error, true
	if !t.Error && (t.Verb == verbEdited || t.Verb == verbWrote) {
		t.Output = "" // "The file was updated." says nothing the diff doesn't
	}
	l.Entries[i].Tool = &t
	l.Version++
}

// Feed reads one line of any of the log formats.
func (l *Log) Feed(line []byte) {
	var head struct {
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
		Content json.RawMessage `json:"content"`
		Message json.RawMessage `json:"message"`
	}
	if json.Unmarshal(line, &head) != nil {
		return
	}
	switch {
	case len(head.Payload) > 0:
		l.feedCodex(line)
	case isGemini(head.Type, head.Content, head.Message):
		l.feedGemini(line)
	default:
		l.feedClaude(line)
	}
}

func capText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8Start(s[cut]) {
		cut--
	}
	return s[:cut] + "\n…"
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }

func capLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) <= n {
		return s
	}
	return strings.Join(lines[:n], "\n") + fmt.Sprintf("\n… %d more lines", len(lines)-n)
}

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

// diff shows a replacement as removed then added lines, and counts them.
func diff(old, neu string) (string, int, int) {
	var b strings.Builder
	rm, add := 0, 0
	if old != "" {
		for ln := range strings.SplitSeq(strings.TrimSuffix(old, "\n"), "\n") {
			b.WriteString("-" + ln + "\n")
			rm++
		}
	}
	if neu != "" {
		for ln := range strings.SplitSeq(strings.TrimSuffix(neu, "\n"), "\n") {
			b.WriteString("+" + ln + "\n")
			add++
		}
	}
	return capText(capLines(b.String(), maxLines), maxDetail), add, rm
}

func short(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len([]rune(s)) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}
