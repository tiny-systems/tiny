package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/tiny-systems/tiny/internal/playbook"
)

func TestPrintLibraryShowsTeamAndBroken(t *testing.T) {
	var out bytes.Buffer
	printLibrary(&out, playbook.Library(map[string]string{"broken": "name: ["}))
	got := out.String()
	for _, want := range []string{"review-panel", "dispute", "council", "broken", "can't be used"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
}

func TestParseForList(t *testing.T) {
	if got := parseFor(" anna, group:reviewers ,"); strings.Join(got, "|") != "anna|group:reviewers" {
		t.Errorf("got %v", got)
	}
}
