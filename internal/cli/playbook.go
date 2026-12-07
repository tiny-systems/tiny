package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/playbook"
	"github.com/tiny-systems/tiny/internal/sessions"
)

// newPlaybookCmd is tiny playbook: saved ways for several assistants (and
// teammates) to decide one thing together, counted by code.
func newPlaybookCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "playbook",
		Short: "Run saved playbooks: review panels, disputes, councils",
		Long: "A playbook starts several assistants (and optional teammate seats) on one\n" +
			"question or pull request; each votes independently and tiny counts the votes\n" +
			"by quorum. The built-in playbooks ship with tiny; a team keeps its own in the\n" +
			"tiny-playbooks ConfigMap of its namespace.",
	}
	cmd.AddCommand(newPlaybookListCmd(), newPlaybookShowCmd(), newPlaybookRunCmd(),
		newPlaybookStatusCmd(), newPlaybookCleanCmd())
	return cmd
}

func playbookStore(cmd *cobra.Command, timeout time.Duration) (*sessions.Store, context.Context, context.CancelFunc, error) {
	k, err := sessionKube()
	if err != nil {
		return nil, nil, nil, err
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
	return newStore(k), ctx, cancel, nil
}

func newPlaybookListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the playbooks this greenhouse can run",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			store, ctx, cancel, err := playbookStore(cmd, 30*time.Second)
			if err != nil {
				return err
			}
			defer cancel()
			team, err := store.TeamPlaybooks(ctx)
			if err != nil {
				return err
			}
			printLibrary(os.Stdout, playbook.Library(team))
			return nil
		},
	}
}

func printLibrary(w io.Writer, entries []playbook.Entry) {
	for _, e := range entries {
		where := "built in"
		if e.Team {
			where = "team"
		}
		if e.Err != nil {
			_, _ = fmt.Fprintf(w, "  %s %s %s\n    %s\n", styleWarn.Render("!"), styleTitle.Render(e.Name),
				styleSubtle.Render(where), "can't be used: "+e.Err.Error())
			continue
		}
		_, _ = fmt.Fprintf(w, "  %s %s\n    %s\n", styleTitle.Render(e.Name), styleSubtle.Render(where+" · "+e.Playbook.Title),
			e.Playbook.Description)
	}
}

func newPlaybookShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show <playbook>",
		Short: "Print a playbook's source",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			store, ctx, cancel, err := playbookStore(cmd, 30*time.Second)
			if err != nil {
				return err
			}
			defer cancel()
			team, err := store.TeamPlaybooks(ctx)
			if err != nil {
				return err
			}
			_, src, err := playbook.Find(team, args[0])
			if err != nil {
				return err
			}
			_, err = os.Stdout.Write(src)
			return err
		},
	}
}

func parseFor(s string) []string {
	var out []string
	for f := range strings.SplitSeq(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

func newPlaybookRunCmd() *cobra.Command {
	var seats, quorum int
	var forList string
	cmd := &cobra.Command{
		Use:   "run <playbook> <input>",
		Short: "Start a playbook run on a PR (owner/repo#123) or a question",
		Long: "Checks the run fits the greenhouse, shows the seats, the time limit and the\n" +
			"memory it takes, and starts it after you confirm. A PR is fetched with your\n" +
			"own git access and shipped into each seat; no helper holds a GitHub token.",
		Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			store, ctx, cancel, err := playbookStore(cmd, 20*time.Minute)
			if err != nil {
				return err
			}
			defer cancel()
			input := strings.Join(args[1:], " ")
			plan, err := store.PlanRun(ctx, sessions.RunOpts{Playbook: args[0], Input: input,
				Options: playbook.Options{Seats: seats, Quorum: quorum, For: parseFor(forList)}})
			if err != nil {
				return err
			}
			fmt.Printf("  %s\n", plan.Summary)
			if !flagYes && !yesNo(os.Stdin, os.Stdout, "start it?") {
				return fmt.Errorf("not started")
			}
			fmt.Println("  ◌ starting the lead and its seats (a PR is fetched and shipped first)")
			lead, err := store.StartRun(ctx, plan, input)
			if err != nil {
				return err
			}
			fmt.Printf("  ✓ run %s started\n  follow it:  tiny playbook status %s\n", lead, lead)
			return nil
		},
	}
	cmd.Flags().IntVar(&seats, "seats", 0, "agent seats (default: the playbook's)")
	cmd.Flags().IntVar(&quorum, "quorum", 0, "votes the winning option needs (default: the playbook's)")
	cmd.Flags().StringVar(&forList, "for", "", "who may take the teammate seats: usernames or group:<name>, comma-separated")
	return cmd
}

func newPlaybookStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status [run]",
		Short: "Show a run's votes, counted from the seats (default: the newest run)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			store, ctx, cancel, err := playbookStore(cmd, 30*time.Second)
			if err != nil {
				return err
			}
			defer cancel()
			lead := ""
			if len(args) == 1 {
				lead = args[0]
			} else {
				runs, err := store.Runs(ctx)
				if err != nil {
					return err
				}
				if len(runs) == 0 {
					fmt.Println("  no playbook runs here; start one with tiny playbook run")
					return nil
				}
				lead = runs[0].Name
			}
			t, se, err := store.RunTally(ctx, lead)
			if err != nil {
				return err
			}
			printTally(os.Stdout, lead, se.Spec.Playbook.Name, t, se.Status.Run)
			return nil
		},
	}
}

func newPlaybookCleanCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "clean",
		Short: "Delete the seats and teammate questions of finished runs",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			store, ctx, cancel, err := playbookStore(cmd, 2*time.Minute)
			if err != nil {
				return err
			}
			defer cancel()
			gone, err := store.CleanRuns(ctx, time.Now())
			for _, g := range gone {
				fmt.Println("  ✓ deleted", g)
			}
			if err == nil && len(gone) == 0 {
				fmt.Println("  nothing to clean")
			}
			return err
		},
	}
}

func printTally(w io.Writer, lead, name string, t playbook.Tally, run *agentsv1.RunState) {
	_, _ = fmt.Fprintf(w, "  %s %s\n", styleTitle.Render(lead), styleSubtle.Render(name))
	for _, r := range t.Seats {
		who := playbook.DisplayName(r.Agent + modelPart(r.Model))
		if r.Human {
			who = "teammate"
			if r.By != "" {
				who += " " + r.By
			}
		}
		line := fmt.Sprintf("    %-14s %-16s %s", r.State, who, r.Decision)
		if r.State == playbook.Voted && !r.Human {
			line += fmt.Sprintf(" (confidence %d, %d findings)", r.Confidence, len(r.Findings))
		}
		_, _ = fmt.Fprintln(w, strings.TrimRight(line, " "))
	}
	verdict := "open"
	switch {
	case t.Decided:
		verdict = "decided: " + t.Decision
	case !t.Open:
		verdict = "no decision"
	}
	_, _ = fmt.Fprintf(w, "  votes %v · quorum %d · %s\n", t.Votes, t.Quorum, verdict)
	if run != nil && run.Summary != "" {
		_, _ = fmt.Fprintf(w, "  lead's summary: %s\n", run.Summary)
	}
}

func modelPart(m string) string {
	if m == "" {
		return ""
	}
	return ":" + m
}
