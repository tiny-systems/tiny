package sessions

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"k8s.io/client-go/util/retry"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
)

// ErrScheduleUnsupported is a cluster whose Session CRD predates
// schedules: the API server dropped the schedule without a word.
var ErrScheduleUnsupported = errors.New("this cluster's tiny is too old for schedules; run tiny init to upgrade it")

// maxSchedules matches the CRD's limit.
const maxSchedules = 20

// Schedules lists a session's schedules.
func (s *Store) Schedules(ctx context.Context, session string) ([]agentsv1.Schedule, error) {
	se, err := s.session(ctx, session)
	if err != nil {
		return nil, err
	}
	return se.Spec.Schedules, nil
}

// AddSchedule adds a recurring message to a session and returns it with
// its id. The session's pod sends it on its clock.
func (s *Store) AddSchedule(ctx context.Context, session string, sc agentsv1.Schedule) (agentsv1.Schedule, error) {
	if err := checkSchedule(sc); err != nil {
		return sc, err
	}
	sc.ID = fmt.Sprintf("s%d", time.Now().UnixNano())
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		se, err := s.session(ctx, session)
		if err != nil {
			return err
		}
		if len(se.Spec.Schedules) >= maxSchedules {
			return fmt.Errorf("a helper can have at most %d schedules", maxSchedules)
		}
		se.Spec.Schedules = append(se.Spec.Schedules, sc)
		if err := s.Kube.Client.Update(ctx, se); err != nil {
			return err
		}
		if !slices.ContainsFunc(se.Spec.Schedules, func(x agentsv1.Schedule) bool { return x.ID == sc.ID }) {
			return ErrScheduleUnsupported
		}
		return nil
	})
	return sc, err
}

// RemoveSchedule deletes a schedule.
func (s *Store) RemoveSchedule(ctx context.Context, session, id string) error {
	return s.editSchedules(ctx, session, func(list []agentsv1.Schedule) ([]agentsv1.Schedule, bool) {
		n := len(list)
		list = slices.DeleteFunc(list, func(x agentsv1.Schedule) bool { return x.ID == id })
		return list, len(list) != n
	})
}

// PauseSchedule stops or restarts a schedule without losing it.
func (s *Store) PauseSchedule(ctx context.Context, session, id string, paused bool) error {
	return s.editSchedules(ctx, session, func(list []agentsv1.Schedule) ([]agentsv1.Schedule, bool) {
		i := slices.IndexFunc(list, func(x agentsv1.Schedule) bool { return x.ID == id })
		if i >= 0 {
			list[i].Paused = paused
		}
		return list, i >= 0
	})
}

func (s *Store) editSchedules(ctx context.Context, session string, edit func([]agentsv1.Schedule) ([]agentsv1.Schedule, bool)) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		se, err := s.session(ctx, session)
		if err != nil {
			return err
		}
		list, found := edit(se.Spec.Schedules)
		if !found {
			return errors.New("no such schedule")
		}
		se.Spec.Schedules = list
		return s.Kube.Client.Update(ctx, se)
	})
}

// checkSchedule refuses what the CRD would, with words a person reads.
func checkSchedule(sc agentsv1.Schedule) error {
	switch {
	case strings.TrimSpace(sc.Text) == "":
		return errors.New("a schedule needs a message")
	case (sc.At == "") == (sc.EveryMinutes == 0):
		return errors.New("a schedule needs a time of day or an interval, not both")
	case sc.EveryMinutes != 0 && sc.EveryMinutes < 15:
		return errors.New("a schedule repeats at most every 15 minutes")
	}
	if sc.At != "" {
		if _, err := time.Parse("15:04", sc.At); err != nil || len(sc.At) != 5 {
			return fmt.Errorf("%q is not a time of day like 09:00", sc.At)
		}
	}
	for _, d := range sc.Days {
		if d < 0 || d > 6 {
			return fmt.Errorf("day %d is not 0 (Sunday) to 6 (Saturday)", d)
		}
	}
	if sc.TZ != "" {
		if _, err := time.LoadLocation(sc.TZ); err != nil {
			return fmt.Errorf("unknown time zone %q", sc.TZ)
		}
	}
	return nil
}
