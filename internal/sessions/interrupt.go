package sessions

import (
	"context"
	"fmt"
	"strings"
)

// Interrupt stops what the agent is doing, the way pressing Esc at its
// prompt does: Claude Code, Codex and Gemini CLI all end the current step and wait.
// The conversation is kept. It runs tmux send-keys in the agent
// container with the caller's own access; nothing the session controls
// reaches the shell.
func (s *Store) Interrupt(ctx context.Context, pod string) error {
	if pod == "" {
		return fmt.Errorf("the session has no running pod")
	}
	var stderr strings.Builder
	err := s.execStream(ctx, pod, agentContainer, []string{"sh", "-c",
		`exec "$([ -x /tiny/bin/tmux ] && echo /tiny/bin/tmux || echo tmux)" send-keys -t main Escape`}, nil, nil, &stderr)
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return fmt.Errorf("stop the agent: %s", msg)
		}
		return fmt.Errorf("stop the agent: %w", err)
	}
	return nil
}
