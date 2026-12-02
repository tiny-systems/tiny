/*
tiny idle-sleep sets how long a session waits for a message before its pod
scales itself to zero. The workspace and transcript stay; the next message
wakes it and the agent picks up where it stopped.
*/
package cli

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/spf13/cobra"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
)

const wordNever = "never"

// parseIdleSleep reads "30m", "2h", "off". Empty is the default (nil).
func parseIdleSleep(v string) (*int32, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	switch v {
	case "":
		return nil, nil
	case wordOff, wordNever, "0":
		return new(int32(0)), nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < time.Minute {
		return nil, fmt.Errorf("idle sleep wants a duration of a minute or more (30m, 2h) or off, got %q", v)
	}
	m := d.Minutes()
	if m > math.MaxInt32 {
		return nil, fmt.Errorf("idle sleep %q is too long", v)
	}
	return new(int32(math.Round(m))), nil
}

func describeIdleSleep(m *int32) string {
	switch {
	case m == nil:
		return "after " + minutesText(agentsv1.DefaultIdleSleepMinutes) + " of waiting (the default)"
	case *m == 0:
		return wordNever
	default:
		return "after " + minutesText(int(*m)) + " of waiting"
	}
}

// minutesText writes 90 as 1h30m, 120 as 2h, 30 as 30m.
func minutesText(m int) string {
	h, rest := m/60, m%60
	switch {
	case h == 0:
		return fmt.Sprintf("%dm", rest)
	case rest == 0:
		return fmt.Sprintf("%dh", h)
	default:
		return fmt.Sprintf("%dh%dm", h, rest)
	}
}

func newIdleSleepCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "idle-sleep <session> [30m|2h|off|default]",
		Short: "Set how long a session waits for a message before it sleeps",
		Long: "A session that has waited this long for a message scales its pod to zero:\n" +
			"it stops costing CPU and memory, and keeps its workspace and transcript.\n" +
			"The next message wakes it (the app, the phone, tiny say). Waking takes\n" +
			"about a minute, and anything the agent left running in the background\n" +
			"stops. A session with schedules, or with its terminal open, stays awake.\n\n" +
			"Without a value it shows the current setting. default goes back to 30m.",
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			k, err := sessionKube()
			if err != nil {
				return err
			}
			store := newStore(k)
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			if len(args) == 1 {
				se, err := store.Session(ctx, args[0])
				if err != nil {
					return err
				}
				fmt.Printf("  %s sleeps %s\n", args[0], describeIdleSleep(se.Spec.IdleSleepMinutes))
				return nil
			}
			var minutes *int32
			if strings.ToLower(args[1]) != "default" {
				if minutes, err = parseIdleSleep(args[1]); err != nil {
					return err
				}
			}
			if err := store.SetIdleSleep(ctx, args[0], minutes); err != nil {
				return err
			}
			fmt.Printf("  ✓ %s sleeps %s\n", args[0], describeIdleSleep(minutes))
			return nil
		},
	}
}
