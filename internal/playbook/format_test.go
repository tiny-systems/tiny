package playbook

import (
	"strings"
	"testing"
	"time"
)

func mustFind(t *testing.T, name string) *Playbook {
	t.Helper()
	p, _, err := Find(nil, name)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParseReviewPanel(t *testing.T) {
	p := mustFind(t, "review-panel")
	if p.Name != "review-panel" || p.Input != "pr" || p.Ending != "advice" {
		t.Fatalf("got %+v", p)
	}
	if n := p.TotalSeats(); n != 5 {
		t.Errorf("seats = %d, want 5", n)
	}
	if p.Decide.Quorum != 3 || p.Rounds() != 1 {
		t.Errorf("quorum %d rounds %d", p.Decide.Quorum, p.Rounds())
	}
	if strings.TrimSpace(p.Body) == "" {
		t.Error("empty body")
	}
	if p.Budget.MaxMinutes != 150 || p.Budget.SeatMemory != "1Gi" {
		t.Errorf("budget %+v", p.Budget)
	}
	var human *SeatGroup
	for i := range p.Seats {
		if p.Seats[i].Human {
			human = &p.Seats[i]
		}
	}
	if human == nil || human.Deadline != 2*time.Hour {
		t.Errorf("human seat %+v", human)
	}
}

const base = `name: t
title: T
input: text
lead:
  agent: claude
seats:
  - role: member
    count: 2
    pick: [claude, codex]
steps:
  - independent
verdict:
  options: [yes, no]
decide:
  quorum: 2
ending: advice
budget:
  max_minutes: 30
---
Body.
`

func TestValidateRejects(t *testing.T) {
	cases := map[string]struct{ from, to, field string }{
		"unknown agent":     {"pick: [claude, codex]", "pick: [claude, cursor]", "pick"},
		"quorum too high":   {"quorum: 2", "quorum: 3", "quorum"},
		"long deadline":     {"    pick: [claude, codex]\n", "    pick: [claude, codex]\n  - role: human\n    human: true\n    count: 1\n    deadline: 2h\n", "deadline"},
		"too many seats":    {"count: 2", "count: 13", "seats"},
		"one option":        {"options: [yes, no]", "options: [yes]", "options"},
		"bad name":          {"name: t", "name: Review Panel", "name"},
		"bad ending":        {"ending: advice", "ending: merge", "ending"},
		"overflowing count": {"    pick: [claude, codex]\n", "    pick: [claude, codex]\n  - role: more\n    count: 9223372036854775807\n    pick: [gemini]\n", "seats: role more"},
		"bad pick model":    {"pick: [claude, codex]", "pick: [claude, \"codex:\"]", "pick"},
	}
	for name, c := range cases {
		src := strings.Replace(base, c.from, c.to, 1)
		if src == base {
			t.Fatalf("%s: replacement did nothing", name)
		}
		p, err := Parse([]byte(src))
		if err == nil {
			err = p.Validate()
		}
		if err == nil || !strings.Contains(err.Error(), c.field) {
			t.Errorf("%s: err = %v, want mention of %q", name, err, c.field)
		}
	}
	p, err := Parse([]byte(base))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Validate(); err != nil {
		t.Errorf("valid playbook: %v", err)
	}
}

func TestApplyOverrides(t *testing.T) {
	p := mustFind(t, "review-panel")
	q, err := p.Apply(Options{Seats: 7, Quorum: 4})
	if err != nil {
		t.Fatal(err)
	}
	if q.Decide.Quorum != 4 || q.AgentSeats() != 7 {
		t.Fatalf("quorum %d agents %d", q.Decide.Quorum, q.AgentSeats())
	}
	picks := q.AgentPicks()
	if picks[4] != "claude:opus" || picks[6] != "gemini" {
		t.Errorf("picks %v", picks)
	}
	if p.AgentSeats() != 4 {
		t.Error("Apply changed the original")
	}
	if _, err := p.Apply(Options{Seats: 1<<63 - 1}); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Errorf("huge seat override: %v", err)
	}
	if _, err := p.Apply(Options{Quorum: 9}); err == nil {
		t.Error("quorum 9 of 5 accepted")
	}
	r, err := p.Apply(Options{Seats: 2, Quorum: 2, For: []string{"anna", "group:reviewers"}})
	if err != nil {
		t.Fatal(err)
	}
	if r.AgentSeats() != 2 {
		t.Errorf("agents %d", r.AgentSeats())
	}
	for _, g := range r.Seats {
		if g.Human && strings.Join(g.For, ",") != "anna,group:reviewers" {
			t.Errorf("for %v", g.For)
		}
	}
}
