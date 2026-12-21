/*
tiny mcp keeps the MCP servers every new helper starts with: the
greenhouse's, or with --channel one channel's (a project in the app).
*/
package cli

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/sessions"
)

func newMCPCmd() *cobra.Command {
	var channel string
	cmd := &cobra.Command{
		Use:   "mcp [add NAME URL | add NAME -- COMMAND [ARGS...] | rm NAME]",
		Short: "MCP servers every new helper starts with",
		Long: "Lists, adds or removes the MCP servers every new session in the namespace\n" +
			"starts with, next to its own; with --channel, those of one channel. A session's\n" +
			"own server of the same name wins, and `tiny new --mcp-skip NAME` leaves one out.\n" +
			"Sessions already running keep the servers they started with. A channel lists\n" +
			"servers by address only: a command would run in every helper made there.\n\n" +
			"An HTTP server's host must be on the egress allow-list when it's on\n" +
			"(tiny egress allow HOST). Keep tokens and passwords out of URLs and arguments:\n" +
			"every session in the namespace can read them.",
		Example: "  tiny mcp\n" +
			"  tiny mcp add linear https://mcp.linear.app/mcp\n" +
			"  tiny mcp add pw -- npx @playwright/mcp --headless\n" +
			"  tiny mcp --channel website add figma https://mcp.figma.com/mcp\n" +
			"  tiny mcp rm linear",
		RunE: func(cmd *cobra.Command, args []string) error {
			store, ctx, cancel, err := modelAuthStore(cmd)
			if err != nil {
				return err
			}
			defer cancel()
			list, err := mcpList(ctx, store, channel)
			if err != nil {
				return err
			}
			where := "this greenhouse"
			if channel != "" {
				where = "#" + channel
			}
			dash := cmd.ArgsLenAtDash()
			switch {
			case len(args) == 0:
				if len(list) == 0 {
					fmt.Printf("  no MCP servers for every helper in %s\n", where)
				}
				for _, m := range list {
					if m.URL != "" {
						fmt.Printf("  %s  %s\n", m.Name, m.URL)
					} else {
						fmt.Printf("  %s  %s\n", m.Name, strings.Join(append([]string{m.Command}, m.Args...), " "))
					}
				}
				return nil
			case args[0] == wordAdd && len(args) == 3 && dash < 0:
				if err := mcpSave(ctx, store, channel, where, upsert(list, agentsv1.MCPServer{Name: args[1], URL: args[2]}), "added "+args[1]); err != nil {
					return err
				}
				return allowMCPHost(ctx, store, args[2])
			case args[0] == wordAdd && dash == 2 && len(args) > 2:
				m := agentsv1.MCPServer{Name: args[1], Command: args[2], Args: args[3:]}
				return mcpSave(ctx, store, channel, where, upsert(list, m), "added "+args[1])
			case args[0] == "rm" && len(args) == 2:
				i := slices.IndexFunc(list, func(m agentsv1.MCPServer) bool { return m.Name == args[1] })
				if i < 0 {
					return fmt.Errorf("%s has no MCP server called %s", where, args[1])
				}
				return mcpSave(ctx, store, channel, where, slices.Delete(list, i, i+1), "removed "+args[1])
			}
			return fmt.Errorf("say add NAME URL, add NAME -- COMMAND [ARGS...], or rm NAME")
		},
	}
	cmd.Flags().StringVar(&channel, "channel", "", "a channel's servers instead of the greenhouse's")
	return cmd
}

// allowMCPHost puts a server's site on the egress allow-list, as the app
// does: helpers couldn't reach it otherwise, and a member's helper is
// refused a server whose site isn't allowed. Nothing to do without the
// allow-list.
func allowMCPHost(ctx context.Context, store *sessions.Store, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return nil
	}
	added, err := store.AllowHost(ctx, u.Hostname())
	switch {
	case errors.Is(err, sessions.ErrNoProxy):
		return nil
	case err != nil:
		return fmt.Errorf("allow %s for it: %w", u.Hostname(), err)
	case added:
		fmt.Printf("  ✓ %s allowed: helpers can reach it within a minute or two\n", u.Hostname())
	}
	return nil
}

func mcpList(ctx context.Context, store *sessions.Store, channel string) ([]agentsv1.MCPServer, error) {
	if channel == "" {
		return store.GreenhouseMCP(ctx)
	}
	chans, err := store.Channels(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range chans {
		if c.Name == channel {
			return c.Spec.MCPServers, nil
		}
	}
	return nil, fmt.Errorf("there's no channel #%s in this greenhouse", channel)
}

func upsert(list []agentsv1.MCPServer, m agentsv1.MCPServer) []agentsv1.MCPServer {
	if i := slices.IndexFunc(list, func(x agentsv1.MCPServer) bool { return x.Name == m.Name }); i >= 0 {
		list[i] = m
		return list
	}
	return append(list, m)
}

func mcpSave(ctx context.Context, store *sessions.Store, channel, where string, list []agentsv1.MCPServer, done string) error {
	var err error
	if channel == "" {
		err = store.SetGreenhouseMCP(ctx, list)
	} else {
		err = store.SetChannelMCP(ctx, channel, list)
	}
	if err != nil {
		return err
	}
	fmt.Printf("  ✓ %s: new helpers in %s start with it\n", done, where)
	fmt.Println("  helpers already running keep the servers they started with")
	return nil
}
