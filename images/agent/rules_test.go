package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// houseRulesScript cuts the house-rules functions out of entrypoint.sh, so
// the test runs the shell the image runs.
func houseRulesScript(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("entrypoint.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	start := strings.Index(s, "# --- house rules ---")
	end := strings.Index(s, "# --- end house rules ---")
	if start < 0 || end < start {
		t.Fatal("house rules markers missing from entrypoint.sh")
	}
	return s[start:end]
}

func refreshRules(t *testing.T, file string) {
	t.Helper()
	script := houseRulesScript(t) + "\nrefresh_rules \"$1\"\n"
	out, err := exec.Command("sh", "-c", script, "sh", file).CombinedOutput()
	if err != nil {
		t.Fatalf("refresh_rules: %v\n%s", err, out)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A session made by an older release still carries the rules of that
// release. On the next start it must get today's, and keep what the user
// added after them.
func TestRefreshRulesUpdatesAnOldSession(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "CLAUDE.md")
	old := "# You are a tiny session\n\nold rules\n" +
		"  not open more work: the courier outside the cluster turns the bundle\n" +
		"  into a pull request. Committing without bundling leaves the work\n" +
		"  stranded in the pod.\n" +
		"\n## Mine\nuse pnpm\n"
	if err := os.WriteFile(f, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	refreshRules(t, f)
	got := read(t, f)
	if strings.Contains(got, "the courier outside the cluster turns the bundle") {
		t.Error("the old outbox wording survived")
	}
	if !strings.Contains(got, "never claim it was pushed") {
		t.Error("today's outbox wording is missing")
	}
	if !strings.HasSuffix(got, "\n## Mine\nuse pnpm\n") {
		t.Errorf("the user's own lines were lost:\n%s", got)
	}

	// Started again: rewritten in place, not duplicated.
	refreshRules(t, f)
	again := read(t, f)
	if again != got {
		t.Errorf("a second start changed the file:\n%s", again)
	}
	if n := strings.Count(again, "# You are a tiny session"); n != 1 {
		t.Errorf("rules appear %d times", n)
	}
}

func TestRefreshRulesKeepsLinesAroundTheBlock(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "AGENTS.md")
	refreshRules(t, f) // a new session
	fresh := read(t, f)
	if !strings.Contains(fresh, "# You are a tiny session") {
		t.Fatalf("new file has no rules:\n%s", fresh)
	}
	stale := strings.Replace(fresh, "never claim it was pushed", "STALE", 1)
	if err := os.WriteFile(f, []byte("above\n"+stale+"below\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	refreshRules(t, f)
	got := read(t, f)
	if got != "above\n"+fresh+"below\n" {
		t.Errorf("block not refreshed in place:\n%s", got)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.tiny-*")); len(left) > 0 {
		t.Errorf("temp files left behind: %v", left)
	}
}

// A file tiny didn't write is the user's; tiny leaves it alone.
func TestRefreshRulesLeavesAUsersOwnFile(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "CLAUDE.md")
	const own = "# Project notes\nbuild with make\n"
	if err := os.WriteFile(f, []byte(own), 0o644); err != nil {
		t.Fatal(err)
	}
	refreshRules(t, f)
	if got := read(t, f); got != own {
		t.Errorf("user's file changed:\n%s", got)
	}
}

// The conversation's name is the latest /rename, else Claude Code's own
// generated title, else nothing.
func TestConversationName(t *testing.T) {
	dir := t.TempDir()
	write := func(lines ...string) string {
		f := filepath.Join(dir, "t.jsonl")
		if err := os.WriteFile(f, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return f
	}
	ai := func(s string) string { return `{"type":"ai-title","aiTitle":"` + s + `"}` }
	custom := func(s string) string { return `{"type":"custom-title","customTitle":"` + s + `"}` }
	cases := []struct {
		name  string
		lines []string
		want  string
	}{
		{"nothing", []string{`{"type":"user","message":{"content":"hi"}}`}, ""},
		{"ai title", []string{ai("Old idea"), ai("Fix checkout test")}, "Fix checkout test"},
		{"rename wins", []string{custom("Checkout"), ai("Fix checkout test")}, "Checkout"},
		{"latest rename", []string{custom("First"), custom("Second")}, "Second"},
	}
	for _, c := range cases {
		if got := conversationName(write(c.lines...)); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
	if got := conversationName(""); got != "" {
		t.Errorf("no transcript: %q", got)
	}
}
