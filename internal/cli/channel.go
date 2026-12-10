package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/tiny-systems/tiny/internal/sessions"
)

// channelTarget reads a channel argument; "-" means no channel (a direct
// helper).
func channelTarget(s string) string {
	s = strings.TrimSpace(s)
	if s == "-" {
		return ""
	}
	return s
}

// withChannelStore runs fn against the current namespace's store.
func withChannelStore(cmd *cobra.Command, fn func(ctx context.Context, s *sessions.Store) error) error {
	k, err := sessionKube()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
	defer cancel()
	return fn(ctx, newStore(k))
}

func newChannelCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "channel",
		Short: "Group helpers into channels, each with a topic they start from",
		Long: "A channel is a group of helpers around one project, with a topic (what it's for,\n" +
			"the repo, conventions). A helper started in a channel (tiny new --channel) starts\n" +
			"from its topic. Each helper has one home channel; one without is a direct helper.",
	}
	var title, topic string
	newCmd := &cobra.Command{
		Use:   "new <name>",
		Short: "Add a channel (lowercase letters, digits and dashes, at most 40)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return withChannelStore(cmd, func(ctx context.Context, s *sessions.Store) error {
				if err := s.CreateChannel(ctx, args[0], title, topic); err != nil {
					return err
				}
				fmt.Printf("  #%s added\n", args[0])
				return nil
			})
		},
	}
	newCmd.Flags().StringVar(&title, "title", "", "the channel's name for people")
	newCmd.Flags().StringVar(&topic, "topic", "", "what the channel is for; every helper started in it reads this first")
	list := &cobra.Command{
		Use:   wordList,
		Short: "List channels",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return withChannelStore(cmd, func(ctx context.Context, s *sessions.Store) error {
				chans, err := s.Channels(ctx)
				if err != nil {
					return err
				}
				if len(chans) == 0 {
					fmt.Println("  no channels yet: tiny channel new <name>")
				}
				for _, c := range chans {
					line := "  #" + c.Name
					if c.Spec.Title != "" {
						line += "  " + c.Spec.Title
					}
					if c.Spec.Archived {
						line += "  (archived)"
					}
					fmt.Println(line)
				}
				return nil
			})
		},
	}
	topicCmd := &cobra.Command{
		Use:   "topic <name> <text>",
		Short: "Set a channel's topic",
		Args:  cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return withChannelStore(cmd, func(ctx context.Context, s *sessions.Store) error {
				t := strings.Join(args[1:], " ")
				if err := s.UpdateChannel(ctx, args[0], nil, &t); err != nil {
					return err
				}
				fmt.Printf("  #%s topic set; helpers started from now on read it\n", args[0])
				return nil
			})
		},
	}
	archive := func(use string, archived bool) *cobra.Command {
		return &cobra.Command{
			Use:   use + " <name>",
			Short: map[bool]string{true: "Archive a channel (nothing is deleted)", false: "Bring an archived channel back"}[archived],
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return withChannelStore(cmd, func(ctx context.Context, s *sessions.Store) error {
					if err := s.ArchiveChannel(ctx, args[0], archived); err != nil {
						return err
					}
					fmt.Printf("  #%s %sd\n", args[0], use)
					return nil
				})
			},
		}
	}
	move := &cobra.Command{
		Use:   "move <helper> <channel|->",
		Short: "Make a channel a helper's home; - makes it a direct helper (its pod keeps running)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return withChannelStore(cmd, func(ctx context.Context, s *sessions.Store) error {
				to := channelTarget(args[1])
				if err := s.MoveToChannel(ctx, args[0], to); err != nil {
					return err
				}
				if to == "" {
					fmt.Printf("  %s is a direct helper now\n", args[0])
				} else {
					fmt.Printf("  %s moved to #%s\n", args[0], to)
				}
				return nil
			})
		},
	}
	cmd.AddCommand(list, newCmd, topicCmd, archive("archive", true), archive("unarchive", false), move)
	return cmd
}
