package sessions

import (
	"context"
	"fmt"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/playbook"
	"github.com/tiny-systems/tiny/internal/workload"
)

// Runs lists the playbook runs in the greenhouse (their leads), newest
// first.
func (s *Store) Runs(ctx context.Context) ([]agentsv1.Session, error) {
	list := &agentsv1.SessionList{}
	if err := s.Kube.Client.List(ctx, list, client.InNamespace(s.Kube.Namespace),
		client.MatchingLabels{playbook.RoleLabel: playbook.RoleLead}); err != nil {
		return nil, err
	}
	var out []agentsv1.Session
	for _, se := range list.Items {
		if se.Spec.Playbook != nil {
			out = append(out, se)
		}
	}
	slices.SortFunc(out, func(a, b agentsv1.Session) int {
		return b.Spec.Playbook.StartedAt.Compare(a.Spec.Playbook.StartedAt.Time)
	})
	return out, nil
}

// RunTally counts a run from its seats' own verdicts and the teammate
// questions, the way every client counts it; the lead's narration plays no
// part.
func (s *Store) RunTally(ctx context.Context, lead string) (playbook.Tally, *agentsv1.Session, error) {
	se, p, err := s.leadRun(ctx, lead)
	if err != nil {
		return playbook.Tally{}, nil, err
	}
	if r := se.Spec.Playbook.Result; r != nil { // cleaned up: the kept count
		return playbook.FromSnapshot(r, se.Spec.Playbook.Quorum), se, nil
	}
	var seats []agentsv1.Session
	var qs []agentsv1.Question
	for _, seat := range se.Spec.Playbook.Seats {
		key := client.ObjectKey{Namespace: s.Kube.Namespace, Name: seat.Name}
		if seat.Human {
			q := &agentsv1.Question{}
			if s.Kube.Client.Get(ctx, key, q) == nil && q.Labels[playbook.RunLabel] == lead {
				qs = append(qs, *q)
			}
			continue
		}
		st := &agentsv1.Session{}
		if s.Kube.Client.Get(ctx, key, st) == nil && st.Labels[playbook.RunLabel] == lead {
			seats = append(seats, *st)
		}
	}
	return playbook.Count(*se.Spec.Playbook, p.Verdict.Options, seats, qs, time.Now()), se, nil
}

// CleanRuns deletes the seats and teammate questions of runs that are
// over. Leads stay: they hold the outcome and the conversation.
func (s *Store) CleanRuns(ctx context.Context, now time.Time) ([]string, error) {
	runs, err := s.Runs(ctx)
	if err != nil {
		return nil, err
	}
	var gone []string
	for i := range runs {
		lead := &runs[i]
		if !playbook.RunOver(lead, now) {
			continue
		}
		// Keep the count before deleting what it's counted from.
		if lead.Spec.Playbook.Result == nil {
			tally, _, err := s.RunTally(ctx, lead.Name)
			if err != nil {
				return gone, err
			}
			if err := s.keepResult(ctx, lead.Name, playbook.Snapshot(tally, now)); err != nil {
				return gone, fmt.Errorf("keep run %s's result: %w", lead.Name, err)
			}
		}
		match := client.MatchingLabels{playbook.RunLabel: lead.Name}
		seats := &agentsv1.SessionList{}
		if err := s.Kube.Client.List(ctx, seats, client.InNamespace(s.Kube.Namespace), match,
			client.MatchingLabels{playbook.RoleLabel: playbook.RoleSeat}); err != nil {
			return gone, err
		}
		for _, st := range seats.Items {
			if err := s.Delete(ctx, st.Name); err != nil && !apierrors.IsNotFound(err) {
				return gone, err
			}
			gone = append(gone, st.Name)
		}
		qs := &agentsv1.QuestionList{}
		if err := s.Kube.Client.List(ctx, qs, client.InNamespace(s.Kube.Namespace), match); err != nil {
			return gone, err
		}
		for i := range qs.Items {
			if err := s.Kube.Client.Delete(ctx, &qs.Items[i]); err != nil && !apierrors.IsNotFound(err) {
				return gone, err
			}
			gone = append(gone, qs.Items[i].Name)
		}
	}
	return gone, nil
}

func (s *Store) keepResult(ctx context.Context, lead string, r *agentsv1.RunResult) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		se := &agentsv1.Session{}
		if err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: lead}, se); err != nil {
			return err
		}
		if se.Spec.Playbook == nil || se.Spec.Playbook.Result != nil {
			return nil
		}
		se.Spec.Playbook.Result = r
		return s.Kube.Client.Update(ctx, se)
	})
}

// refuseSeatPod stops a seat's workspace from leaving the cluster: seats
// read and report, and nothing they change goes anywhere.
func (s *Store) refuseSeatPod(ctx context.Context, pod string) error {
	p := &corev1.Pod{}
	if err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: pod}, p); err != nil {
		if apierrors.IsNotFound(err) {
			return nil // the copy itself reports a missing pod
		}
		return fmt.Errorf("can't tell whether pod %s belongs to a playbook seat: %w", pod, err)
	}
	se := &agentsv1.Session{}
	name := p.Labels[workload.SessionLabel]
	if name == "" {
		return fmt.Errorf("can't tell which session pod %s belongs to", pod)
	}
	if err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: name}, se); err != nil {
		return fmt.Errorf("can't tell whether %s is a playbook seat: %w", name, err)
	}
	if se.Labels[playbook.RoleLabel] == playbook.RoleSeat {
		return fmt.Errorf("%s is a seat in run %s; seats' changes never leave their workspace", name, se.Labels[playbook.RunLeadLabel])
	}
	return nil
}
