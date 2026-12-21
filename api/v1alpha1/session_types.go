/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// NOTE: json tags are required.  Any new fields you add must have json tags for the fields to be serialized.

// SessionSpec is what a session runs: one agent, one workspace, and
// optionally a task to start on.
// +kubebuilder:validation:XValidation:rule="!has(self.agent) || self.agent != 'command' || (has(self.command) && size(self.command) > 0)",message="agent command needs a command"
// +kubebuilder:validation:XValidation:rule="!has(self.command) || size(self.command) == 0 || (has(self.agent) && self.agent == 'command')",message="command requires agent command"
// +kubebuilder:validation:XValidation:rule="!has(self.headless) || !self.headless || !has(self.agent) || self.agent == 'claude'",message="headless requires agent claude"
type SessionSpec struct {
	// Task the agent starts with. Optional — a session without one boots
	// the agent idle, ready for a human to attach and talk.
	// +optional
	Task string `json:"task,omitempty"`
	// Repo to clone into the workspace before the agent starts. Optional —
	// a session can start on an empty workspace.
	// +optional
	Repo string `json:"repo,omitempty"`
	// Agent image to run. The image owns how the agent is started (tmux,
	// resume, hooks); the controller only wires task, workspace and sidecar.
	// +optional
	Image string `json:"image,omitempty"`
	// Agent selects which coding agent the payload starts: "claude"
	// (default), "codex" or "gemini". Reaches the entrypoint as TINY_AGENT.
	// "command" starts no agent at all: the entrypoint runs Command once,
	// with no model and no agent credentials, and keeps the pod for its
	// logs until the session is deleted.
	// +kubebuilder:validation:Enum=claude;codex;gemini;command
	// +optional
	Agent string `json:"agent,omitempty"`
	// Command is what a "command" session runs, as argv. Required for
	// that agent and refused for every other.
	// +kubebuilder:validation:MaxItems=32
	// +optional
	Command []string `json:"command,omitempty"`
	// Headless runs the task as one turn of `claude -p` and ends the
	// session when the turn does, instead of keeping an interactive agent
	// open. Nobody can attach to it or send it messages, and the session
	// goes Done (or Failed) on its own. Anthropic bills this as Agent SDK
	// use, which the monthly API credit of a Claude plan covers where an
	// interactive session is refused. Claude only.
	// +optional
	Headless bool `json:"headless,omitempty"`
	// Model overrides the agent's default model (claude --model,
	// codex -m, gemini -m). Unset means the agent's own default.
	// +optional
	Model string `json:"model,omitempty"`
	// WorkspaceSize is the persistent workspace request. Defaults to 2Gi.
	// +optional
	WorkspaceSize string `json:"workspaceSize,omitempty"`
	// Resources sizes the agent container. Optional — unset means the
	// cluster's defaults.
	// +optional
	Resources *SessionResources `json:"resources,omitempty"`
	// User overrides the uid the agent runs as — for images whose tooling
	// is wired to a specific non-root user (buildah's build/1000). Never 0.
	// +kubebuilder:validation:Minimum=1
	// +optional
	User *int64 `json:"user,omitempty"`
	// Unconfined lifts the container hardening — seccomp RuntimeDefault,
	// every capability dropped, no privilege escalation — for images whose
	// tooling needs user namespaces or setuid helpers: rootless buildah and
	// podman. False is the hardened default, on purpose.
	// +optional
	Unconfined bool `json:"unconfined,omitempty"`
	// RuntimeClassName runs the session under a sandboxed container runtime
	// the cluster provides: gVisor (runsc) or Kata Containers. The agent's
	// system calls then reach that runtime rather than the node's kernel,
	// which closes the shared-kernel path out of the container. The
	// RuntimeClass must already exist on the cluster; tiny doesn't install
	// one. Empty is the cluster's default runtime.
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	// +optional
	RuntimeClassName string `json:"runtimeClassName,omitempty"`
	// IdleSleepMinutes puts the session to sleep after this many minutes of
	// waiting for a message: its pod scales itself to zero, keeping the
	// workspace and transcript, and the next message wakes it. Unset is
	// DefaultIdleSleepMinutes; 0 never sleeps. A session with schedules
	// stays awake, since its pod's clock sends them.
	// +kubebuilder:validation:Minimum=0
	// +optional
	IdleSleepMinutes *int32 `json:"idleSleepMinutes,omitempty"`
	// Inbox is the durable mailbox: messages for the agent, appended by
	// humans (the fleet screen's m key) and delivered into the agent's
	// prompt by its own pod — surviving restarts, usage-limit pauses, and
	// everything between. Delivered entries are pruned by the writer.
	// +optional
	Inbox []InboxMessage `json:"inbox,omitempty"`
	// Schedules are messages the session's own pod types into the agent
	// on a clock: daily at a time, or every so many minutes. A schedule
	// due mid-turn goes when the turn ends; one missed while the session
	// rested goes once when it wakes.
	// +kubebuilder:validation:MaxItems=20
	// +optional
	Schedules []Schedule `json:"schedules,omitempty"`
	// MCPServers are extra MCP servers the agent registers next to tiny's
	// own. Reaches the entrypoint as TINY_MCP_CONFIG (claude) and
	// TINY_CODEX_MCP_ARGS (codex). A session created in a greenhouse or
	// project that lists servers for every helper starts with those too.
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=16
	// +optional
	MCPServers []MCPServer `json:"mcpServers,omitempty"`
	// NodeSelector pins the session pod to matching nodes — a dedicated
	// node pool for browser or build sessions, say. Copied to the pod as is.
	// +kubebuilder:validation:MaxProperties=8
	// +optional
	NodeSelector map[string]string `json:"nodeSelector,omitempty"`
	// Tolerations let the session pod onto tainted nodes; together with
	// NodeSelector they keep heavy sessions on their own pool and
	// everything else off it. Copied to the pod as is.
	// Every toleration names its taint key: a key-less wildcard would let
	// the session onto every tainted pool in the cluster.
	// +kubebuilder:validation:MaxItems=8
	// +kubebuilder:validation:XValidation:rule="self.all(t, has(t.key) && t.key != '')",message="each toleration needs a key; wildcard tolerations are refused"
	// +optional
	Tolerations []corev1.Toleration `json:"tolerations,omitempty"`

	// Playbook is set on the lead session of a playbook run, by the client
	// that started it (a human's credentials). Seats and clients read the
	// roster, the clock and the deciding rule from here.
	// +optional
	Playbook *PlaybookRun `json:"playbook,omitempty"`

	// Owner is the person the session works for. Requests name it so the
	// other side knows whose agent is asking.
	// +optional
	Owner string `json:"owner,omitempty"`
	// Collaboration says whether other sessions may send this one
	// requests, and what it is for.
	// +optional
	Collaboration *Collaboration `json:"collaboration,omitempty"`
}

