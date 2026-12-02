package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

func newRenameCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "rename <session> [name]",
		Short: "Give a session your own name; without a name, show the agent's again",
		Long: "Give a session your own name, shown in the app and `tiny` instead of the\n" +
			"name the agent gave its conversation (Claude Code's generated title, or the\n" +
			"one set with /rename). Leave the name out to remove yours.",
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			k, err := sessionKube()
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			name := strings.Join(args[1:], " ")
			if err := newStore(k).Rename(ctx, args[0], name); err != nil {
				return err
			}
			if strings.TrimSpace(name) == "" {
				fmt.Printf("  %s goes by the agent's name for it again\n", args[0])
			} else {
				fmt.Printf("  %s is now %q\n", args[0], strings.Join(strings.Fields(name), " "))
			}
			return nil
		},
	}
}
