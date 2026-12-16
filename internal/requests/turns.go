// Package requests holds the rules of a Request: who may say what, and
// where each message leaves the thread.
package requests

import (
	"fmt"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
)

// MaxOptions is how many options one message may carry (a card shows at
// most four).
const MaxOptions = 4

// Resolutions a closed request carries.
const (
	resDone     = "done"
	resAnswered = "answered"
	resDeclined = "declined"
	resHandled  = "handled"
)

const (
	onlyTo   = "only the side that does the work can %s"
	onlyFrom = "only the asking side can %s"
)

// TurnError is a refused message. Reason is a sentence the helper that
// drafted the message can act on.
type TurnError struct {
	Reason string
}

func (e *TurnError) Error() string { return e.Reason }

func refuse(format string, args ...any) error {
	return &TurnError{Reason: fmt.Sprintf(format, args...)}
}

// Apply validates one message against the request's status and, if the
// turn table allows it, appends it and moves the status. A refused
// message changes nothing.
func Apply(r *agentsv1.Request, m agentsv1.RequestMessage) error {
	s := &r.Status
	if len(m.Options) > MaxOptions {
		return refuse("a message carries at most %d options, got %d", MaxOptions, len(m.Options))
	}
	if m.Side != agentsv1.SideFrom && m.Side != agentsv1.SideTo {
		return refuse("side must be from or to")
	}

	if s.State == "" && len(s.Messages) == 0 {
		return applyFirst(s, m)
	}
	if s.State == agentsv1.StateClosed && m.Intent != agentsv1.IntentReopen {
		return refuse("the request is closed (%s); only the asking side can reopen it, and only when it ended done or answered", s.Resolution)
	}

	// Every handler checks first and mutates last, so a refusal leaves
	// the status untouched.
	var err error
	switch m.Intent {
	case agentsv1.IntentComment:
		comment(s, m)
	case agentsv1.IntentPropose:
		err = propose(s, m)
	case agentsv1.IntentAccept:
		err = accept(s, m)
	case agentsv1.IntentAnswer:
		err = answer(s, m)
	case agentsv1.IntentDeliver:
		err = deliver(s, m)
	case agentsv1.IntentReopen:
		err = reopen(s, m)
	case agentsv1.IntentDecline:
		closeWith(s, resDeclined)
	case agentsv1.IntentRedirect:
		err = redirect(s, m)
	default:
		err = refuse("unknown intent %q", m.Intent)
	}
	if err != nil {
		return err
	}
	s.Messages = append(s.Messages, m)
	return nil
}

// applyFirst handles the opening message of a fresh request.
func applyFirst(s *agentsv1.RequestStatus, m agentsv1.RequestMessage) error {
	if m.Side != agentsv1.SideFrom {
		return refuse("the asking side writes first")
	}
	switch m.Intent {
	case agentsv1.IntentComment:
		s.State = agentsv1.StateOpen
	case agentsv1.IntentPropose:
		s.State = agentsv1.StateProposed
		s.PendingProposal = m.ID
	default:
		return refuse("the first message must be a comment or a proposal, not %s", m.Intent)
	}
	s.Messages = append(s.Messages, m)
	return nil
}

func closeWith(s *agentsv1.RequestStatus, resolution string) {
	s.State = agentsv1.StateClosed
	s.Resolution = resolution
	s.PendingProposal = ""
}

func comment(s *agentsv1.RequestStatus, m agentsv1.RequestMessage) {
	if s.State == agentsv1.StateAgreed && m.Side == agentsv1.SideTo {
		s.State = agentsv1.StateBuilding
	}
}

func propose(s *agentsv1.RequestStatus, m agentsv1.RequestMessage) error {
	if s.State != agentsv1.StateOpen && s.State != agentsv1.StateProposed {
		return refuse("a proposal fits only an open or proposed request, this one is %s", s.State)
	}
	s.State = agentsv1.StateProposed
	s.PendingProposal = m.ID
	return nil
}

func accept(s *agentsv1.RequestStatus, m agentsv1.RequestMessage) error {
	switch s.State {
	case agentsv1.StateProposed:
		prop := findMessage(s.Messages, s.PendingProposal)
		if prop == nil {
			return refuse("there is no pending proposal to accept")
		}
		if prop.Side == m.Side {
			return refuse("only the other side can accept this proposal")
		}
		if m.Accepts != s.PendingProposal {
			return refuse("the proposal changed; read it again")
		}
		s.State = agentsv1.StateAgreed
		s.Plan = prop.Text
		s.PendingProposal = ""
	case agentsv1.StateDelivered:
		if m.Side != agentsv1.SideFrom {
			return refuse(onlyFrom, "accept a delivery")
		}
		closeWith(s, resDone)
	default:
		return refuse("there is nothing to accept: the request is %s", s.State)
	}
	return nil
}

func answer(s *agentsv1.RequestStatus, m agentsv1.RequestMessage) error {
	if m.Side != agentsv1.SideTo {
		return refuse(onlyTo, "answer")
	}
	if s.State != agentsv1.StateOpen && s.State != agentsv1.StateProposed {
		return refuse("an answer fits only an open or proposed request, this one is %s", s.State)
	}
	closeWith(s, resAnswered)
	return nil
}

func deliver(s *agentsv1.RequestStatus, m agentsv1.RequestMessage) error {
	if m.Side != agentsv1.SideTo {
		return refuse(onlyTo, "deliver")
	}
	if s.State != agentsv1.StateAgreed && s.State != agentsv1.StateBuilding {
		return refuse("a delivery needs an agreed plan first, this request is %s", s.State)
	}
	if m.Link == "" {
		return refuse("a delivery needs a link to what was delivered")
	}
	s.State = agentsv1.StateDelivered
	s.Delivered = m.Link
	return nil
}

func reopen(s *agentsv1.RequestStatus, m agentsv1.RequestMessage) error {
	if m.Side != agentsv1.SideFrom {
		return refuse(onlyFrom, "reopen")
	}
	finished := s.State == agentsv1.StateClosed && (s.Resolution == resDone || s.Resolution == resAnswered)
	if s.State != agentsv1.StateDelivered && !finished {
		if s.State == agentsv1.StateClosed {
			return refuse("a request that ended %s cannot be reopened; ask again with a new request", s.Resolution)
		}
		return refuse("only a delivered or finished request can be reopened, this one is %s", s.State)
	}
	s.State = agentsv1.StateOpen
	s.Resolution = ""
	// Nothing is delivered on a reopened request; the plan stays as the
	// last thing agreed.
	s.Delivered = ""
	return nil
}

func redirect(s *agentsv1.RequestStatus, m agentsv1.RequestMessage) error {
	if m.Side != agentsv1.SideTo {
		return refuse(onlyTo, "redirect")
	}
	if m.Link == "" {
		return refuse("a redirect needs the name of the request that took over")
	}
	closeWith(s, resHandled)
	s.HandledIn = m.Link
	return nil
}

func findMessage(ms []agentsv1.RequestMessage, id string) *agentsv1.RequestMessage {
	for i := range ms {
		if ms[i].ID == id {
			return &ms[i]
		}
	}
	return nil
}
