package playbook

import (
	"slices"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
)

// SeatState is where one seat's vote stands.
type SeatState string

const (
	Voted      SeatState = "voted"
	Pending    SeatState = "pending"
	Abstained  SeatState = "abstained"
	NotReached SeatState = "not reached"
	Invalid    SeatState = "invalid"
	Duplicate  SeatState = "already voted"
	Late       SeatState = "late"
)

// SeatResult is one seat in a tally.
type SeatResult struct {
	Name, Role, Agent, Model string
	Human                    bool
	State                    SeatState
	Decision                 string
	Confidence               int32
	Weight                   int32
	By                       string
	Findings                 []agentsv1.Finding
}

// Tally is a run's votes, counted by code.
type Tally struct {
	Seats    []SeatResult
	Votes    map[string]int32
	Quorum   int32
	Decided  bool
	Decision string
	// Open is true while any seat can still vote.
	Open bool
}

// Deadline is when a run stops.
func Deadline(run agentsv1.PlaybookRun) time.Time {
	return run.StartedAt.Add(time.Duration(run.MaxMinutes) * time.Minute)
}

// Count tallies a run from the seats' own verdicts and the human seats'
// questions. The lead's narration plays no part: whoever counts, from the
// same objects, gets the same numbers.
func Count(run agentsv1.PlaybookRun, options []string, seats []agentsv1.Session, questions []agentsv1.Question, now time.Time) Tally {
	t := Tally{Votes: map[string]int32{}, Quorum: run.Quorum}
	over := !now.Before(Deadline(run))
	sessions := map[string]*agentsv1.Session{}
	for i := range seats {
		sessions[seats[i].Name] = &seats[i]
	}
	qs := map[string]*agentsv1.Question{}
	for i := range questions {
		qs[questions[i].Name] = &questions[i]
	}
	// One person, one vote: the earliest answer from each person counts.
	first := map[string]string{}
	for _, seat := range run.Seats {
		q := qs[seat.Name]
		if !seat.Human || q == nil || q.Status.Answer == "" || q.Status.AnsweredAt == nil ||
			!slices.Contains(options, q.Status.Answer) || answeredLate(seat, q) {
			continue
		}
		by := q.Status.AnsweredBy
		if cur, ok := first[by]; !ok || q.Status.AnsweredAt.Before(qs[cur].Status.AnsweredAt) {
			first[by] = seat.Name
		}
	}
	for _, seat := range run.Seats {
		r := SeatResult{Name: seat.Name, Role: seat.Role, Agent: seat.Agent, Model: seat.Model, Human: seat.Human, Weight: max(seat.Weight, 1)}
		if seat.Human {
			humanSeat(&r, seat, qs[seat.Name], options, first, now)
		} else {
			agentSeat(&r, sessions[seat.Name], options, over, Deadline(run))
		}
		if r.State == Pending {
			t.Open = true
		}
		if r.State == Voted {
			t.Votes[r.Decision] += r.Weight
		}
		t.Seats = append(t.Seats, r)
	}
	var top int32
	for _, o := range options {
		switch v := t.Votes[o]; {
		case v > top:
			top, t.Decision = v, o
		case v == top && v > 0:
			t.Decision = "" // a tie decides nothing
		}
	}
	t.Decided = t.Decision != "" && top >= run.Quorum
	if !t.Decided {
		t.Decision = ""
	}
	return t
}

func answeredLate(seat agentsv1.RunSeat, q *agentsv1.Question) bool {
	closes := seat.ClosesAt
	if q.Spec.ClosesAt != nil {
		closes = q.Spec.ClosesAt
	}
	return closes != nil && q.Status.AnsweredAt != nil && q.Status.AnsweredAt.After(closes.Time)
}

func agentSeat(r *SeatResult, se *agentsv1.Session, options []string, over bool, deadline time.Time) {
	switch {
	case se == nil || se.Status.Verdict == nil:
		r.State = Pending
		if over || se == nil {
			r.State = Abstained
		}
		return
	}
	v := se.Status.Verdict
	r.Decision, r.Confidence, r.Findings = v.Decision, v.Confidence, v.Findings
	if v.At.After(deadline) {
		r.State = Late
		return
	}
	if !slices.Contains(options, v.Decision) || v.Confidence < 0 || v.Confidence > 100 || len(v.Findings) > 30 {
		r.State = Invalid
		return
	}
	r.State = Voted
}

func humanSeat(r *SeatResult, seat agentsv1.RunSeat, q *agentsv1.Question, options []string, first map[string]string, now time.Time) {
	closes := seat.ClosesAt
	if q == nil {
		r.State = NotReached
		return
	}
	if q.Spec.ClosesAt != nil {
		closes = q.Spec.ClosesAt
	}
	if q.Status.Answer == "" || q.Status.AnsweredAt == nil {
		switch {
		case closes != nil && !now.Before(closes.Time) && len(q.Status.SeenBy) == 0:
			r.State = NotReached
		case closes != nil && !now.Before(closes.Time):
			r.State = Abstained
		default:
			r.State = Pending
		}
		return
	}
	r.Decision, r.By = q.Status.Answer, q.Status.AnsweredBy
	switch {
	case closes != nil && q.Status.AnsweredAt.After(closes.Time):
		r.State = Late
	case !slices.Contains(options, q.Status.Answer):
		r.State = Invalid
	case first[q.Status.AnsweredBy] != seat.Name:
		r.State = Duplicate
	default:
		r.State = Voted
	}
}

// Snapshot keeps a tally for after the seats are gone (findings aren't kept).
func Snapshot(t Tally, at time.Time) *agentsv1.RunResult {
	r := &agentsv1.RunResult{Votes: t.Votes, Decided: t.Decided, Decision: t.Decision, At: metav1.NewTime(at)}
	for _, s := range t.Seats {
		r.Seats = append(r.Seats, agentsv1.SeatOutcome{Name: s.Name, Role: s.Role, Agent: s.Agent, Model: s.Model, Human: s.Human,
			State: string(s.State), Decision: s.Decision, Confidence: s.Confidence, Weight: s.Weight, By: s.By})
	}
	return r
}

// FromSnapshot is a kept result as a tally.
func FromSnapshot(r *agentsv1.RunResult, quorum int32) Tally {
	t := Tally{Votes: r.Votes, Decided: r.Decided, Decision: r.Decision, Quorum: quorum}
	if t.Votes == nil {
		t.Votes = map[string]int32{}
	}
	for _, s := range r.Seats {
		t.Seats = append(t.Seats, SeatResult{Name: s.Name, Role: s.Role, Agent: s.Agent, Model: s.Model, Human: s.Human,
			State: SeatState(s.State), Decision: s.Decision, Confidence: s.Confidence, Weight: s.Weight, By: s.By})
	}
	return t
}
