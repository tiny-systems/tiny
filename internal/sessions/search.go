package sessions

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tiny-systems/tiny/internal/transcript"
)

// searchScript prints the lines of a session's conversation logs (its
// newest 20, sub-agents left out, as transcriptScript) that contain $1,
// any case, at most 300 per log. The query is an argument: it never
// reaches the shell.
const searchScript = `files=$(ls -t /workspace/.claude/projects/*/*.jsonl /workspace/.codex/sessions/*/*/*/rollout-*.jsonl /workspace/.gemini/tmp/*/chats/session-*.jsonl 2>/dev/null | grep -v '/agent-' | head -n 20)
[ -n "$files" ] || exit 0
grep -F -i -h -m 300 -- "$1" $files 2>/dev/null
exit 0`

// searchOutput caps what one session's search sends back.
const searchOutput = 4 << 20

// SearchHit is a message to or from a session's agent that contains what
// was searched for.
type SearchHit struct {
	// Kind is transcript.KindYou (a message to the agent) or KindText
	// (its reply).
	Kind string    `json:"kind"`
	At   time.Time `json:"at"`
	// Text is the message around the match, at most about 200 characters.
	Text string `json:"text"`
}

// SearchTranscripts finds query (any case) in what was said to and by a
// running session's agent, across its conversations, newest first. Steps
// and their output aren't searched.
func (s *Store) SearchTranscripts(ctx context.Context, pod, query string) ([]SearchHit, error) {
	query = strings.TrimSpace(query)
	if pod == "" || utf8.RuneCountInString(query) < 2 {
		return nil, nil
	}
	var out bytes.Buffer
	w := &capWriter{buf: &out, limit: searchOutput}
	if err := s.execStream(ctx, pod, agentContainer, []string{"sh", "-c", searchScript, "sh", query}, nil, w, io.Discard); err != nil {
		return nil, fmt.Errorf("search the conversation: %w", err)
	}
	return matchLines(out.Bytes(), query), nil
}

// matchLines reads log lines grep found and keeps the messages whose words
// contain query: grep matched the raw line, which also holds ids, tool
// output and escapes.
func matchLines(raw []byte, query string) []SearchHit {
	var hits []SearchHit
	seen := map[string]bool{}
	for line := range bytes.SplitSeq(raw, []byte("\n")) {
		var l transcript.Log
		l.Feed(line)
		for _, e := range l.Entries {
			if e.Kind != transcript.KindYou && e.Kind != transcript.KindText {
				continue
			}
			text, ok := around(e.Text, query, 200)
			if !ok || seen[e.Kind+text] {
				continue
			}
			seen[e.Kind+text] = true
			hits = append(hits, SearchHit{Kind: e.Kind, At: e.At, Text: text})
		}
	}
	// Newest first; grep gave each log oldest first.
	slices.SortStableFunc(hits, func(a, b SearchHit) int { return b.At.Compare(a.At) })
	return hits
}

// around is the part of text, on one line, that holds query (any case),
// about width characters with "…" where it was cut; ok is false when text
// doesn't hold it.
func around(text, query string, width int) (string, bool) {
	flat := strings.Join(strings.Fields(text), " ")
	i := strings.Index(strings.ToLower(flat), strings.ToLower(query))
	if i < 0 {
		return "", false
	}
	r := []rune(flat)
	at := utf8.RuneCountInString(strings.ToLower(flat)[:i])
	start := max(0, at-width/3)
	end := min(len(r), start+width)
	start = max(0, min(start, end-width))
	out := string(r[start:end])
	if start > 0 {
		out = "…" + out
	}
	if end < len(r) {
		out += "…"
	}
	return out, true
}