// Collaboration is a session's standing offer to take requests.
type Collaboration struct {
	// Open lets other sessions send this one requests.
	// +optional
	Open bool `json:"open,omitempty"`
	// About says what the session can be asked for.
	// +optional
	// +kubebuilder:validation:MaxLength=1000
	About string `json:"about,omitempty"`
}

// MCPServer is an extra MCP server the agent registers next to tiny's own.
// Values are patterned to exclude whitespace, quotes and backslashes: they
// are rendered into env vars and codex -c overrides without escaping.
// +kubebuilder:validation:XValidation:rule="has(self.url) != has(self.command)",message="set exactly one of url or command"
// +kubebuilder:validation:XValidation:rule="self.name != 'tiny'",message="the name tiny is reserved for the built-in server"
// +kubebuilder:validation:XValidation:rule="!has(self.args) || has(self.command)",message="args requires command"
type MCPServer struct {
	// +kubebuilder:validation:Pattern=`^[a-z][a-z0-9-]{0,31}$`
	Name string `json:"name"`
	// HTTP endpoint. Mutually exclusive with Command.
	// +kubebuilder:validation:Pattern=`^https?://[^\s"'\\]+$`
	// +optional
	URL string `json:"url,omitempty"`
	// Stdio server started inside the agent container.
	// +kubebuilder:validation:Pattern=`^[^\s"'\\]+$`
	// +optional
	Command string `json:"command,omitempty"`
	// +kubebuilder:validation:items:Pattern=`^[^\s"'\\]+$`
	// +optional
	Args []string `json:"args,omitempty"`
}

// InboxMessage is one undelivered line for the agent.
type InboxMessage struct {
	ID   string `json:"id"`
	Text string `json:"text"`
	// Queued waits for the agent's turn to end instead of reaching it
	// mid-turn; queued messages go one per turn, oldest first.
	// +optional
	Queued bool `json:"queued,omitempty"`
}

