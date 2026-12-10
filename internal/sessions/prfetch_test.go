package sessions

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParsePR(t *testing.T) {
	good := map[string]PR{
		"tiny-systems/tiny#212":                               {"tiny-systems", "tiny", 212},
		"https://github.com/tiny-systems/tiny/pull/212":       {"tiny-systems", "tiny", 212},
		"https://github.com/tiny-systems/tiny/pull/212/files": {"tiny-systems", "tiny", 212},
	}
	for in, want := range good {
		got, err := ParsePR(in)
		if err != nil || got != want {
			t.Errorf("ParsePR(%q) = %+v, %v", in, got, err)
		}
	}
	for _, in := range []string{"tiny-systems/tiny", "https://gitlab.com/a/b/-/merge_requests/1", "a/b#0", "a b/c#1", "-x/y#1"} {
		if _, err := ParsePR(in); err == nil {
			t.Errorf("ParsePR(%q) accepted", in)
		}
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(gitEnv(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// prFixture is a bare repo with main and a PR head at refs/pull/7/head.
func prFixture(t *testing.T) (bare, prCommit string) {
	t.Helper()
	root := t.TempDir()
	bare = filepath.Join(root, "repo.git")
	work := filepath.Join(root, "work")
	git(t, root, "init", "-q", "--bare", "-b", "main", bare)
	git(t, root, "init", "-q", "-b", "main", work)
	git(t, work, "commit", "-q", "--allow-empty", "-m", "base")
	git(t, work, "remote", "add", "origin", bare)
	git(t, work, "push", "-q", "origin", "main")
	git(t, work, "checkout", "-q", "-b", "feature")
	git(t, work, "commit", "-q", "--allow-empty", "-m", "the change")
	prCommit = git(t, work, "rev-parse", "HEAD")
	git(t, work, "push", "-q", "origin", "feature:refs/pull/7/head")
	return bare, prCommit
}

func TestFetchPR(t *testing.T) {
	bare, want := prFixture(t)
	old := cloneURL
	cloneURL = func(PR) string { return bare }
	t.Cleanup(func() { cloneURL = old })
	dir := filepath.Join(t.TempDir(), "pr")
	base, err := FetchPR(t.Context(), PR{"o", "r", 7}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if base != "main" {
		t.Errorf("base = %q", base)
	}
	if got := git(t, dir, "rev-parse", "HEAD"); got != want {
		t.Errorf("HEAD = %s, want the PR commit %s", got, want)
	}
	if got := git(t, dir, "branch", "--show-current"); got != "tiny-pr-7" {
		t.Errorf("branch = %s", got)
	}
}

func TestFetchPRNoAccess(t *testing.T) {
	old := cloneURL
	cloneURL = func(PR) string { return filepath.Join(t.TempDir(), "missing.git") }
	t.Cleanup(func() { cloneURL = old })
	start := time.Now()
	_, err := FetchPR(t.Context(), PR{"o", "r", 7}, filepath.Join(t.TempDir(), "pr"))
	if err == nil || !strings.Contains(err.Error(), "couldn't fetch PR o/r#7 with your git access") {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Error("took too long; something waited for input")
	}
	if env := gitEnv(); !slices.Contains(env, "GIT_TERMINAL_PROMPT=0") {
		t.Error("git may prompt for a password")
	}
}

func TestReachPR(t *testing.T) {
	bare, _ := prFixture(t)
	old := cloneURL
	cloneURL = func(PR) string { return bare }
	t.Cleanup(func() { cloneURL = old })
	if err := ReachPR(t.Context(), PR{"o", "r", 7}); err != nil {
		t.Fatalf("PR 7 exists: %v", err)
	}
	err := ReachPR(t.Context(), PR{"o", "r", 8})
	if err == nil || !strings.Contains(err.Error(), "o/r has no pull request #8") {
		t.Fatalf("missing PR: err = %v", err)
	}
	cloneURL = func(PR) string { return filepath.Join(t.TempDir(), "missing.git") }
	err = ReachPR(t.Context(), PR{"o", "r", 7})
	if err == nil || !strings.Contains(err.Error(), "couldn't reach PR o/r#7 with your git access") {
		t.Fatalf("no access: err = %v", err)
	}
}
