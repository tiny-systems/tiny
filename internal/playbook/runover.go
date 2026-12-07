package playbook

import (
	"time"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
)

// RunOver reports whether a lead's run has ended: it has an outcome or its
// time is up. Clients and pods use this one rule.
func RunOver(lead *agentsv1.Session, now time.Time) bool {
	if lead == nil || lead.Spec.Playbook == nil {
		return true
	}
	if lead.Status.Run != nil && lead.Status.Run.Outcome != "" {
		return true
	}
	return !now.Before(Deadline(*lead.Spec.Playbook))
}
