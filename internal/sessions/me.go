package sessions

import (
	"context"
	"fmt"
	"slices"
	"strings"

	authenticationv1 "k8s.io/api/authentication/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
)

// Identity is who this client acts as on the cluster, as the API server
// sees it.
type Identity struct {
	Username string
	Groups   []string
}

// Matches reports whether a question addressed to forList is for this
// person: empty means anyone; group:<name> matches a group; anything else
// is a username.
func (id Identity) Matches(forList []string) bool {
	if len(forList) == 0 {
		return true
	}
	for _, f := range forList {
		if g, ok := strings.CutPrefix(f, "group:"); ok {
			if slices.Contains(id.Groups, g) {
				return true
			}
		} else if f == id.Username {
			return true
		}
	}
	return false
}

// Me asks the API server who this client is (SelfSubjectReview), once.
// Answers are signed with this name; the tiny-question-answer policy
// refuses any other.
func (s *Store) Me(ctx context.Context) (Identity, error) {
	s.meMu.Lock()
	defer s.meMu.Unlock()
	if s.me != nil {
		return *s.me, nil
	}
	r := &authenticationv1.SelfSubjectReview{}
	err := s.Kube.Client.Create(ctx, r)
	if err == nil && r.Status.UserInfo.Username == "" {
		err = fmt.Errorf("the API server returned no username")
	}
	if err != nil {
		return Identity{}, fmt.Errorf("can't tell who you are on this cluster (SelfSubjectReview failed: %v); answers need a verified name", err)
	}
	id := Identity{Username: r.Status.UserInfo.Username, Groups: r.Status.UserInfo.Groups}
	s.me = &id
	return id, nil
}

// SetIdentity fixes who this store acts as, for tests and for clients that
// already know.
func (s *Store) SetIdentity(id Identity) {
	s.meMu.Lock()
	defer s.meMu.Unlock()
	s.me = &id
}

// MarkSeen records that this person's client showed the question, so a run
// can tell "not reached" from "seen and left unanswered".
func (s *Store) MarkSeen(ctx context.Context, questionName string) error {
	id, err := s.Me(ctx)
	if err != nil {
		return err
	}
	key := client.ObjectKey{Namespace: s.Kube.Namespace, Name: questionName}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		q := &agentsv1.Question{}
		if err := s.Kube.Client.Get(ctx, key, q); err != nil {
			return err
		}
		if slices.Contains(q.Status.SeenBy, id.Username) || len(q.Status.SeenBy) >= 50 {
			return nil
		}
		q.Status.SeenBy = append(q.Status.SeenBy, id.Username)
		return s.Kube.Client.Status().Update(ctx, q)
	})
}
