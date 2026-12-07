package playbook

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	"sigs.k8s.io/yaml"
)

// Playbook is a saved way of working together: who takes part, in which
// steps, by what rule a decision is made, how the run ends, what it may cost.
type Playbook struct {
	Name        string
	Title       string
	Description string
	Input       string // pr | text | repo
	Lead        LeadSpec
	Seats       []SeatGroup
	Steps       []Step
	Verdict     VerdictSpec
	Decide      DecideSpec
	Ending      string // advice | comment | act
	Budget      Budget
	Body        string
}

// LeadSpec is the lead helper's assistant.
type LeadSpec struct{ Agent, Model string }

// SeatGroup is one or more seats with the same role.
type SeatGroup struct {
	Role     string
	Count    int
	Pick     []string // agent or agent:model, one per seat, cycling
	Human    bool
	For      []string
	Deadline time.Duration
	Weight   int
}

// Step is one stage of a run.
type Step struct {
	Independent bool
	Rebuttal    string // "", if-split, always
}

// VerdictSpec is the shape every vote takes.
type VerdictSpec struct {
	Options  []string
	Findings bool
}

// DecideSpec is the deciding rule.
type DecideSpec struct{ Quorum int }

// Budget caps a run.
type Budget struct {
	MaxMinutes int
	SeatMemory string
}

// Options are what the starter may change per run.
type Options struct {
	Seats  int // agent seats; 0 keeps the playbook's
	Quorum int // 0 keeps the playbook's
	For    []string
}

type rawPlaybook struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Input       string `json:"input"`
	Lead        struct {
		Agent string `json:"agent"`
		Model string `json:"model"`
	} `json:"lead"`
	Seats []struct {
		Role     string   `json:"role"`
		Count    int      `json:"count"`
		Pick     []string `json:"pick"`
		Human    bool     `json:"human"`
		For      []string `json:"for"`
		Deadline string   `json:"deadline"`
		Weight   int      `json:"weight"`
	} `json:"seats"`
	Steps   []any `json:"steps"`
	Verdict struct {
		Options  []string `json:"options"`
		Findings bool     `json:"findings"`
	} `json:"verdict"`
	Decide struct {
		Quorum int `json:"quorum"`
	} `json:"decide"`
	Ending string `json:"ending"`
	Budget struct {
		MaxMinutes int    `json:"max_minutes"`
		SeatMemory string `json:"seat_memory"`
	} `json:"budget"`
}

// Parse reads a playbook file: YAML, a line of three dashes, a Markdown body.
func Parse(src []byte) (*Playbook, error) {
	head, body := src, []byte{}
	if i := bytes.Index(src, []byte("\n---\n")); i >= 0 {
		head, body = src[:i+1], src[i+5:]
	} else if bytes.HasSuffix(bytes.TrimRight(src, "\n"), []byte("\n---")) {
		head = bytes.TrimSuffix(bytes.TrimRight(src, "\n"), []byte("---"))
	}
	var r rawPlaybook
	if err := yaml.UnmarshalStrict(head, &r); err != nil {
		return nil, fmt.Errorf("playbook isn't valid YAML: %w", err)
	}
	p := &Playbook{
		Name: r.Name, Title: r.Title, Description: r.Description, Input: r.Input,
		Lead:    LeadSpec{Agent: r.Lead.Agent, Model: r.Lead.Model},
		Verdict: VerdictSpec{Options: r.Verdict.Options, Findings: r.Verdict.Findings},
		Decide:  DecideSpec{Quorum: r.Decide.Quorum},
		Ending:  r.Ending,
		Budget:  Budget{MaxMinutes: r.Budget.MaxMinutes, SeatMemory: r.Budget.SeatMemory},
		Body:    strings.TrimSpace(string(body)),
	}
	if p.Budget.MaxMinutes == 0 {
		p.Budget.MaxMinutes = 60
	}
	if p.Budget.SeatMemory == "" {
		p.Budget.SeatMemory = "1Gi"
	}
	if p.Ending == "" {
		p.Ending = EndingAdvice
	}
	for _, s := range r.Seats {
		g := SeatGroup{Role: s.Role, Count: s.Count, Pick: s.Pick, Human: s.Human, For: s.For, Weight: s.Weight}
		if g.Weight == 0 {
			g.Weight = 1
		}
		if s.Deadline != "" {
			d, err := time.ParseDuration(s.Deadline)
			if err != nil {
				return nil, fmt.Errorf("seats: deadline %q isn't a duration like 2h or 30m", s.Deadline)
			}
			g.Deadline = d
		}
		p.Seats = append(p.Seats, g)
	}
	for _, st := range r.Steps {
		switch v := st.(type) {
		case string:
			if v != "independent" {
				return nil, fmt.Errorf("steps: unknown step %q (independent, or rebuttal: if-split|always)", v)
			}
			p.Steps = append(p.Steps, Step{Independent: true})
		case map[string]any:
			reb, ok := v["rebuttal"].(string)
			if !ok || len(v) != 1 {
				return nil, fmt.Errorf("steps: unknown step %v (independent, or rebuttal: if-split|always)", v)
			}
			p.Steps = append(p.Steps, Step{Rebuttal: reb})
		default:
			return nil, fmt.Errorf("steps: unknown step %v", st)
		}
	}
	return p, nil
}