// Schedule is one recurring message. Set At (with Days to pick weekdays)
// or EveryMinutes, not both.
type Schedule struct {
	// +kubebuilder:validation:MinLength=1
	ID string `json:"id"`
	// +kubebuilder:validation:MinLength=1
	Text string `json:"text"`
	// At is a time of day, "15:04", in TZ.
	// +kubebuilder:validation:Pattern=`^([01][0-9]|2[0-3]):[0-5][0-9]$`
	// +optional
	At string `json:"at,omitempty"`
	// Days limits At to these weekdays, 0 Sunday to 6 Saturday; empty is
	// every day.
	// +kubebuilder:validation:items:Minimum=0
	// +kubebuilder:validation:items:Maximum=6
	// +optional
	Days []int `json:"days,omitempty"`
	// EveryMinutes repeats the message this many minutes apart.
	// +kubebuilder:validation:Minimum=15
	// +optional
	EveryMinutes int `json:"everyMinutes,omitempty"`
	// TZ is the IANA time zone At is read in; empty is UTC.
	// +optional
	TZ string `json:"tz,omitempty"`
	// Paused keeps the schedule without sending it.
	// +optional
	Paused bool `json:"paused,omitempty"`
}

// SessionResources is the deliberately small resource ask: one CPU figure,
// one memory figure. Requests carry both; memory is also the limit so a
// runaway build OOMs its own session instead of the node.
type SessionResources struct {
	// +optional
	CPU string `json:"cpu,omitempty"`
	// +optional
	Memory string `json:"memory,omitempty"`
}

// SessionPhase is the coarse state a screen sorts by.
// +kubebuilder:validation:Enum=Pending;Running;Done;Failed
type SessionPhase string

// Session phases.
const (
	SessionRunning SessionPhase = "Running"
	SessionDone    SessionPhase = "Done"
	SessionFailed  SessionPhase = "Failed"
)

// SessionStatus is what the controller observed.
type SessionStatus struct {
	// Phase mirrors the workload's coarse state.
	// +optional
	Phase SessionPhase `json:"phase,omitempty"`
	// Pod running the session, when one exists.
	// +optional
	Pod string `json:"pod,omitempty"`
	// Message says why, when a phase needs explaining.
	// +optional
	Message string `json:"message,omitempty"`
	// Title is the agent's own running description of what it is doing —
	// the living counterpart to spec.task, which never changes after birth.
	// Written by the session's sidecar via the set_title tool.
	// +optional
	Title string `json:"title,omitempty"`
	// ConversationName is the name the agent gave its conversation: the
	// one set with /rename, else the title Claude Code generates. Read from
	// the transcript by the Stop hook every turn. A name the operator gives
	// in an app lives in the DisplayNameAnnotation and wins over it.
	// +optional
	ConversationName string `json:"conversationName,omitempty"`
	// Activity is the tail of the agent's most recent turn, refreshed by
	// the Stop hook on every turn end — the always-actual line a fleet
	// screen shows. Title is intent; Activity is now.
	// +optional
	Activity string `json:"activity,omitempty"`
	// Turn says whether the agent is mid-turn (busy) or has finished its
	// turn and waits for a message (idle). Written by the sidecar from the
	// agent's hooks; empty for an agent without them. Running alone cannot
	// tell the two apart: the pod runs either way.
	// +optional
	// +kubebuilder:validation:Enum=busy;idle
	Turn string `json:"turn,omitempty"`
	// Asleep is set by the session's own pod when it scaled itself to zero
	// after IdleSleepMinutes of waiting. The next message wakes it; the new
	// pod clears it.
	// +optional
	Asleep bool `json:"asleep,omitempty"`
	// InboxWait says why a message in the inbox hasn't been typed into the
	// agent yet, written by the session's own pod when the reason changes
	// and cleared once nothing waits. Absent means nothing is held up, or a
	// pod too old to say.
	// +optional
	InboxWait *InboxWait `json:"inboxWait,omitempty"`
	// Usage is the agent container's own accounting, self-reported from its
	// cgroup every ~30s — no metrics-server, no cluster-scoped RBAC.
	// +optional
	Usage *SessionUsage `json:"usage,omitempty"`
	// Shown lists the files the agent put in front of the operator with
	// the show_user tool, oldest first, at most MaxShown. Only the path is
	// recorded: the file stays in the pod, and a client reads it from
	// there when the operator opens it.
	// +optional
	// +kubebuilder:validation:MaxItems=20
	Shown []ShownFile `json:"shown,omitempty"`
	// Sent holds the messages this session sent to other sessions with
	// the session_send tool, newest last, at most MaxSent. A session
	// writes only its own status, so it can't touch another session: each
	// recipient's pod reads the sent lists for messages to it and delivers
	// them, marked as coming from another agent rather than the operator.
	// +optional
	// +kubebuilder:validation:MaxItems=20
	Sent []PeerMessage `json:"sent,omitempty"`
	// Verdict is this session's vote when it is a seat in a playbook run.
	// +optional
	Verdict *Verdict `json:"verdict,omitempty"`
	// Run is the lead's state of its playbook run.
	// +optional
	Run *RunState `json:"run,omitempty"`
	// RunSent counts the messages this session sent inside its run.
	// +optional
	RunSent int32 `json:"runSent,omitempty"`
}

