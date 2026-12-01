package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Plan is how much of a signed-in plan's usage limits are spent, as one
// helper's agent last heard from its provider: Claude Code through its
// status line, Codex from its own log. API keys have no such limits and
// write none.
type Plan struct {
	// Agent is "claude" or "codex".
	Agent string `json:"agent"`
	// At is when the reading was taken.
	At      time.Time    `json:"at"`
	Windows []PlanWindow `json:"windows"`
}

// PlanWindow is one limit: Minutes is its length (300 for the 5-hour
// window, 10080 for the week), Used the percentage spent.
type PlanWindow struct {
	Minutes  int       `json:"minutes"`
	Used     float64   `json:"used"`
	ResetsAt time.Time `json:"resetsAt,omitzero"`
}

// planFile is where a helper's tiny-notify keeps its Plan.
const planFile = "/workspace/.tiny/plan.json"

// ReadPlan reads the plan limits a running session's agent last saw;
// ok is false when it has seen none yet (or signs in with an API key).
func (c *Client) ReadPlan(ctx context.Context, pod string) (p Plan, ok bool, err error) {
	raw, err := c.ReadFile(ctx, pod, planFile, 64<<10)
	if err != nil {
		if strings.Contains(err.Error(), "No such file") {
			return Plan{}, false, nil
		}
		return Plan{}, false, err
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return Plan{}, false, errors.New("the helper's plan reading is unreadable")
	}
	return p, len(p.Windows) > 0, nil
}
