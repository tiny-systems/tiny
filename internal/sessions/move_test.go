package sessions

// A move leaves the garden's sign-ins and the entrypoint's bookkeeping
// behind, and carries everything else, .git and the conversations included.

import (
	"fmt"
	"strings"
	"testing"
)

func TestMoveLeavesSignInsBehind(t *testing.T) {
	for _, cmd := range []string{moveTarCreate(), moveTarExtract()} {
		for _, p := range []string{"./.claude/.credentials.json", "./.codex/auth.json", "./.gemini/oauth_creds.json", "./.tiny", "./lost+found",
			"./.ssh", "./.gemini/google_accounts.json", "./.git-credentials", "./.netrc", "./.npmrc", "./.docker/config.json", "./.config/gh"} {
			if !strings.Contains(cmd, `--exclude="`+p+`"`) {
				t.Errorf("%s travels with a move: %s", p, cmd)
			}
		}
	}
	cmd := moveTarCreate()
	if !strings.HasPrefix(cmd, "cd /workspace && tar -czf -") || !strings.HasSuffix(cmd, " .") {
		t.Fatalf("not the whole workspace: %s", cmd)
	}
}

func TestParseSummary(t *testing.T) {
	out := "files 12\nkb 2048\nentry src/\nentry README.md\nentry \ngit 1\nbranch main\nchanged 3\n"
	w := parseSummary(out)
	if w.Files != 12 || w.Bytes != 2048<<10 || !w.Git || w.Branch != "main" || w.Changed != 3 {
		t.Fatalf("got %+v", w)
	}
	if len(w.Entries) != 2 || w.Entries[0] != "src/" || w.Entries[1] != "README.md" {
		t.Fatalf("entries %v", w.Entries)
	}
	if got := parseSummary(""); got.Files != 0 || got.Git || len(got.Entries) != 0 {
		t.Fatalf("empty: %+v", got)
	}
	var many strings.Builder
	for i := range summaryEntries + 5 {
		fmt.Fprintf(&many, "entry f%d\n", i)
	}
	if w := parseSummary(many.String()); len(w.Entries) != summaryEntries || w.More != 5 {
		t.Fatalf("cap: %d more %d", len(w.Entries), w.More)
	}
}
