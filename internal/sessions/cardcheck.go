package sessions

import (
	"context"
	"errors"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
)

// kindSession is the kind of a Session, in references to one.
const kindSession = "Session"

// ErrUnverifiedCard is a card that would act but can't be traced to a
// helper that is still here and addressed to that helper's owner: from a
// helper that's gone, or addressed to someone else. It can be read and
// answered with words; nothing it asks for runs.
var ErrUnverifiedCard = errors.New("this card can't be checked against a helper that's still here, so nothing it asks for will run")

// VerifyCard says whether a card that carries an action may run it: it
// names a helper that exists, and is addressed to that helper's owner
// (to nobody, for a helper with no owner yet). Every card that acts comes
// from a helper; the greenhouse holds a live helper's cards to this
// (tiny-session-question), but can't for one whose helper is gone. A
// client shows a card that fails this without its action buttons.
//
// Who made the card isn't checked here, because Kubernetes records no
// creator a client could trust, and none is needed: admission decides it.
// A member's key can't make a card that acts at all, nor one naming a
// helper of someone else's (tiny-member-questions); a helper's pod makes
// cards only in its own helper's name, for its owner (tiny-session-card,
// tiny-session-question). Every other identity that can make a card (the
// owner, a runner) could carry out the act itself with its own key.
func (s *Store) VerifyCard(ctx context.Context, q *agentsv1.Question) error {
	name := q.Spec.Session.Name
	if name == "" || (q.Spec.Session.Kind != "" && q.Spec.Session.Kind != kindSession) {
		return ErrUnverifiedCard
	}
	se, err := s.session(ctx, name)
	if apierrors.IsNotFound(err) {
		return ErrUnverifiedCard
	}
	if err != nil {
		return err
	}
	var want []string
	if se.Spec.Owner != "" {
		want = []string{se.Spec.Owner}
	}
	if !slices.Equal(q.Spec.For, want) {
		return ErrUnverifiedCard
	}
	return nil
}
