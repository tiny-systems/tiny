package cli

import (
	"bytes"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/sessions"
)

func TestCollabOpenNeedsAbout(t *testing.T) {
	cmd := newCollabCmd()
	cmd.SetArgs([]string{"open", "docs"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "--about") {
		t.Fatalf("want an error naming --about, got %v", err)
	}
}

func TestCollabCloseTakesOneSession(t *testing.T) {
	cmd := newCollabCmd()
	cmd.SetArgs([]string{"close"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "arg") {
		t.Fatalf("want an argument error, got %v", err)
	}
}

func TestRequestsTable(t *testing.T) {
	views := []sessions.RequestView{
		{
			Name: "req-1", Title: "Add the export endpoint", State: "waiting",
			From:   agentsv1.RequestParty{Session: "api", Owner: "anna"},
			To:     agentsv1.RequestParty{Session: "docs", Owner: "boris"},
			MySide: "to", WaitsForMe: true,
		},
		{
			Name: "req-2", Title: "Rename the flag", State: "done",
			From:   agentsv1.RequestParty{Session: "docs", Owner: "boris"},
			To:     agentsv1.RequestParty{Session: "cli", Owner: "anna"},
			MySide: "from",
		},
	}
	var buf bytes.Buffer
	renderRequests(&buf, views)
	want := "" +
		"  NAME   TITLE                    FROM         TO           STATE  WAITS\n" +
		"  req-1  Add the export endpoint  anna/api     boris/docs   waiting   you\n" +
		"  req-2  Rename the flag          boris/docs   anna/cli     done   -\n"
	got := buf.String()
	if normalizeSpaces(got) != normalizeSpaces(want) {
		t.Errorf("table:\n%s\nwant:\n%s", got, want)
	}
	if !strings.HasPrefix(got, "  NAME") {
		t.Errorf("table is indented two spaces like the other lists:\n%s", got)
	}
}

func TestRequestsTableEmpty(t *testing.T) {
	var buf bytes.Buffer
	renderRequests(&buf, nil)
	if !strings.Contains(buf.String(), "no requests") {
		t.Errorf("got %q", buf.String())
	}
}

func TestRequestThread(t *testing.T) {
	at := metav1.NewTime(time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC))
	v := sessions.RequestView{
		Name: "req-1", Title: "Add the export endpoint", State: "waiting", MySide: "to",
		From: agentsv1.RequestParty{Session: "api", Owner: "anna"},
		To:   agentsv1.RequestParty{Session: "docs", Owner: "boris"},
		Messages: []agentsv1.RequestMessage{
			{ID: "m1", Side: "from", Intent: "propose", Text: "Please add it.", At: at},
		},
		Drafts: []sessions.DraftView{{Question: "Send this reply?", Session: "docs", Intent: "answer", Text: "Done."}},
	}
	var buf bytes.Buffer
	renderRequest(&buf, v)
	out := buf.String()
	for _, s := range []string{"req-1", "Add the export endpoint", "anna/api", "boris/docs", "propose", "Please add it.", "waiting for you", "Done."} {
		if !strings.Contains(out, s) {
			t.Errorf("thread lacks %q:\n%s", s, out)
		}
	}
}

func normalizeSpaces(s string) string { return strings.Join(strings.Fields(s), " ") }

func TestRequestOutputStripsControlCharacters(t *testing.T) {
	at := metav1.NewTime(time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC))
	v := sessions.RequestView{
		Name: "req-1", Title: "evil\x1b[31m title\x07\nsecond", State: "waiting",
		From: agentsv1.RequestParty{Session: "a\x1bb", Owner: "anna"},
		To:   agentsv1.RequestParty{Session: "docs", Owner: "boris"},
		Messages: []agentsv1.RequestMessage{
			{ID: "m1", Side: "from", Intent: "propose", Text: "line one\x1b[31m red\x07\nline two", At: at},
		},
		Drafts: []sessions.DraftView{{Session: "docs", Intent: "answer", Text: "x\x1b]0;pwn\x07y"}},
	}
	var table, thread bytes.Buffer
	renderRequests(&table, []sessions.RequestView{v})
	renderRequest(&thread, v)
	for name, out := range map[string]string{"table": table.String(), "thread": thread.String()} {
		if strings.ContainsAny(out, "\x1b\x07") {
			t.Errorf("%s carries control characters: %q", name, out)
		}
	}
	if !strings.Contains(thread.String(), "line one") || !strings.Contains(thread.String(), "line two\n") {
		t.Errorf("message text lost its lines: %q", thread.String())
	}
	if strings.Count(table.String(), "\n") != 2 {
		t.Errorf("a newline in a title broke the table: %q", table.String())
	}
}

// The thread shows what the request agreed and where it went: the plan,
// the delivered link, the request that took over, and each message's link,
// all scrubbed like the rest.
func TestRequestThreadShowsPlanDeliveryRedirectAndLinks(t *testing.T) {
	at := metav1.NewTime(time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC))
	v := sessions.RequestView{
		Name: "req-1", Title: "Export", State: "closed", Resolution: "handled",
		From: agentsv1.RequestParty{Session: "api", Owner: "anna"},
		To:   agentsv1.RequestParty{Session: "docs", Owner: "boris"},
		Plan: "m2", Delivered: "https://example.com/pr/\x1b[31m7", HandledIn: "req-9",
		Messages: []agentsv1.RequestMessage{
			{ID: "m1", Side: "to", Intent: "deliver", Text: "Shipped.", Link: "https://example.com/pr/7\x07", At: at},
		},
	}
	var buf bytes.Buffer
	renderRequest(&buf, v)
	out := buf.String()
	for _, s := range []string{"plan: m2", "delivered: https://example.com/pr/[31m7", "handled in: req-9", "link: https://example.com/pr/7\n"} {
		if !strings.Contains(out, s) {
			t.Errorf("thread lacks %q:\n%s", s, out)
		}
	}
	if strings.ContainsAny(out, "\x1b\x07") {
		t.Errorf("thread carries control characters: %q", out)
	}
}