var (
	nameRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	modelRe    = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	agentNames = []string{"claude", "codex", "gemini"}
	forRe      = regexp.MustCompile(`^(group:)?[A-Za-z0-9@._:-]{1,253}$`)
	roleRe     = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
	optionRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9 _-]{0,63}$`)
)

// SplitPick turns "claude:opus" into ("claude", "opus").
func SplitPick(pick string) (agent, model string) {
	agent, model, _ = strings.Cut(pick, ":")
	return agent, model
}

func validPick(pick string) bool {
	agent, model := SplitPick(pick)
	if !slices.Contains(agentNames, agent) {
		return false
	}
	return !strings.Contains(pick, ":") || modelRe.MatchString(model)
}

// Validate checks a playbook; each error names the field at fault.
func (p *Playbook) Validate() error {
	switch {
	case !nameRe.MatchString(p.Name):
		return fmt.Errorf("name %q: use lowercase letters, digits and dashes, at most 40", p.Name)
	case !slices.Contains([]string{InputPR, InputText, InputRepo}, p.Input):
		return fmt.Errorf("input %q: use pr, text or repo", p.Input)
	case !slices.Contains([]string{EndingAdvice, EndingComment, EndingAct}, p.Ending):
		return fmt.Errorf("ending %q: use advice, comment or act", p.Ending)
	case !validPick(p.Lead.Agent + modelSuffix(p.Lead.Model)):
		return fmt.Errorf("lead.agent %q: use claude, codex or gemini", p.Lead.Agent)
	case p.Budget.MaxMinutes < 1 || p.Budget.MaxMinutes > 1440:
		return fmt.Errorf("budget.max_minutes %d: between 1 and 1440", p.Budget.MaxMinutes)
	}
	if _, err := resource.ParseQuantity(p.Budget.SeatMemory); err != nil {
		return fmt.Errorf("budget.seat_memory %q isn't a memory size like 1Gi", p.Budget.SeatMemory)
	}
	if n := len(p.Verdict.Options); n < 2 || n > 6 {
		return fmt.Errorf("verdict.options: give 2 to 6 options, got %d", n)
	}
	for i, o := range p.Verdict.Options {
		if !optionRe.MatchString(o) || slices.Index(p.Verdict.Options, o) != i {
			return fmt.Errorf("verdict.options: %q must be lowercase, at most 64 characters, and unique", o)
		}
	}
	for _, s := range p.Steps {
		if !s.Independent && !slices.Contains([]string{"if-split", "always"}, s.Rebuttal) {
			return fmt.Errorf("steps: rebuttal %q: use if-split or always", s.Rebuttal)
		}
	}
	if err := p.validateSeats(); err != nil {
		return err
	}
	if n := p.TotalSeats(); n > MaxSeats {
		return fmt.Errorf("seats: %d seats, the most a run can have is %d", n, MaxSeats)
	}
	if w := p.TotalWeight(); p.Decide.Quorum < 1 || p.Decide.Quorum > w {
		return fmt.Errorf("decide.quorum %d: between 1 and the seats' total weight (%d)", p.Decide.Quorum, w)
	}
	return nil
}

func (p *Playbook) validateSeats() error {
	if len(p.Seats) == 0 {
		return fmt.Errorf("seats: a playbook needs at least one seat")
	}
	for _, g := range p.Seats {
		if !roleRe.MatchString(g.Role) {
			return fmt.Errorf("seats: role %q: lowercase letters, digits and dashes", g.Role)
		}
		if g.Count < 1 || g.Count > MaxSeats {
			return fmt.Errorf("seats: role %s count %d: between 1 and %d", g.Role, g.Count, MaxSeats)
		}
		if g.Weight < 1 || g.Weight > 10 {
			return fmt.Errorf("seats: role %s weight %d: between 1 and 10", g.Role, g.Weight)
		}
		if g.Human {
			if g.Deadline > time.Duration(p.Budget.MaxMinutes)*time.Minute {
				return fmt.Errorf("seats: a teammate's deadline (%s) can't be longer than the run's max_minutes (%d)", g.Deadline, p.Budget.MaxMinutes)
			}
			for _, f := range g.For {
				if !forRe.MatchString(f) {
					return fmt.Errorf("seats: for %q isn't a username or group:<name>", f)
				}
			}
			continue
		}
		if len(g.Pick) == 0 {
			return fmt.Errorf("seats: role %s needs a pick list of agents", g.Role)
		}
		for _, pk := range g.Pick {
			if !validPick(pk) {
				return fmt.Errorf("seats: pick %q: use claude, codex or gemini, optionally :model", pk)
			}
		}
	}
	return nil
}

func modelSuffix(m string) string {
	if m == "" {
		return ""
	}
	return ":" + m
}

// TotalSeats counts agent and human seats.
func (p *Playbook) TotalSeats() int {
	n := 0
	for _, g := range p.Seats {
		n += g.Count
	}
	return n
}

// TotalWeight sums every seat's votes.
func (p *Playbook) TotalWeight() int {
	n := 0
	for _, g := range p.Seats {
		n += g.Count * g.Weight
	}
	return n
}

// AgentSeats counts agent seats.
func (p *Playbook) AgentSeats() int {
	n := 0
	for _, g := range p.Seats {
		if !g.Human {
			n += g.Count
		}
	}
	return n
}

// AgentPicks lists every agent seat's pick in order, cycling each group's list.
func (p *Playbook) AgentPicks() []string {
	var out []string
	for _, g := range p.Seats {
		if g.Human {
			continue
		}
		for i := 0; i < g.Count; i++ {
			out = append(out, g.Pick[i%len(g.Pick)])
		}
	}
	return out
}

// Rounds is how many rebuttal rounds the playbook has.
func (p *Playbook) Rounds() int {
	for _, s := range p.Steps {
		if s.Rebuttal != "" {
			return 1
		}
	}
	return 0
}

// Apply returns a copy with the starter's overrides, validated.
func (p *Playbook) Apply(o Options) (*Playbook, error) {
	q := *p
	q.Seats = make([]SeatGroup, len(p.Seats))
	copy(q.Seats, p.Seats)
	if o.Seats > MaxSeats || o.Seats < 0 || o.Quorum < 0 || o.Quorum > 10*MaxSeats {
		return nil, fmt.Errorf("seats: a run has at most %d seats and a quorum of at most their weight", MaxSeats)
	}
	if o.Seats > 0 {
		cur := q.AgentSeats()
		if o.Seats > cur { // the first agent group grows
			for i := range q.Seats {
				if !q.Seats[i].Human {
					q.Seats[i].Count += o.Seats - cur
					break
				}
			}
		}
		// Shrink from the last agent group back; every role keeps a seat.
		for i := len(q.Seats) - 1; i >= 0 && o.Seats < cur; i-- {
			if q.Seats[i].Human {
				continue
			}
			take := min(cur-o.Seats, q.Seats[i].Count-1)
			q.Seats[i].Count -= take
			cur -= take
		}
		if o.Seats < cur {
			return nil, fmt.Errorf("seats: can't go down to %d agent seats; each role keeps at least one", o.Seats)
		}
	}
	if o.Quorum > 0 {
		q.Decide.Quorum = o.Quorum
	}
	if len(o.For) > 0 {
		for i := range q.Seats {
			if q.Seats[i].Human {
				q.Seats[i].For = slices.Clone(o.For)
			}
		}
	}
	if err := q.Validate(); err != nil {
		return nil, err
	}
	return &q, nil
}
