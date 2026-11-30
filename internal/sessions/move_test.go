package sessions

// A move leaves the garden's sign-ins and the entrypoint's bookkeeping
// behind, and carries everything else, .git and the conversations included.

import (
	"strings"
	"testing"
)

func TestMoveLeavesSignInsBehind(t *testing.T) {
	cmd := moveTarCreate()
	for _, p := range []string{"./.claude/.credentials.json", "./.codex/auth.json", "./.gemini/oauth_creds.json", "./.tiny", "./lost+found",
		"./.ssh", "./.git-credentials", "./.netrc", "./.npmrc", "./.docker/config.json", "./.config/gh"} {
		if !strings.Contains(cmd, `--exclude="`+p+`"`) {
			t.Errorf("%s travels with a move: %s", p, cmd)
		}
	}
	if !strings.HasPrefix(cmd, "cd /workspace && tar -czf -") || !strings.HasSuffix(cmd, " .") {
		t.Fatalf("not the whole workspace: %s", cmd)
	}
}
