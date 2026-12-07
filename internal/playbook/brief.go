package playbook

import (
	"fmt"
	"strings"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
)

// Slot is one agent seat a playbook asks for.
type Slot struct {
	Role, Pick string
	Weight     int
}

// AgentSlots lists the agent seats in order, cycling each group's picks.
func (p *Playbook) AgentSlots() []Slot {
	var out []Slot
	for _, g := range p.Seats {
		if g.Human {
			continue
		}
		for i := 0; i < g.Count; i++ {
			out = append(out, Slot{Role: g.Role, Pick: g.Pick[i%len(g.Pick)], Weight: g.Weight})
		}
	}
	return out
}

// DisplayName turns "claude:opus" into "Claude Opus".
func DisplayName(pick string) string {
	agent, model := SplitPick(pick)
	out := titleWord(agent)
	if model != "" {
		out += " " + titleWord(model)
	}
	return out
}

func titleWord(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// InputLine names what a run is about, for briefs and cards.
func InputLine(kind, input string) string {
	if kind == InputPR {
		return "PR " + input
	}
	in := strings.Join(strings.Fields(input), " ")
	if len(in) > 120 {
		in = strings.ToValidUTF8(in[:120], "") + "…"
	}
	return fmt.Sprintf("%q", in)
}

func prLines(kind, input, base string, number int) string {
	if kind != InputPR {
		return ""
	}
	return fmt.Sprintf("\nThe code of %s is in /workspace/repo: the PR head is checked out on branch tiny-pr-%d, "+
		"and its base is origin/%s. Review the change with `git diff origin/%s...HEAD`.\n", InputLine(kind, input), number, base, base)
}

// SeatBrief is a seat's task: the playbook's instructions plus the frame
// tiny enforces.
func SeatBrief(p *Playbook, run agentsv1.PlaybookRun, seat agentsv1.RunSeat, lead, base string, prNumber int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are a %s in a %s run (playbook %s) about %s. Other assistants answer the same question "+
		"independently; code counts the votes.\n", seat.Role, p.Title, p.Name, InputLine(p.Input, run.Input))
	if p.Input == InputText {
		fmt.Fprintf(&b, "\nThe question:\n%s\n", run.Input)
	}
	b.WriteString(prLines(p.Input, run.Input, base, prNumber))
	fmt.Fprintf(&b, "\nInstructions from the playbook:\n%s\n", p.Body)
	fmt.Fprintf(&b, "\nWhen you have decided, call submit_verdict once with decision one of: %s; a confidence from 0 to 100",
		strings.Join(p.Verdict.Options, ", "))
	if p.Verdict.Findings {
		b.WriteString("; and your findings (file, line, problem)")
	}
	fmt.Fprintf(&b, ". Your lead is session %s; it may send you the other side's points once, and you may then submit a "+
		"revised verdict, which replaces the first. Don't change, commit or push anything: nothing you change leaves this "+
		"workspace. The run stops %d minutes after it started.\n", lead, run.MaxMinutes)
	return b.String()
}

// LeadBrief is the lead's task.
func LeadBrief(p *Playbook, run agentsv1.PlaybookRun, base string, prNumber int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You lead a %s run (playbook %s) about %s. The seats were started with their briefs and vote with "+
		"submit_verdict; code counts the votes. A decision needs %d votes for one option; anything else, including a "+
		"tie, is no decision.\n", p.Title, p.Name, InputLine(p.Input, run.Input), run.Quorum)
	if p.Input == InputText {
		fmt.Fprintf(&b, "\nThe question:\n%s\n", run.Input)
	}
	b.WriteString(prLines(p.Input, run.Input, base, prNumber))
	fmt.Fprintf(&b, "\nInstructions from the playbook:\n%s\n", p.Body)
	b.WriteString("\nHow to run it:\n- Call run_status to see the seats, their votes and whether quorum is met; call it " +
		"again to wait for more votes.\n")
	switch p.Rounds() {
	case 0:
	default:
		b.WriteString("- Rebuttal: when the votes split (or always, if the playbook says so), send each agent seat the " +
			"opposing findings once with session_send, then wait for revised verdicts with run_status.\n")
	}
	b.WriteString("- If you need more opinions, ask with playbook_add_seats; the operator approves it. Never start " +
		"sessions yourself.\n- Finish with run_finish and a short summary: what the seats agree on and where they differ. " +
		"Don't pick a side the votes didn't pick.\n")
	switch p.Ending {
	case EndingComment:
		b.WriteString("- Pass the PR comment you propose to run_finish; the operator posts it after approving.\n")
	case EndingAct:
		b.WriteString("- After finishing, make the fixes the decision calls for in your own workspace; the operator " +
			"sends your branch the usual way.\n")
	}
	fmt.Fprintf(&b, "The run stops %d minutes after it started.\n", run.MaxMinutes)
	return b.String()
}

// Describe is the approval line for a run, without the greenhouse's
// numbers: "Run review-panel on PR o/r#212: 4 agents (Claude Opus, …) and
// 1 teammate seat, up to 150 minutes".
func Describe(p *Playbook, input string) string {
	slots := p.AgentSlots()
	names := make([]string, len(slots))
	for i, sl := range slots {
		names[i] = DisplayName(sl.Pick)
	}
	out := fmt.Sprintf("Run %s on %s: %d agents (%s)", p.Name, InputLine(p.Input, input), len(slots), strings.Join(names, ", "))
	switch humans := p.TotalSeats() - len(slots); humans {
	case 0:
	case 1:
		out += " and 1 teammate seat" + forLine(p)
	default:
		out += fmt.Sprintf(" and %d teammate seats", humans) + forLine(p)
	}
	return out + fmt.Sprintf(", quorum %d, up to %d minutes", p.Decide.Quorum, p.Budget.MaxMinutes)
}

func forLine(p *Playbook) string {
	var who []string
	for _, g := range p.Seats {
		if g.Human {
			who = append(who, g.For...)
		}
	}
	if len(who) == 0 {
		return " for anyone with access"
	}
	return " for " + strings.Join(who, ", ")
}
