package sessions

import (
	"context"
	"io"
	"strings"
)

// keepGoingFlag, on a session's workspace, makes its Claude Code go back
// to work each time it stops, until it says it is done (tiny-notify's
// Stop hook decides; images/agent/notify.go). The hook removes it when it
// gives up.
const keepGoingFlag = "/workspace/.tiny/keep-going"

// KeepGoing says whether a running session's Claude goes back to work on
// its own when it stops.
func (s *Store) KeepGoing(ctx context.Context, pod string) (bool, error) {
	var out strings.Builder
	err := s.execStream(ctx, pod, agentContainer,
		[]string{"sh", "-c", `if [ -e "$1" ]; then echo on; else echo off; fi`, "sh", keepGoingFlag}, nil, &out, io.Discard)
	return strings.TrimSpace(out.String()) == "on", err
}

// SetKeepGoing switches keep going on or off for a running session. Only
// Claude Code honours it; its rounds count from the person's last message.
func (s *Store) SetKeepGoing(ctx context.Context, pod string, on bool) error {
	script := `rm -f "$1"`
	if on {
		script = `mkdir -p "$(dirname "$1")" && : > "$1"`
	}
	return s.execStream(ctx, pod, agentContainer, []string{"sh", "-c", script, "sh", keepGoingFlag}, nil, io.Discard, io.Discard)
}
