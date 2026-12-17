package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// headlessScript cuts the headless run-script writer out of entrypoint.sh,
// so the test runs the shell the image runs.
func headlessScript(t *testing.T) string {
	t.Helper()
	s := read(t, "entrypoint.sh")
	start := strings.Index(s, "# --- headless run ---")
	end := strings.Index(s, "# --- end headless run ---")
	if start < 0 || end < start {
		t.Fatal("headless run markers missing from entrypoint.sh")
	}
	return s[start:end]
}

// runHeadless writes the run script for mode ("fresh" or "resume") and runs
// it with stand-ins for claude and tiny-notify that record their arguments.
// claudeExit is what the stand-in claude exits with.
func runHeadless(t *testing.T, state, mode, claudeExit string) {
	t.Helper()
	bin := t.TempDir()
	fake := func(name, body string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fake("claude", `printf '%s\n' "$@" > "$TINY_STATE/claude-args"`+"\n"+
		`echo run >> "$TINY_STATE/claude-runs"`+"\nexit "+claudeExit+"\n")
	fake("tiny-notify", `echo "$@" >> "$TINY_STATE/notified"`+"\n")
	// The script idles after the agent exits; the stand-in ends it instead.
	fake("sleep", "kill -TERM $PPID\n")
	run := filepath.Join(state, "run.sh")
	script := headlessScript(t) + "\nwrite_headless_run \"$1\" \"$2\"\n"
	if out, err := exec.Command("sh", "-c", script, "sh", run, mode).CombinedOutput(); err != nil {
		t.Fatalf("write_headless_run: %v\n%s", err, out)
	}
	cmd := exec.Command("sh", run)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "TINY_STATE="+state,
		"TINY_TASK=buy a ticket", "TINY_MODEL=claude-test", "TINY_MCP_CONFIG=/x/mcp.json")
	_ = cmd.Run() // ends by the stand-in sleep's signal
}

func TestHeadlessRunsTheTaskAsOneTurn(t *testing.T) {
	state := t.TempDir()
	runHeadless(t, state, "fresh", "0")
	args := strings.Split(strings.TrimSpace(read(t, filepath.Join(state, "claude-args"))), "\n")
	want := []string{"-p", "--model", "claude-test", "--mcp-config", "/x/mcp.json",
		"--permission-mode", "bypassPermissions", "buy a ticket"}
	if strings.Join(args, "|") != strings.Join(want, "|") {
		t.Fatalf("claude args = %q, want %q", args, want)
	}
	if got := strings.TrimSpace(read(t, filepath.Join(state, "notified"))); got != "--exited 0" {
		t.Fatalf("notified %q, want the exit reported once", got)
	}
}

func TestHeadlessReportsAFailedTurn(t *testing.T) {
	state := t.TempDir()
	runHeadless(t, state, "fresh", "1")
	if got := strings.TrimSpace(read(t, filepath.Join(state, "notified"))); got != "--exited 1" {
		t.Fatalf("notified %q, want --exited 1", got)
	}
}

// A pod replaced mid-turn continues the conversation with the restart note.
func TestHeadlessResumeContinuesAnUnfinishedTurn(t *testing.T) {
	state := t.TempDir()
	runHeadless(t, state, "resume", "0")
	args := read(t, filepath.Join(state, "claude-args"))
	if !strings.HasPrefix(args, "-p\n") || !strings.Contains(args, "\n--continue\n") ||
		!strings.Contains(args, "The infrastructure restarted your session.") || strings.Contains(args, "buy a ticket") {
		t.Fatalf("claude args = %q", args)
	}
}

// A pod replaced after the turn ended must not run (and bill) it again.
func TestHeadlessResumeDoesNotRerunAFinishedTurn(t *testing.T) {
	state := t.TempDir()
	runHeadless(t, state, "fresh", "3")
	runHeadless(t, state, "resume", "0")
	if runs := strings.Count(read(t, filepath.Join(state, "claude-runs")), "run"); runs != 1 {
		t.Fatalf("claude ran %d times, want 1", runs)
	}
	if got := strings.TrimSpace(read(t, filepath.Join(state, "notified"))); got != "--exited 3\n--exited 3" {
		t.Fatalf("notified %q, want the first exit code both times", got)
	}
}
