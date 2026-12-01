package sessions

import "testing"

func TestSuggestionIn(t *testing.T) {
	rule := "\x1b[38;5;244m────────\n"
	cases := map[string]string{
		// As captured from a live helper.
		rule + "\x1b[39m❯ \x1b[2mreconnect higgsfield, then fire ep03\x1b[0m\n" + rule + "  \x1b[38;5;246mplan 11% of week\x1b[39m\n": "reconnect higgsfield, then fire ep03",
		rule + "❯ \x1b[2mrun the tests\x1b[22m\n":    "run the tests",
		rule + "❯ fix the bug\n":                     "", // typed, not suggested
		rule + "❯ \n":                                "",
		"no prompt here\n":                           "",
		rule + "❯ \x1b[2mold\x1b[0m\n❯ typed more\n": "", // the input box is the last prompt
	}
	for screen, want := range cases {
		if got := suggestionIn(screen); got != want {
			t.Errorf("%q: got %q, want %q", screen, got, want)
		}
	}
}