// PeerMessage is one message from a session to another.
type PeerMessage struct {
	// ID is unique among the sender's sent messages.
	// +kubebuilder:validation:Pattern=`^[a-z0-9][a-z0-9-]{0,62}$`
	ID string `json:"id"`
	// To is the recipient session's name.
	// +kubebuilder:validation:Pattern=`^[a-z0-9][a-z0-9.-]{0,252}$`
	To string `json:"to"`
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=8000
	Text string `json:"text"`
	// InReplyTo is the ID of the recipient's message this answers, when it
	// is a reply.
	// +optional
	// +kubebuilder:validation:Pattern=`^[a-z0-9][a-z0-9-]{0,62}$`
	InReplyTo string      `json:"inReplyTo,omitempty"`
	At        metav1.Time `json:"at"`
}

// PlaybookRun is one run of a playbook, as its starter approved it.
type PlaybookRun struct {
	// Name of the playbook.
	// +kubebuilder:validation:MaxLength=40
	Name string `json:"name"`
	// Input the run is about: a PR reference or text.
	// +kubebuilder:validation:MaxLength=8000
	// +optional
	Input string `json:"input,omitempty"`
	// Definition is the playbook source as resolved when the run started.
	// +kubebuilder:validation:MaxLength=64000
	// +optional
	Definition string `json:"definition,omitempty"`
	// StartedAt starts the run's clock.
	StartedAt metav1.Time `json:"startedAt"`
	// MaxMinutes is the hard stop, counted from StartedAt.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=1440
	MaxMinutes int32 `json:"maxMinutes"`
	// Quorum is how many votes the winning option needs.
	// +kubebuilder:validation:Minimum=1
	Quorum int32 `json:"quorum"`
	// Rounds of rebuttal the playbook allows.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=3
	// +optional
	Rounds int32 `json:"rounds,omitempty"`
	// Seats of the run, agents and people.
	// +kubebuilder:validation:MaxItems=12
	// +optional
	Seats []RunSeat `json:"seats,omitempty"`
	// Result is the final count, written by the client that cleans the run
	// up before it deletes the seats and their questions.
	// +optional
	Result *RunResult `json:"result,omitempty"`
}

// RunResult is a finished run's count, kept after its seats are gone.
type RunResult struct {
	// +optional
	Votes map[string]int32 `json:"votes,omitempty"`
	// +optional
	Decided bool `json:"decided,omitempty"`
	// +kubebuilder:validation:MaxLength=64
	// +optional
	Decision string `json:"decision,omitempty"`
	// +kubebuilder:validation:MaxItems=12
	// +optional
	Seats []SeatOutcome `json:"seats,omitempty"`
	At    metav1.Time   `json:"at"`
}

// SeatOutcome is one seat in a kept result.
type SeatOutcome struct {
	Name string `json:"name"`
	// +optional
	Role string `json:"role,omitempty"`
	// +optional
	Agent string `json:"agent,omitempty"`
	// +optional
	Model string `json:"model,omitempty"`
	// +optional
	Human bool   `json:"human,omitempty"`
	State string `json:"state"`
	// +optional
	Decision string `json:"decision,omitempty"`
	// +optional
	Confidence int32 `json:"confidence,omitempty"`
	// +optional
	Weight int32 `json:"weight,omitempty"`
	// +optional
	By string `json:"by,omitempty"`
}

