package sessions

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/roles"
	"github.com/tiny-systems/tiny/internal/settings"
)

// errMemberUpdate refuses a member's key running the greenhouse's update.
var errMemberUpdate = errors.New("only the greenhouse's owner can update it")

// GreenhouseOwner is the owner recorded in the switchboard, "" when none
// is recorded yet.
func (s *Store) GreenhouseOwner(ctx context.Context) (string, error) {
	set, err := settings.Load(ctx, s.Kube.Client, s.Kube.Namespace)
	if err != nil {
		return "", err
	}
	return set.Owner, nil
}

// EnsureOwner records the caller as the greenhouse's owner when none is
// recorded (an existing owner is never replaced), then gives every helper
// with no owner to the greenhouse's owner and addresses every unanswered
// card of an owned helper that names nobody to that helper's owner. It
// returns the recorded owner. A member's key is refused before anything
// is written. Needs the switchboard: run it after EnsureNamespaceDefaults.
func (s *Store) EnsureOwner(ctx context.Context) (string, error) {
	id, err := s.Me(ctx)
	if err != nil {
		return "", err
	}
	if roles.IsMember(id.Username) {
		return "", errMemberUpdate
	}
	owner, err := s.recordOwner(ctx, id.Username)
	if err != nil {
		return "", err
	}
	owners, err := s.assignUnowned(ctx, owner)
	if err != nil {
		return owner, err
	}
	return owner, s.addressOldCards(ctx, owners)
}

// recordOwner writes caller under the switchboard's owner key unless one
// is there, and returns whichever is recorded.
func (s *Store) recordOwner(ctx context.Context, caller string) (string, error) {
	key := client.ObjectKey{Namespace: s.Kube.Namespace, Name: settings.Name}
	var owner string
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cm := &corev1.ConfigMap{}
		if err := s.Kube.Client.Get(ctx, key, cm); err != nil {
			if apierrors.IsNotFound(err) {
				return fmt.Errorf("the greenhouse has no %s yet; run tiny init", settings.Name)
			}
			return err
		}
		if o := cm.Data[settings.KeyOwner]; o != "" {
			owner = o
			return nil
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[settings.KeyOwner] = caller
		if err := s.Kube.Client.Update(ctx, cm); err != nil {
			return err
		}
		owner = caller
		return nil
	})
	return owner, err
}

// assignUnowned gives every Session with no owner to owner and returns
// each Session's owner by name. A Session whose CRD predates the owner
// field stays unowned (the field is dropped) and is left out.
func (s *Store) assignUnowned(ctx context.Context, owner string) (map[string]string, error) {
	list := &agentsv1.SessionList{}
	if err := s.Kube.Client.List(ctx, list, client.InNamespace(s.Kube.Namespace)); err != nil {
		return nil, err
	}
	owners := make(map[string]string, len(list.Items))
	for i := range list.Items {
		se := &list.Items[i]
		if se.Spec.Owner != "" {
			owners[se.Name] = se.Spec.Owner
			continue
		}
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			cur := &agentsv1.Session{}
			if err := s.Kube.Client.Get(ctx, client.ObjectKeyFromObject(se), cur); err != nil {
				return err
			}
			if cur.Spec.Owner == "" {
				cur.Spec.Owner = owner
				if err := s.Kube.Client.Update(ctx, cur); err != nil {
					return err
				}
			}
			if cur.Spec.Owner != "" {
				owners[cur.Name] = cur.Spec.Owner
			}
			return nil
		})
		if apierrors.IsNotFound(err) {
			continue // deleted meanwhile
		}
		if err != nil {
			return nil, fmt.Errorf("give helper %s to %s: %w", se.Name, owner, err)
		}
	}
	return owners, nil
}

// addressOldCards addresses every unanswered card that names nobody, from
// a helper in owners, to that helper's owner: before addressing, anyone
// could answer it.
func (s *Store) addressOldCards(ctx context.Context, owners map[string]string) error {
	list := &agentsv1.QuestionList{}
	if err := s.Kube.Client.List(ctx, list, client.InNamespace(s.Kube.Namespace)); err != nil {
		return err
	}
	for i := range list.Items {
		q := &list.Items[i]
		if q.Answered() || len(q.Spec.For) > 0 || owners[q.Spec.Session.Name] == "" {
			continue
		}
		to := owners[q.Spec.Session.Name]
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			cur := &agentsv1.Question{}
			if err := s.Kube.Client.Get(ctx, client.ObjectKeyFromObject(q), cur); err != nil {
				return err
			}
			if cur.Answered() || len(cur.Spec.For) > 0 {
				return nil
			}
			cur.Spec.For = []string{to}
			return s.Kube.Client.Update(ctx, cur)
		})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("address card %s to %s: %w", q.Name, to, err)
		}
	}
	return nil
}
