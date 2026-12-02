package sessions

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
)

// inboxDelivered lists, one per line, the inbox ids the session's pod has
// typed into the agent (images/agent/notify.go writes it).
const inboxDelivered = "/workspace/.tiny/inbox-delivered"

// ErrDelivered is a queued message that already reached the agent.
var ErrDelivered = errors.New("it has already been sent")

// Queued lists the session's queued messages that haven't reached the
// agent yet, oldest first. A session without a running pod has delivered
// none of them.
func (s *Store) Queued(ctx context.Context, session string) ([]agentsv1.InboxMessage, error) {
	se, err := s.session(ctx, session)
	if err != nil {
		return nil, err
	}
	var queued []agentsv1.InboxMessage
	for _, m := range se.Spec.Inbox {
		if m.Queued {
			queued = append(queued, m)
		}
	}
	if len(queued) == 0 {
		return nil, nil
	}
	done, err := s.delivered(ctx, se)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(queued, func(m agentsv1.InboxMessage) bool { return done[m.ID] }), nil
}

// Unqueue takes back a queued message before it reaches the agent.
func (s *Store) Unqueue(ctx context.Context, session, id string) error {
	return s.editQueued(ctx, session, id, func(inbox []agentsv1.InboxMessage, i int) []agentsv1.InboxMessage {
		return slices.Delete(inbox, i, i+1)
	})
}

// SendQueuedNow lets a queued message reach the agent at once, mid-turn,
// like any other message.
func (s *Store) SendQueuedNow(ctx context.Context, session, id string) error {
	return s.editQueued(ctx, session, id, func(inbox []agentsv1.InboxMessage, i int) []agentsv1.InboxMessage {
		inbox[i].Queued = false
		return inbox
	})
}

func (s *Store) editQueued(ctx context.Context, session, id string, edit func([]agentsv1.InboxMessage, int) []agentsv1.InboxMessage) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		se, err := s.session(ctx, session)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(se.Spec.Inbox, func(m agentsv1.InboxMessage) bool { return m.ID == id && m.Queued })
		if i < 0 {
			return fmt.Errorf("no queued message %s: %w", id, ErrDelivered)
		}
		done, err := s.delivered(ctx, se)
		if err != nil {
			return err
		}
		if done[id] {
			return ErrDelivered
		}
		se.Spec.Inbox = edit(se.Spec.Inbox, i)
		return s.Kube.Client.Update(ctx, se)
	})
}

func (s *Store) session(ctx context.Context, name string) (*agentsv1.Session, error) {
	se := &agentsv1.Session{}
	err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: name}, se)
	return se, err
}

// delivered reads which inbox ids the session's pod has typed in.
func (s *Store) delivered(ctx context.Context, se *agentsv1.Session) (map[string]bool, error) {
	done := map[string]bool{}
	if se.Status.Pod == "" || se.Status.Phase != agentsv1.SessionRunning {
		return done, nil
	}
	raw, err := s.ReadFile(ctx, se.Status.Pod, inboxDelivered, 1<<20)
	if err != nil {
		if strings.Contains(err.Error(), "No such file") {
			return done, nil
		}
		return nil, err
	}
	for id := range strings.SplitSeq(string(raw), "\n") {
		if id != "" {
			done[id] = true
		}
	}
	return done, nil
}

// Session reads one session.
func (s *Store) Session(ctx context.Context, name string) (*agentsv1.Session, error) {
	return s.session(ctx, name)
}
