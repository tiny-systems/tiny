package cli

import (
	"context"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/sessions"
)

func newRequestsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "requests",
		Short: "Requests between your sessions and other people's, and which wait for you",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			k, err := sessionKube()
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			views, err := newStore(k).Requests(ctx)
			if err != nil {
				return err
			}
			renderRequests(cmd.OutOrStdout(), views)
			return nil
		},
	}
}

func newRequestCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "request <name>",
		Short: "Show one request: its thread and the drafts waiting for you",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			k, err := sessionKube()
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
			defer cancel()
			v, err := newStore(k).Request(ctx, args[0])
			if err != nil {
				return err
			}
			renderRequest(cmd.OutOrStdout(), v)
			return nil
		},
	}
}

func party(p agentsv1.RequestParty) string {
	if p.Owner == "" {
		return oneLine(p.Session)
	}
	return oneLine(p.Owner) + "/" + oneLine(p.Session)
}

// Agents write these texts, so they must not reach the terminal as escape
// sequences. oneLine is for table cells and headings, multiLine keeps the
// line breaks of a message body.
func oneLine(s string) string { return scrub(s, false) }

func multiLine(s string) string { return scrub(s, true) }

func scrub(s string, keepNewlines bool) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' && keepNewlines:
			return r
		case r == '\n' || r == '\t':
			return ' '
		case unicode.IsControl(r):
			return -1
		}
		return r
	}, s)
}

// out writes best-effort: a closed pipe has no better answer than stopping.
func out(w io.Writer, format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }

func renderRequests(w io.Writer, views []sessions.RequestView) {
	if len(views) == 0 {
		out(w, "  no requests\n")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	out(tw, "  NAME\tTITLE\tFROM\tTO\tSTATE\tWAITS\n")
	for _, v := range views {
		waits := "-"
		if v.WaitsForMe {
			waits = "you"
		}
		out(tw, "  %s\t%s\t%s\t%s\t%s\t%s\n", oneLine(v.Name), oneLine(v.Title), party(v.From), party(v.To), oneLine(v.State), waits)
	}
	_ = tw.Flush()
}

func renderRequest(w io.Writer, v sessions.RequestView) {
	out(w, "  %s  %s\n", oneLine(v.Name), oneLine(v.Title))
	out(w, "  %s -> %s · %s", party(v.From), party(v.To), oneLine(v.State))
	if v.Resolution != "" {
		out(w, " (%s)", oneLine(v.Resolution))
	}
	out(w, "\n")
	if v.Plan != "" {
		out(w, "  plan: %s\n", multiLine(v.Plan))
	}
	if v.Delivered != "" {
		out(w, "  delivered: %s\n", oneLine(v.Delivered))
	}
	if v.HandledIn != "" {
		out(w, "  handled in: %s\n", oneLine(v.HandledIn))
	}
	for _, m := range v.Messages {
		out(w, "\n  [%s] %s · %s\n", m.At.Format("2006-01-02 15:04"), oneLine(string(m.Side)), oneLine(string(m.Intent)))
		out(w, "    %s\n", multiLine(m.Text))
		if m.Link != "" {
			out(w, "    link: %s\n", oneLine(m.Link))
		}
	}
	if len(v.Drafts) > 0 {
		out(w, "\n  waiting for you (answer with tiny answer):\n")
		for _, d := range v.Drafts {
			out(w, "    %s from %s: %s\n", oneLine(d.Intent), oneLine(d.Session), multiLine(d.Text))
		}
	}
}
