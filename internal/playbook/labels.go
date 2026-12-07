// Package playbook is the cluster-free part of playbook runs: the file
// format, the built-in library, the briefs and the vote count. Clients and
// pods share it, so they read a playbook and count a vote the same way.
package playbook

// Labels and annotations that tie a run's sessions and questions together.
const (
	// RunLabel holds the run id, which is the lead session's name.
	RunLabel = "tinysystems.io/run"
	// RoleLabel is RoleLead or RoleSeat.
	RoleLabel = "tinysystems.io/role"
	// RunLeadLabel on a seat names its lead.
	RunLeadLabel = "tinysystems.io/run-lead"
	// ParentLabel folds seats under the lead on fleet screens.
	ParentLabel = "tinysystems.io/parent"
	// SeatRoleAnnotation holds the playbook role of a seat (reviewer, judge).
	SeatRoleAnnotation = "tinysystems.io/seat-role"

	RoleLead = "lead"
	RoleSeat = "seat"

	// TeamConfigMap holds a greenhouse's own playbooks, one key each.
	TeamConfigMap = "tiny-playbooks"

	// Inputs a playbook can run on, and its endings.
	InputPR       = "pr"
	InputText     = "text"
	InputRepo     = "repo"
	EndingAdvice  = "advice"
	EndingComment = "comment"
	EndingAct     = "act"

	// MaxSeats caps a run, agents and people together.
	MaxSeats = 12
)
