package sessions

import (
	"strings"
	"testing"
)

// Only what was said is found, not ids or steps, newest first, cut around
// the match.
func TestMatchLines(t *testing.T) {
	long := strings.Repeat("filler words here ", 30)
	raw := strings.Join([]string{
		`{"type":"user","timestamp":"2026-12-01T10:00:00Z","message":{"role":"user","content":"Fix the Welcome email typo"}}`,
		`{"type":"assistant","timestamp":"2026-12-01T10:05:00Z","message":{"id":"m1","role":"assistant",` +
			`"content":[{"type":"text","text":"` + long + `I fixed the welcome email. ` + long + `"}]}}`,
		`{"type":"assistant","timestamp":"2026-12-01T10:06:00Z","message":{"id":"welcome-id","role":"assistant",` +
			`"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"grep welcome"}}]}}`,
		`{"timestamp":"2026-12-01T11:00:00Z","type":"event_msg","payload":{"type":"user_message","message":"send the WELCOME batch"}}`,
		`not json welcome`,
		`{"type":"assistant","timestamp":"2026-12-01T10:05:0`, // cut off by the output cap
	}, "\n")
	hits := matchLines([]byte(raw), "welcome")
	if len(hits) != 3 {
		t.Fatalf("hits = %+v", hits)
	}
	if hits[0].Text != "send the WELCOME batch" || hits[0].Kind != "you" {
		t.Errorf("newest first: %+v", hits[0])
	}
	if hits[1].Kind != "text" || !strings.HasPrefix(hits[1].Text, "…") || !strings.HasSuffix(hits[1].Text, "…") ||
		!strings.Contains(hits[1].Text, "fixed the welcome email") || len([]rune(hits[1].Text)) > 202 {
		t.Errorf("cut around the match: %q", hits[1].Text)
	}
	if hits[2].Text != "Fix the Welcome email typo" {
		t.Errorf("oldest last: %+v", hits[2])
	}
}

func TestAround(t *testing.T) {
	if _, ok := around("nothing here", "welcome", 50); ok {
		t.Fatal("found what isn't there")
	}
	if got, _ := around("Short welcome\nnote", "WELCOME", 50); got != "Short welcome note" {
		t.Fatalf("got %q", got)
	}
}
