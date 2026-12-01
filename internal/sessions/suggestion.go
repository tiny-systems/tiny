package sessions

import (
	"context"
	"io"
	"regexp"
	"slices"
	"strings"
)

// Suggestion is the next message Claude Code suggests in its input box,
// dim text after the prompt, or "" when it shows none (or something has
// been typed there).
func (s *Store) Suggestion(ctx context.Context, pod string) (string, error) {
	var out strings.Builder
	err := s.execStream(ctx, pod, agentContainer, []string{"sh", "-c",
		`exec "$([ -x /tiny/bin/tmux ] && echo /tiny/bin/tmux || echo tmux)" capture-pane -p -e -t main`},
		nil, &out, io.Discard)
	if err != nil {
		return "", err
	}
	return suggestionIn(out.String()), nil
}

// suggested is the input line holding only dim text: "❯ " (or with a
// no-break space), then SGR 2 ... reset.
var suggested = regexp.MustCompile(`^(?:\x1b\[[0-9;]*m)*❯[ \x{00a0}]\x1b\[2m([^\x1b]+)\x1b\[(?:0|22)?m\s*$`)

// suggestionIn finds the suggestion on a screen captured with escapes,
// from the bottom, since the input box is the last prompt on it.
func suggestionIn(screen string) string {
	for _, line := range slices.Backward(strings.Split(screen, "\n")) {
		line = strings.TrimRight(line, " ")
		if !strings.Contains(line, "❯") {
			continue
		}
		if m := suggested.FindStringSubmatch(line); m != nil {
			return strings.TrimSpace(m[1])
		}
		return ""
	}
	return ""
}