// RunSeat is one vote in a run: an agent session or a teammate's question.
type RunSeat struct {
	// Name of the seat's session, or of its question for a human seat.
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`
	// Role in the playbook, e.g. reviewer.
	// +kubebuilder:validation:MaxLength=40
	Role string `json:"role"`
	// +optional
	Agent string `json:"agent,omitempty"`
	// +optional
	Model string `json:"model,omitempty"`
	// Weight counts as that many votes.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=10
	// +kubebuilder:default=1
	// +optional
	Weight int32 `json:"weight,omitempty"`
	// Human marks a teammate's seat.
	// +optional
	Human bool `json:"human,omitempty"`
	// For names who may take a human seat (usernames or group:<name>).
	// +kubebuilder:validation:MaxItems=20
	// +optional
	For []string `json:"for,omitempty"`
	// ClosesAt is a human seat's deadline.
	// +optional
	ClosesAt *metav1.Time `json:"closesAt,omitempty"`
}

// Verdict is a seat's vote, written by the seat's own pod.
type Verdict struct {
	// +kubebuilder:validation:MaxLength=64
	Decision string `json:"decision"`
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	Confidence int32 `json:"confidence"`
	// +kubebuilder:validation:MaxItems=30
	// +optional
	Findings []Finding `json:"findings,omitempty"`
	// Round the verdict answers; a revision replaces the earlier one.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=3
	// +optional
	Round int32       `json:"round,omitempty"`
	At    metav1.Time `json:"at"`
}

// Finding is one problem a seat found.
type Finding struct {
	// +kubebuilder:validation:MaxLength=512
	// +optional
	File string `json:"file,omitempty"`
	// +optional
	Line int32 `json:"line,omitempty"`
	// +kubebuilder:validation:MaxLength=2000
	Problem string `json:"problem"`
}

// RunState is the lead's own account of its run. Clients recompute the
// tally from the seats; this is narration plus the outcome.
type RunState struct {
	// +optional
	Round int32 `json:"round,omitempty"`
	// +kubebuilder:validation:Enum="";decided;no-decision;timeout
	// +optional
	Outcome string `json:"outcome,omitempty"`
	// +kubebuilder:validation:MaxLength=64
	// +optional
	Decision string `json:"decision,omitempty"`
	// +kubebuilder:validation:MaxLength=8000
	// +optional
	Summary string `json:"summary,omitempty"`
	// +kubebuilder:validation:MaxLength=8000
	// +optional
	Comment string `json:"comment,omitempty"`
}

// MaxSent is how many sent messages a session keeps in its status.
const MaxSent = 20

// DefaultIdleSleepMinutes is how long a session waits for a message
// before it sleeps, when its spec does not say.
const DefaultIdleSleepMinutes = 30

// InboxWait is why inbox messages are waiting, and since when.
type InboxWait struct {
	// Reason: starting (the agent's prompt isn't up yet), busy (a queued
	// message waits for the turn to end), approval (the agent's own
	// approval prompt is open; typing would answer it), input (its input
	// box holds text that couldn't be cleared).
	// +kubebuilder:validation:Enum=starting;busy;approval;input
	Reason string `json:"reason"`
	// Since is when this reason began.
	Since metav1.Time `json:"since"`
}

// Reasons a message waits in the inbox (InboxWait.Reason).
const (
	InboxWaitStarting = "starting"
	InboxWaitBusy     = "busy"
	InboxWaitApproval = "approval"
	InboxWaitInput    = "input"
)

// MaxShown is how many show_user entries a session keeps.
const MaxShown = 20

// ShownFile is one file the agent showed the operator.
type ShownFile struct {
	// Path is the file's absolute path inside the agent container.
	// +kubebuilder:validation:MaxLength=1024
	Path string `json:"path"`
	// Caption says what the file is and why it matters.
	// +kubebuilder:validation:MaxLength=500
	// +optional
	Caption string `json:"caption,omitempty"`
	// At is when it was shown.
	At metav1.Time `json:"at"`
}

// SessionUsage is a point-in-time reading, human units.
type SessionUsage struct {
	// +optional
	CPU string `json:"cpu,omitempty"`
	// +optional
	Memory string `json:"memory,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Title",type=string,JSONPath=`.status.title`
// +kubebuilder:printcolumn:name="Task",type=string,JSONPath=`.spec.task`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// Session is one coding-agent session running as a workload: a pod holding
// the agent and its MCP sidecar, and a persistent workspace that outlives the
// pod so the session resumes where it stopped.
type Session struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   SessionSpec   `json:"spec,omitempty"`
	Status SessionStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// SessionList contains a list of Session.
type SessionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Session `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &Session{}, &SessionList{})
		return nil
	})
}

// The values of SessionStatus.Turn.
const (
	TurnBusy = "busy"
	TurnIdle = "idle"
)
