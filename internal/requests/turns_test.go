package requests

import (
	"errors"
	"strings"
	"testing"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
)

func msg(id string, side agentsv1.Side, intent agentsv1.Intent, text string) agentsv1.RequestMessage {
	return agentsv1.RequestMessage{ID: id, Side: side, Intent: intent, Text: text}
}

func TestApplyTable(t *testing.T) {
	const (
		from = agentsv1.SideFrom
		to   = agentsv1.SideTo
	)
	proposedBy := func(side agentsv1.Side) agentsv1.RequestStatus {
		return agentsv1.RequestStatus{
			State:           agentsv1.StateProposed,
			PendingProposal: "p1",
			Messages:        []agentsv1.RequestMessage{msg("p1", side, agentsv1.IntentPropose, "the plan")},
		}
	}
	st := func(s agentsv1.RequestState) agentsv1.RequestStatus {
		return agentsv1.RequestStatus{State: s, Messages: []agentsv1.RequestMessage{msg("m0", from, agentsv1.IntentComment, "hi")}}
	}
	closed := func(res string) agentsv1.RequestStatus {
		s := st(agentsv1.StateClosed)
		s.Resolution = res
		return s
	}
	link := func(m agentsv1.RequestMessage, l string) agentsv1.RequestMessage { m.Link = l; return m }
	accepts := func(m agentsv1.RequestMessage, id string) agentsv1.RequestMessage { m.Accepts = id; return m }

	cases := []struct {
		name       string
		status     agentsv1.RequestStatus
		m          agentsv1.RequestMessage
		wantErr    string // substring; empty = success
		state      agentsv1.RequestState
		resolution string
		plan       string
		pending    string
		delivered  string
		handledIn  string
	}{
		{name: "first comment from", m: msg("m1", from, agentsv1.IntentComment, "q"), state: agentsv1.StateOpen},
		{name: "first propose from", m: msg("m1", from, agentsv1.IntentPropose, "p"), state: agentsv1.StateProposed, pending: "m1"},
		{name: "first message by to", m: msg("m1", to, agentsv1.IntentComment, "q"), wantErr: "asking side"},
		{name: "first message answer", m: msg("m1", from, agentsv1.IntentAnswer, "q"), wantErr: "first message"},
		{name: "comment open", status: st(agentsv1.StateOpen), m: msg("m1", to, agentsv1.IntentComment, "x"), state: agentsv1.StateOpen},
		{name: "comment closed", status: closed("done"), m: msg("m1", from, agentsv1.IntentComment, "x"), wantErr: "closed", state: agentsv1.StateClosed, resolution: "done"},
		{name: "propose in open", status: st(agentsv1.StateOpen), m: msg("m1", to, agentsv1.IntentPropose, "p"), state: agentsv1.StateProposed, pending: "m1"},
		{name: "counter-propose", status: proposedBy(to), m: msg("m2", from, agentsv1.IntentPropose, "p2"), state: agentsv1.StateProposed, pending: "m2"},
		{name: "propose in agreed", status: st(agentsv1.StateAgreed), m: msg("m1", to, agentsv1.IntentPropose, "p"), wantErr: "propose", state: agentsv1.StateAgreed},
		{name: "accept by other side", status: proposedBy(to), m: accepts(msg("m2", from, agentsv1.IntentAccept, "ok"), "p1"), state: agentsv1.StateAgreed, plan: "the plan", pending: ""},
		{name: "accept own proposal", status: proposedBy(to), m: accepts(msg("m2", to, agentsv1.IntentAccept, "ok"), "p1"), wantErr: "only the other side can accept this proposal", state: agentsv1.StateProposed, pending: "p1"},
		{name: "accept stale proposal", status: proposedBy(to), m: accepts(msg("m2", from, agentsv1.IntentAccept, "ok"), "old"), wantErr: "the proposal changed; read it again", state: agentsv1.StateProposed, pending: "p1"},
		{name: "accept without accepts", status: proposedBy(to), m: msg("m2", from, agentsv1.IntentAccept, "ok"), wantErr: "the proposal changed; read it again", state: agentsv1.StateProposed, pending: "p1"},
		{name: "answer in open", status: st(agentsv1.StateOpen), m: msg("m1", to, agentsv1.IntentAnswer, "a"), state: agentsv1.StateClosed, resolution: "answered"},
		{name: "answer in proposed", status: proposedBy(from), m: msg("m2", to, agentsv1.IntentAnswer, "a"), state: agentsv1.StateClosed, resolution: "answered"},
		{name: "answer by from", status: st(agentsv1.StateOpen), m: msg("m1", from, agentsv1.IntentAnswer, "a"), wantErr: "only the side that does the work", state: agentsv1.StateOpen},
		{name: "deliver from agreed", status: st(agentsv1.StateAgreed), m: link(msg("m1", to, agentsv1.IntentDeliver, "d"), "https://pr/1"), state: agentsv1.StateDelivered, delivered: "https://pr/1"},
		{name: "deliver from building", status: st(agentsv1.StateBuilding), m: link(msg("m1", to, agentsv1.IntentDeliver, "d"), "https://pr/1"), state: agentsv1.StateDelivered, delivered: "https://pr/1"},
		{name: "deliver by from", status: st(agentsv1.StateAgreed), m: link(msg("m1", from, agentsv1.IntentDeliver, "d"), "https://pr/1"), wantErr: "only the side that does the work", state: agentsv1.StateAgreed},
		{name: "deliver without link", status: st(agentsv1.StateAgreed), m: msg("m1", to, agentsv1.IntentDeliver, "d"), wantErr: "link", state: agentsv1.StateAgreed},
		{name: "deliver in open", status: st(agentsv1.StateOpen), m: link(msg("m1", to, agentsv1.IntentDeliver, "d"), "x"), wantErr: "agreed", state: agentsv1.StateOpen},
		{name: "accept delivery", status: st(agentsv1.StateDelivered), m: msg("m1", from, agentsv1.IntentAccept, "thanks"), state: agentsv1.StateClosed, resolution: "done"},
		{name: "accept delivery by to", status: st(agentsv1.StateDelivered), m: msg("m1", to, agentsv1.IntentAccept, "thanks"), wantErr: "asking side", state: agentsv1.StateDelivered},
		{name: "reopen delivered", status: st(agentsv1.StateDelivered), m: msg("m1", from, agentsv1.IntentReopen, "no"), state: agentsv1.StateOpen},
		{name: "reopen done", status: closed("done"), m: msg("m1", from, agentsv1.IntentReopen, "no"), state: agentsv1.StateOpen},
		{name: "reopen answered", status: closed("answered"), m: msg("m1", from, agentsv1.IntentReopen, "no"), state: agentsv1.StateOpen},
		{name: "reopen declined", status: closed("declined"), m: msg("m1", from, agentsv1.IntentReopen, "no"), wantErr: "declined", state: agentsv1.StateClosed, resolution: "declined"},
		{name: "reopen handled", status: closed("handled"), m: msg("m1", from, agentsv1.IntentReopen, "no"), wantErr: "handled", state: agentsv1.StateClosed, resolution: "handled"},
		{name: "reopen by to", status: closed("done"), m: msg("m1", to, agentsv1.IntentReopen, "no"), wantErr: "asking side", state: agentsv1.StateClosed, resolution: "done"},
		{name: "decline", status: proposedBy(to), m: msg("m2", from, agentsv1.IntentDecline, "no"), state: agentsv1.StateClosed, resolution: "declined"},
		{name: "decline closed", status: closed("done"), m: msg("m1", to, agentsv1.IntentDecline, "no"), wantErr: "closed", state: agentsv1.StateClosed, resolution: "done"},
		{name: "redirect", status: st(agentsv1.StateOpen), m: link(msg("m1", to, agentsv1.IntentRedirect, "see"), "req-9"), state: agentsv1.StateClosed, resolution: "handled", handledIn: "req-9"},
		{name: "redirect without link", status: st(agentsv1.StateOpen), m: msg("m1", to, agentsv1.IntentRedirect, "see"), wantErr: "request", state: agentsv1.StateOpen},
		{name: "redirect by from", status: st(agentsv1.StateOpen), m: link(msg("m1", from, agentsv1.IntentRedirect, "see"), "req-9"), wantErr: "only the side that does the work", state: agentsv1.StateOpen},
		{name: "to comment in agreed builds", status: st(agentsv1.StateAgreed), m: msg("m1", to, agentsv1.IntentComment, "on it"), state: agentsv1.StateBuilding},
		{name: "from comment in agreed stays", status: st(agentsv1.StateAgreed), m: msg("m1", from, agentsv1.IntentComment, "ok"), state: agentsv1.StateAgreed},
		{name: "to comment in building stays", status: st(agentsv1.StateBuilding), m: msg("m1", to, agentsv1.IntentComment, "more"), state: agentsv1.StateBuilding},
		{name: "five options", status: st(agentsv1.StateOpen), m: func() agentsv1.RequestMessage {
			m := msg("m1", to, agentsv1.IntentComment, "pick")
			m.Options = []string{"a", "b", "c", "d", "e"}
			return m
		}(), wantErr: "at most 4 options", state: agentsv1.StateOpen},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &agentsv1.Request{Status: tc.status}
			before := len(r.Status.Messages)
			err := Apply(r, tc.m)
			if tc.wantErr != "" {
				var te *TurnError
				if !errors.As(err, &te) {
					t.Fatalf("want *TurnError, got %v", err)
				}
				if !strings.Contains(te.Reason, tc.wantErr) {
					t.Fatalf("reason %q lacks %q", te.Reason, tc.wantErr)
				}
				if len(r.Status.Messages) != before {
					t.Fatalf("refused message was appended")
				}
			} else {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if len(r.Status.Messages) != before+1 {
					t.Fatalf("message not appended")
				}
			}
			s := r.Status
			if s.State != tc.state {
				t.Errorf("state = %q, want %q", s.State, tc.state)
			}
			if s.Resolution != tc.resolution {
				t.Errorf("resolution = %q, want %q", s.Resolution, tc.resolution)
			}
			if s.Plan != tc.plan {
				t.Errorf("plan = %q, want %q", s.Plan, tc.plan)
			}
			if s.PendingProposal != tc.pending {
				t.Errorf("pending = %q, want %q", s.PendingProposal, tc.pending)
			}
			if s.Delivered != tc.delivered {
				t.Errorf("delivered = %q, want %q", s.Delivered, tc.delivered)
			}
			if s.HandledIn != tc.handledIn {
				t.Errorf("handledIn = %q, want %q", s.HandledIn, tc.handledIn)
			}
		})
	}
}

func TestReopenClearsResolution(t *testing.T) {
	r := &agentsv1.Request{Status: agentsv1.RequestStatus{State: agentsv1.StateClosed, Resolution: "done",
		Plan: "the plan", Delivered: "https://example.com/pr/1"}}
	if err := Apply(r, msg("m1", agentsv1.SideFrom, agentsv1.IntentReopen, "again")); err != nil {
		t.Fatal(err)
	}
	// A reopened request has nothing delivered yet; the agreed plan stays.
	if r.Status.Resolution != "" || r.Status.State != agentsv1.StateOpen || r.Status.Delivered != "" || r.Status.Plan != "the plan" {
		t.Fatalf("got %+v", r.Status)
	}
}
