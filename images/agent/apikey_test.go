package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// apiKeyScript cuts the API key approval function out of entrypoint.sh, so
// the test runs the shell the image runs.
func apiKeyScript(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("entrypoint.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	start := strings.Index(s, "# --- api key approval ---")
	end := strings.Index(s, "# --- end api key approval ---")
	if start < 0 || end < start {
		t.Fatal("api key approval markers missing from entrypoint.sh")
	}
	return s[start:end]
}

func write(t *testing.T, path, s string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func approveKey(t *testing.T, file, key string) {
	t.Helper()
	cmd := exec.Command("sh", "-c", apiKeyScript(t)+"\napprove_api_key \"$1\"\n", "sh", file)
	cmd.Env = append(os.Environ(), "ANTHROPIC_API_KEY="+key)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("approve_api_key: %v\n%s", err, out)
	}
}

func approved(t *testing.T, file string) []string {
	t.Helper()
	var c struct {
		Custom struct {
			Approved []string `json:"approved"`
		} `json:"customApiKeyResponses"`
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatalf("not JSON after approval: %v\n%s", err, b)
	}
	return c.Custom.Approved
}

const testKey = "sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789-ABCDEFGHIJKLMNOPQRST"

// Claude Code, started interactively with ANTHROPIC_API_KEY set, asks
// whether to use the key and waits: in a session nobody answers, so the
// pod idles until its timeout. The key's last 20 characters in
// customApiKeyResponses.approved answer it in advance.
func TestApproveAPIKeyOnAFreshConfig(t *testing.T) {
	f := filepath.Join(t.TempDir(), ".claude.json")
	write(t, f, `{
  "hasCompletedOnboarding": true,
  "projects": {"/workspace": {"hasTrustDialogAccepted": true}}
}
`)
	approveKey(t, f, testKey)
	if got := approved(t, f); len(got) != 1 || got[0] != testKey[len(testKey)-20:] {
		t.Fatalf("approved %v", got)
	}
	if strings.Contains(read(t, f), testKey[:len(testKey)-20]) {
		t.Fatal("more of the key than its last 20 characters was written")
	}
	// Starting again changes nothing.
	approveKey(t, f, testKey)
	if got := approved(t, f); len(got) != 1 {
		t.Fatalf("approved twice: %v", got)
	}
}

// A resumed session's config was rewritten by claude, maybe with another
// key approved (or one rejected) before: the new key joins the list.
func TestApproveAPIKeyJoinsAnExistingList(t *testing.T) {
	for _, before := range []string{
		`{"customApiKeyResponses": {"approved": [], "rejected": []}, "theme": "dark"}`,
		`{
  "theme": "dark",
  "customApiKeyResponses": {
    "approved": [
      "OLDKEYOLDKEYOLDKEY00"
    ],
    "rejected": []
  }
}`,
	} {
		f := filepath.Join(t.TempDir(), ".claude.json")
		write(t, f, before)
		approveKey(t, f, testKey)
		got := approved(t, f)
		found := false
		for _, a := range got {
			found = found || a == testKey[len(testKey)-20:]
		}
		if !found {
			t.Fatalf("from %s: approved %v", before, got)
		}
	}
}

// With no API key (a subscription token instead), nothing changes.
func TestApproveAPIKeyWithoutAKey(t *testing.T) {
	f := filepath.Join(t.TempDir(), ".claude.json")
	before := `{"hasCompletedOnboarding": true}`
	write(t, f, before)
	approveKey(t, f, "")
	if read(t, f) != before {
		t.Fatalf("changed: %s", read(t, f))
	}
}
