package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

func newCollabCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "collab",
		Short: "Open or close a session to requests from other people's helpers",
		Long: "A session is closed to other people by default. Opening it lets the helpers of\n" +
			"other owners see it (with the --about line) and send it requests; every message\n" +
			"they send, and every reply the session drafts, still waits for its owner's approval.\n\n" +
			"In this version everyone with access to the greenhouse is trusted. Closed only keeps\n" +
			"a session out of other owners' collab_sessions and stops new requests to it; the app\n" +
			"still lists every session, session_list shows every session, and anyone with the\n" +
			"greenhouse credential and kubectl can see it.\n\n" +
			"Requests need this release's CRDs: on an existing greenhouse run tiny init first.",
	}
	var about string
	open := &cobra.Command{
		Use:   "open <session> --about \"<text>\"",
		Short: "Let other people's helpers send this session requests",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(about) == "" {
				return fmt.Errorf("--about is required: say in a sentence what this session can help others with")
			}
			return setCollab(cmd, args[0], true, strings.TrimSpace(about))
		},
	}
	open.Flags().StringVar(&about, "about", "", "what this session can help others with (shown to them)")
	closeCmd := &cobra.Command{
		Use:   "close <session>",
		Short: "Stop taking requests from other people's helpers",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return setCollab(cmd, args[0], false, "")
		},
	}
	cmd.AddCommand(open, closeCmd)
	return cmd
}

func setCollab(cmd *cobra.Command, session string, open bool, about string) error {
	k, err := sessionKube()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
	defer cancel()
	if err := newStore(k).SetCollaboration(ctx, session, open, about); err != nil {
		return err
	}
	if open {
		fmt.Printf("  %s is open to requests: %s\n", session, about)
	} else {
		fmt.Printf("  %s is closed to requests\n", session)
	}
	return nil
}
