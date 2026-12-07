package playbook

import (
	"fmt"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
)

var t0 = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

type fixture struct {
	run       agentsv1.PlaybookRun
	seats     []agentsv1.Session
	questions []agentsv1.Question
}

// agents builds n agent seats; votes[i] "" means no verdict yet.
func agents(quorum int32, votes ...string) fixture {
	f := fixture{run: agentsv1.PlaybookRun{Name: "p", StartedAt: metav1.NewTime(t0), MaxMinutes: 60, Quorum: quorum}}
	for i, v := range votes {
		name := fmt.Sprintf("s-%d", i)
		f.run.Seats = append(f.run.Seats, agentsv1.RunSeat{Name: name, Role: "reviewer", Agent: "claude", Weight: 1})
		se := agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Name: name}}
		if v != "" {
			se.Status.Verdict = &agentsv1.Verdict{Decision: v, Confidence: 70, At: metav1.NewTime(t0.Add(time.Minute))}
		}
		f.seats = append(f.seats, se)
	}
	return f
}

func (f *fixture) human(name string, closes time.Duration, answer, by string, at time.Duration, seen ...string) {
	c := metav1.NewTime(t0.Add(closes))
	f.run.Seats = append(f.run.Seats, agentsv1.RunSeat{Name: name, Role: "reviewer", Human: true, Weight: 1, ClosesAt: &c})
	q := agentsv1.Question{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: agentsv1.QuestionSpec{ClosesAt: &c}}
	if answer != "" {
		a := metav1.NewTime(t0.Add(at))
		q.Status.Answer, q.Status.AnsweredBy, q.Status.AnsweredAt = answer, by, &a
	}
	q.Status.SeenBy = seen
	f.questions = append(f.questions, q)
}

func (f fixture) count(now time.Time) Tally {
	return Count(f.run, []string{"approve", "reject"}, f.seats, f.questions, now)
}

func state(tl Tally, name string) SeatState {
	for _, s := range tl.Seats {
		if s.Name == name {
			return s.State
		}
	}
	return "missing"
}

func TestCount(t *testing.T) {
	during := t0.Add(10 * time.Minute)

	tl := agents(3, "approve", "approve", "approve", "reject", "reject").count(during)
	if !tl.Decided || tl.Decision != "approve" || tl.Votes["approve"] != 3 || tl.Votes["reject"] != 2 {
		t.Errorf("3-2: %+v", tl)
	}

	f := agents(2, "approve", "approve", "reject", "reject", "")
	tl = f.count(t0.Add(2 * time.Hour))
	if tl.Decided || state(tl, "s-4") != Abstained || tl.Open {
		t.Errorf("tie: %+v", tl)
	}

	tl = agents(3, "approve", "approve", "", "", "").count(during)
	if tl.Decided || !tl.Open || state(tl, "s-2") != Pending {
		t.Errorf("pending: %+v", tl)
	}

	f = agents(3, "approve", "approve", "reject")
	f.run.Seats[0].Weight = 2
	tl = f.count(during)
	if !tl.Decided || tl.Decision != "approve" || tl.Votes["approve"] != 3 {
		t.Errorf("weight: %+v", tl)
	}

	tl = agents(1, "lgtm", "reject").count(during)
	if state(tl, "s-0") != Invalid || tl.Votes["lgtm"] != 0 || tl.Decision != "reject" {
		t.Errorf("invalid: %+v", tl)
	}

	f = agents(1)
	f.human("q-1", time.Hour, "", "", 0)
	f.human("q-2", time.Hour, "", "", 0, "anna")
	tl = f.count(t0.Add(61 * time.Minute))
	if state(tl, "q-1") != NotReached || state(tl, "q-2") != Abstained {
		t.Errorf("human silence: %+v", tl.Seats)
	}
	if state(f.count(during), "q-1") != Pending {
		t.Error("human before deadline not pending")
	}

	f = agents(1)
	f.human("q-1", time.Hour, "approve", "anna", 5*time.Minute)
	f.human("q-2", time.Hour, "reject", "anna", 6*time.Minute)
	f.human("q-3", time.Hour, "reject", "bob", 61*time.Minute)
	tl = f.count(t0.Add(2 * time.Hour))
	if state(tl, "q-1") != Voted || state(tl, "q-2") != Duplicate || state(tl, "q-3") != Late {
		t.Errorf("duplicate/late: %+v", tl.Seats)
	}
	if tl.Votes["reject"] != 0 || tl.Decision != "approve" {
		t.Errorf("duplicate/late counted: %+v", tl.Votes)
	}

	f = agents(1)
	f.human("q-1", time.Hour, "maybe", "anna", time.Minute)
	if state(f.count(during), "q-1") != Invalid {
		t.Error("human answer outside options not invalid")
	}

	f = agents(2, "approve")
	f.seats[0].Status.Verdict.Confidence = 101
	if state(f.count(during), "s-0") != Invalid {
		t.Error("confidence 101 not invalid")
	}

	f = agents(1, "approve", "")
	f.seats = f.seats[:1] // second seat's session is gone
	tl = f.count(during)
	if state(tl, "s-1") != Abstained {
		t.Errorf("missing session: %v", state(tl, "s-1"))
	}

	f = agents(1, "approve")
	f.seats[0].Status.Verdict.At = metav1.NewTime(t0.Add(61 * time.Minute))
	if st := state(f.count(t0.Add(2*time.Hour)), "s-0"); st != Late {
		t.Errorf("agent verdict after the deadline: %v", st)
	}
}
