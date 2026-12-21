/*
Package sessions is the client side of the session runtime: list what runs,
see who needs a human, answer, start, attach. The TUI and the CLI commands
are thin skins over this.
*/
package sessions

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/actions"
	"github.com/tiny-systems/tiny/internal/addons"
	"github.com/tiny-systems/tiny/internal/kube"
	"github.com/tiny-systems/tiny/internal/roles"
	"github.com/tiny-systems/tiny/internal/settings"
	"github.com/tiny-systems/tiny/internal/workload"
)

// Version is the CLI's build stamp, shown on the fleet screen so a stale
// binary identifies itself.
// (set by the CLI; empty in tests)

// Target names the cluster this store talks to, for screens and prompts.
func (s *Store) Target() string {
	raw := s.Kube.ContextName + "/" + s.Kube.Namespace
	if s.Kube.ContextName == "" {
		raw = s.Kube.Namespace
	}
	// A profile names the target but never hides it — the raw
	// context/namespace stays visible beside the name.
	if s.Profile != "" {
		return s.Profile + " · " + raw
	}
	return raw
}

// Row is one line of the fleet screen: a session joined with its open
// question, if any.
type Row struct {
	Name   string
	Parent string // spawning session, when this one was born via session_create
	// Channel is the helper's home channel; "" for a direct helper.
	Channel string
	Depth   int // 0 for roots; children indent under their parent
	Phase   string
	Title   string // the agent's declared intent (status.title)
	// DisplayName is what to call the session: the operator's own name for it
	// (DisplayNameAnnotation), else the agent's name for its conversation
	// (status.conversationName). Empty when neither exists yet.
	DisplayName string
	Activity    string // the agent's latest turn tail (status.activity) — always current
	Turn        string // "busy" mid-turn, "idle" when it waits for a message, "" when unknown
	CPU         string // self-reported cgroup sample
	Mem         string
	Message     string // status.message — why a session is stuck, when it is
	Task        string
	Agent       string // claude, codex, gemini, command ("" is claude)
	Pod         string
	Age         time.Duration
	Question    *agentsv1.Question // open (unanswered) question, newest wins
	Paused      bool               // workload scaled to zero on purpose
	// Asleep is a session whose pod scaled itself to zero after waiting
	// idle; the next message wakes it.
	Asleep bool
	// Waking is an asleep session whose new pod is up but whose agent is
	// not ready for input yet: the slow first reply after a sleep.
	Waking bool
	// Command marks a command session (agent "command"); Exit is its exit
	// code once the command has finished.
	Command bool
	Exit    *int
	// Shown is what the agent put in front of the operator (show_user),
	// oldest first.
	Shown []agentsv1.ShownFile
	// InboxWait is why a message in its inbox hasn't gone in yet, nil when
	// nothing is held up (status.inboxWait).
	InboxWait *agentsv1.InboxWait
	// Headless is a run-once helper: one turn of claude -p, no messages.
	Headless bool
	// Owner is the person the session works for; CollabOpen and About are
	// its standing offer to take requests.
	Owner      string
	CollabOpen bool
	About      string
	// OldSidecar is a helper whose running pod has another tiny-mcp than
	// the one this greenhouse records (helperSidecarImage, or a person's
	// sidecarImage): one that was running when the runtime was updated.
	// Its cards can't reach anyone until it restarts, so the app offers
	// "Restart to finish the update". Nothing restarts it by itself.
	OldSidecar bool
}

// NeedsHuman reports whether the row should wear the amber mark.
func (r Row) NeedsHuman() bool { return r.Question != nil }

// Glyph is the row's one-character state.
func (r Row) Glyph() string {
	switch {
	case r.NeedsHuman():
		return "✳"
	case r.Paused:
		return "⏸"
	case r.Asleep:
		return "☾"
	case r.Waking:
		return "◌"
	case r.Phase == string(agentsv1.SessionRunning):
		return "●"
	case r.Phase == string(agentsv1.SessionDone):
		return "✓"
	case r.Phase == string(agentsv1.SessionFailed):
		return "✗"
	default:
		return "◌"
	}
}

// Store reads and writes the runtime's objects.
type Store struct {
	Kube    *kube.Client
	Version string
	// Profile is the named target this store was resolved through, if any
	// — shown beside the raw context/namespace, never instead of it.
	Profile string
	// commands caches command sessions' exit codes for the fleet screen.
	commands commandCache
	// me is who this client is on the cluster, asked once (see Me).
	meMu sync.Mutex
	me   *Identity
	// shipTree replaces shipping a folder into a seat's pod, for tests.
	shipTree func(ctx context.Context, session, dir string) error
}

// Snapshot is one consistent read of the fleet.
type Snapshot struct {
	Rows []Row
	// Unattributed questions — no session to sit under, still someone waiting.
	Loose []agentsv1.Question
}

// Load lists sessions and questions and joins them.
func (s *Store) Load(ctx context.Context) (*Snapshot, error) {
	sessions := &agentsv1.SessionList{}
	if err := s.Kube.Client.List(ctx, sessions, client.InNamespace(s.Kube.Namespace)); err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	questions := &agentsv1.QuestionList{}
	if err := s.Kube.Client.List(ctx, questions, client.InNamespace(s.Kube.Namespace)); err != nil {
		return nil, fmt.Errorf("list questions: %w", err)
	}
	// No manager writes phases anymore: the fleet computes live truth from
	// the pods themselves.
	pods := &corev1.PodList{}
	if err := s.Kube.Client.List(ctx, pods, client.InNamespace(s.Kube.Namespace),
		client.MatchingLabels{appLabelKey: sessionApp}); err != nil {
		return nil, fmt.Errorf("list pods: %w", err)
	}
	live := map[string]*corev1.Pod{}
	for i := range pods.Items {
		p := &pods.Items[i]
		if name := p.Labels[workload.SessionLabel]; name != "" {
			if cur, ok := live[name]; !ok || betterPod(p, cur) {
				live[name] = p
			}
		}
	}
	now := time.Now()
	snap := join(sessions.Items, questions.Items, live, now)
	markOldSidecars(snap.Rows, live, s.recordedSidecar(ctx))
	s.fillCommandResults(ctx, snap.Rows, now)
	return snap, nil
}

// recordedSidecar is the tiny-mcp image this greenhouse's helpers should
// run: a person's override, else the release tiny init recorded. "" when
// neither is there or the settings can't be read: nothing to compare with.
func (s *Store) recordedSidecar(ctx context.Context) string {
	cm := &corev1.ConfigMap{}
	if err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: settings.Name}, cm); err != nil {
		return ""
	}
	if v := cm.Data["sidecarImage"]; v != "" {
		return v
	}
	return cm.Data[settings.KeyHelperSidecar]
}

// markOldSidecars flags each helper whose live pod runs a tiny-mcp other
// than want. A pod with no tiny-mcp, or one on its way out, isn't flagged.
func markOldSidecars(rows []Row, live map[string]*corev1.Pod, want string) {
	if want == "" {
		return
	}
	for i := range rows {
		p := live[rows[i].Name]
		if p == nil || p.DeletionTimestamp != nil {
			continue
		}
		for _, c := range p.Spec.Containers {
			if c.Name == workload.SidecarContainer && c.Image != want {
				rows[i].OldSidecar = true
			}
		}
	}
}

// betterPod says whether p describes the session better than cur. Old
// pods linger: a terminating one during a rollout, and failed ones
// (evicted after a full disk, say) until someone cleans them up. The
// session is the pod that is still alive, and among those the newest.
func betterPod(p, cur *corev1.Pod) bool {
	if a, b := podRank(p), podRank(cur); a != b {
		return a > b
	}
	return p.CreationTimestamp.After(cur.CreationTimestamp.Time)
}

func podRank(p *corev1.Pod) int {
	switch {
	case p.DeletionTimestamp != nil:
		return 0
	case p.Status.Phase == corev1.PodFailed || p.Status.Phase == corev1.PodSucceeded:
		return 1
	default:
		return 2
	}
}

// allContainerStatuses walks init and main containers as one list — the
// stuck reason can hide in either.
func allContainerStatuses(p *corev1.Pod) []corev1.ContainerStatus {
	return append(append([]corev1.ContainerStatus{}, p.Status.InitContainerStatuses...), p.Status.ContainerStatuses...)
}

// livePhase reads a session's coarse state off its pod: the agent
// container is the session.
func livePhase(p *corev1.Pod) (phase, pod, message string) {
	if p == nil {
		return "starting", "", ""
	}
	for _, cs := range allContainerStatuses(p) {
		if w := cs.State.Waiting; w != nil && w.Reason != "" && w.Reason != creatingReason && w.Reason != initingReason {
			msg := w.Reason
			if w.Message != "" {
				msg += ": " + w.Message
			}
			return phaseStuck, p.Name, msg
		}
	}
	for _, cs := range p.Status.ContainerStatuses {
		if cs.Name == agentContainer {
			switch {
			case cs.State.Running != nil && restartLoop(cs, time.Now()):
				msg := strings.TrimPrefix(strings.TrimSpace(cs.LastTerminationState.Terminated.Message), "tiny: ")
				return phaseStuck, p.Name, "Keeps restarting: " + msg
			case cs.State.Running != nil:
				return string(agentsv1.SessionRunning), p.Name, ""
			case cs.State.Terminated != nil && cs.State.Terminated.ExitCode != 0:
				return "Failed", p.Name, strings.TrimSpace(cs.State.Terminated.Message)
			}
		}
	}
	if p.Status.Phase == corev1.PodPending {
		for _, c := range p.Status.Conditions {
			if c.Type == corev1.PodScheduled && c.Status != corev1.ConditionTrue {
				return "pending", p.Name, c.Message
			}
		}
	}
	return strings.ToLower(string(p.Status.Phase)), p.Name, ""
}

// restartLoop is an agent that keeps exiting on an error it explained
// (a handoff that never came, say) and being started again. It runs for
// minutes between exits, so Kubernetes never calls it a crash loop and the
// session would look like it works.
func restartLoop(cs corev1.ContainerStatus, now time.Time) bool {
	t := cs.LastTerminationState.Terminated
	return cs.RestartCount >= 2 && t != nil && t.ExitCode != 0 &&
		strings.TrimSpace(t.Message) != "" && now.Sub(t.FinishedAt.Time) < restartLoopWindow
}

// restartLoopWindow is how long after its last error exit a restarted
// agent still counts as looping.
const restartLoopWindow = 15 * time.Minute

// phaseStuck is a session whose pod cannot get going.
const phaseStuck = "stuck"

// join builds the screen's truth from the two lists. Exposed for tests.
func join(sessions []agentsv1.Session, questions []agentsv1.Question, live map[string]*corev1.Pod, now time.Time) *Snapshot {
	open := map[string]*agentsv1.Question{}
	var loose []agentsv1.Question
	for i := range questions {
		q := questions[i]
		if q.Answered() {
			continue
		}
		name := q.Spec.Session.Name
		if name == "" {
			loose = append(loose, q)
			continue
		}
		prev, ok := open[name]
		if !ok || q.CreationTimestamp.After(prev.CreationTimestamp.Time) {
			open[name] = &questions[i]
		}
	}

	snap := &Snapshot{Loose: loose}
	for i := range sessions {
		se := sessions[i]
		phase, podName, message := livePhase(live[se.Name])
		// A session whose workload is gone keeps whatever phase its status
		// recorded (Done, Failed) instead of looking forever-starting.
		if live[se.Name] == nil && se.Status.Phase != "" {
			phase = string(se.Status.Phase)
		}
		// Asleep until the new pod's agent clears the mark; while that pod
		// is up but the agent isn't, the session is waking.
		asleep := se.Status.Asleep && se.Annotations[PausedAnnotation] != trueWord
		waking := asleep && live[se.Name] != nil && live[se.Name].DeletionTimestamp == nil
		snap.Rows = append(snap.Rows, Row{
			Name:        se.Name,
			Parent:      se.Labels["tinysystems.io/parent"],
			Channel:     se.Labels[workload.ChannelLabel],
			Phase:       phase,
			Title:       se.Status.Title,
			DisplayName: humanName(&se),
			Activity:    se.Status.Activity,
			Turn:        se.Status.Turn,
			Message:     message,
			Task:        se.Spec.Task,
			CPU: func() string {
				if se.Status.Usage != nil {
					return se.Status.Usage.CPU
				}
				return ""
			}(),
			Mem: func() string {
				if se.Status.Usage != nil {
					return se.Status.Usage.Memory
				}
				return ""
			}(),
			Pod:        podName,
			Age:        now.Sub(se.CreationTimestamp.Time),
			Question:   open[se.Name],
			Shown:      se.Status.Shown,
			InboxWait:  se.Status.InboxWait,
			Paused:     se.Annotations[PausedAnnotation] == trueWord,
			Asleep:     asleep && !waking,
			Waking:     waking,
			Command:    se.Spec.Agent == commandAgent,
			Headless:   se.Spec.Headless,
			Agent:      se.Spec.Agent,
			Owner:      se.Spec.Owner,
			CollabOpen: se.Spec.Collaboration != nil && se.Spec.Collaboration.Open,
			About: func() string {
				if se.Spec.Collaboration != nil {
					return se.Spec.Collaboration.About
				}
				return ""
			}(),
		})
	}
	// Creation order, oldest first: rows never jump when a question arrives
	// or ages shift — the ✳ glyph is the attention signal, position is not.
	slices.SortStableFunc(snap.Rows, func(a, b Row) int {
		switch {
		case a.Age > b.Age:
			return -1
		case a.Age < b.Age:
			return 1
		}
		return 0
	})
	snap.Rows = treeOrder(snap.Rows)
	return snap
}

// treeOrder keeps the needs-first sort for roots but tucks each child under
// its parent, one level deep — the spawn tree reads as a tree. A child whose
// parent is gone is shown as a root.
func treeOrder(rows []Row) []Row {
	children := map[string][]Row{}
	byName := map[string]bool{}
	for _, r := range rows {
		byName[r.Name] = true
	}
	var roots []Row
	for _, r := range rows {
		if r.Parent != "" && byName[r.Parent] {
			children[r.Parent] = append(children[r.Parent], r)
			continue
		}
		roots = append(roots, r)
	}
	out := make([]Row, 0, len(rows))
	for _, r := range roots {
		out = append(out, r)
		for _, c := range children[r.Name] {
			c.Depth = 1
			out = append(out, c)
		}
	}
	return out
}

// Answer resolves a question — and when the question carries an action and
// the answer allows it, THIS client performs the act with the answerer's
// own credentials: approval and execution are one gesture, audited as the
// human who made it. The empty answer is refused so a slip of the enter
// key cannot resolve someone's gate with nothing.
func (s *Store) Answer(ctx context.Context, questionName, answer string) error {
	if answer == "" {
		return fmt.Errorf("an empty answer resolves nothing")
	}
	q := &agentsv1.Question{}
	if err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: questionName}, q); err != nil {
		return fmt.Errorf("get question %s: %w", questionName, err)
	}
	id, err := s.Me(ctx)
	if err != nil {
		return err
	}
	if !id.Matches(q.Spec.For) {
		return fmt.Errorf("this question is for %s; you're signed in as %s", strings.Join(q.Spec.For, ", "), id.Username)
	}
	if q.Answered() {
		return fmt.Errorf("question %s was already answered (%q by %s)", q.Name, q.Status.Answer, orDefault(q.Status.AnsweredBy, "someone"))
	}
	if q.Spec.Action != nil {
		if err := s.VerifyCard(ctx, q); err != nil {
			return err
		}
	}
	// Claim the card first: once the answer is on it, no other client can
	// answer it, so an action runs once however many people press allow.
	now := metav1.Now()
	q.Status.Answer = answer
	q.Status.AnsweredAt = &now
	q.Status.AnsweredBy = id.Username
	if err := s.Kube.Client.Status().Update(ctx, q); err != nil {
		if apierrors.IsConflict(err) {
			return fmt.Errorf("question %s was answered by someone else just now", q.Name)
		}
		return err
	}
	// The action and its record outlive the caller's deadline (a screen's
	// few seconds, a run's PR fetch): an action half done and never
	// recorded would leave the agent waiting forever.
	bg := context.WithoutCancel(ctx)
	sendRequest := q.Spec.Action != nil && q.Spec.Action.Type == agentsv1.ActionSendRequest
	if q.Spec.Action != nil && !q.Status.ActionDone {
		result := "denied"
		switch {
		case sendRequest:
			// A request draft's every answer means something: a label,
			// the person's own words, or "don't send".
			actx, cancel := context.WithTimeout(bg, 5*time.Minute)
			var err error
			result, err = s.sendRequestMessage(actx, q, answer)
			cancel()
			if err != nil {
				result = "action failed: " + err.Error()
			}
		case agentsv1.AllowsAction(answer):
			actx, cancel := context.WithTimeout(bg, 30*time.Minute)
			var handled bool
			var err error
			result, handled, err = s.runAction(actx, q)
			if !handled {
				result, err = actions.Execute(actx, s.Kube.Client, q)
			}
			cancel()
			if err != nil {
				// The agent must hear the failure, not wait forever.
				result = "action failed: " + err.Error()
			}
		}
		if err := s.recordResult(bg, q, result); err != nil {
			return fmt.Errorf("the action ran but its result couldn't be recorded: %w", err)
		}
	}
	ctx = bg
	// The blocked tool call that raised this card may be long dead (pod
	// replaced, MCP client gave up) — an answer delivered only through it
	// can vanish silently. The inbox is the durable second copy: the agent
	// reads it in its prompt even when nothing was left listening.
	// A permission card's answer is typed into the agent's own prompt by
	// its watcher; a copy in the inbox would arrive later as a message.
	// A request draft tells its session itself, in one line.
	if session := q.Spec.Session.Name; session != "" && q.Spec.Reason != reasonPermission && !sendRequest {
		msg := fmt.Sprintf("Answer to your question %q (%s): %s",
			q.Name, firstLine(q.Spec.Text), answer)
		if q.Status.Result != "" && q.Status.Result != answer {
			msg += "\nResult: " + q.Status.Result
		}
		_ = s.SendText(ctx, session, msg) // best effort; the card itself is resolved
	}
	return nil
}

// recordResult writes an answered question's result, once.
func (s *Store) recordResult(ctx context.Context, q *agentsv1.Question, result string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cur := &agentsv1.Question{}
		if err := s.Kube.Client.Get(ctx, client.ObjectKeyFromObject(q), cur); err != nil {
			return err
		}
		if cur.Status.ActionDone {
			return nil
		}
		cur.Status.Result, cur.Status.ActionDone = result, true
		if err := s.Kube.Client.Status().Update(ctx, cur); err != nil {
			return err
		}
		q.Status = cur.Status
		return nil
	})
}

// firstLine trims a question to something an inbox line can carry.
func firstLine(text string) string {
	if i := strings.IndexByte(text, '\n'); i > 0 {
		text = text[:i]
	}
	if len(text) > 80 {
		text = text[:80] + "…"
	}
	return text
}

// CreateOpts is everything a new session can be born with.
type CreateOpts struct {
	Name   string
	Task   string
	Repo   string
	Image  string
	Agent  string // claude (default), codex or gemini
	Model  string // agent-specific model override
	CPU    string
	Memory string
	User   int64
	// Unconfined lifts the container hardening for images that need
	// user namespaces or setuid helpers (rootless buildah).
	Unconfined bool
	// RuntimeClass runs the session under a sandboxed runtime the cluster
	// provides (gVisor, Kata). Empty takes the namespace default (tiny
	// sandbox); workload.NoRuntimeClass opts out of it.
	RuntimeClass string
	// EnvSecret names a secret (labeled for this session) whose keys land
	// in the agent's env — the Actions job token path.
	EnvSecret string
	// Handoff marks the session as receiving a laptop session's workspace
	// and transcript after start — the entrypoint waits for them.
	Handoff bool
	// Command makes a command session: no agent, the entrypoint runs this
	// argv once (Agent must be empty or "command").
	Command []string
	// MCPServers are extra MCP servers the agent registers next to tiny's.
	// The greenhouse's and the channel's servers for every helper are
	// added to them (one of the same name here wins).
	MCPServers []agentsv1.MCPServer
	// MCPSkip names greenhouse or channel servers this session goes
	// without.
	MCPSkip []string
	// IdleSleep is minutes of waiting before the session sleeps; nil is
	// the default, 0 never.
	IdleSleep *int32
	// Channel makes the session a helper in that channel: it is labeled
	// with it and its task starts with the channel's brief. A missing or
	// archived channel refuses the create.
	Channel string
	// Labels and Annotations go on the Session (playbook runs tie their
	// sessions together with them).
	Labels      map[string]string
	Annotations map[string]string
	// Playbook makes the session the lead of a playbook run.
	Playbook *agentsv1.PlaybookRun
	// AllowHosts adds the hosts the agent needs to the namespace's
	// allow-list when it lacks them; otherwise Create refuses with a
	// *MissingHostsError naming them.
	AllowHosts bool
	// Headless runs the task as one turn of claude -p and finishes on its
	// own (a run-once helper): nobody can message it. Claude only, and it
	// needs a task.
	Headless bool
	// Owner is the person the session works for; empty is whoever this
	// client is (Me).
	Owner string
}

// serviceAccountPrefix starts every service account's username.
const serviceAccountPrefix = "system:serviceaccount:"

// headlessPruned words the refusal of a runtime too old for headless the
// way the app and CLI say it; any other refusal is returned as it is.
func headlessPruned(want agentsv1.SessionSpec, se *agentsv1.Session, err error) error {
	if want.Headless && !se.Spec.Headless && strings.Contains(err.Error(), "dropped: headless. ") {
		return errors.New("this greenhouse's runtime predates run-once helpers; update its runtime (tiny init, or Update runtime in the app), then try again")
	}
	return err
}

// checkHeadless refuses a run-once helper that can't be one: it needs a
// task, and only Claude Code runs a turn of claude -p.
func checkHeadless(o CreateOpts) error {
	switch {
	case !o.Headless:
		return nil
	case len(o.Command) > 0:
		return errors.New("a command session already runs once; drop --headless")
	case o.Agent != "" && o.Agent != workload.AgentClaude:
		return fmt.Errorf("only Claude Code helpers can run once (claude -p); %s can't", o.Agent)
	case strings.TrimSpace(o.Task) == "":
		return errors.New("a headless helper needs a task: it runs once and can't be messaged")
	}
	return nil
}

// defaultOwner is who a new helper works for when the caller names
// nobody: a member owns what she creates; a service account (a runner, a
// CI job) is no person, so its helpers go to the greenhouse's owner, whose
// cards they hold; anyone else owns what they create. Best effort: a
// client that can't tell who it is still creates the helper, unowned, and
// the next tiny init gives it to the greenhouse's owner.
func (s *Store) defaultOwner(ctx context.Context) string {
	id, err := s.Me(ctx)
	if err != nil {
		return ""
	}
	if !roles.IsMember(id.Username) && strings.HasPrefix(id.Username, serviceAccountPrefix) {
		owner, _ := s.GreenhouseOwner(ctx)
		return owner
	}
	return id.Username
}

// inChannel readies a create in a channel: the task starts with its brief,
// the session carries its label, and its MCP servers come back for the
// session to inherit. A missing or archived channel refuses the create.
func (s *Store) inChannel(ctx context.Context, o CreateOpts) (CreateOpts, []agentsv1.MCPServer, error) {
	if o.Channel == "" {
		return o, nil, nil
	}
	ch, err := s.channel(ctx, o.Channel)
	if err != nil {
		return o, nil, err
	}
	// No task means the helper waits for a person: an empty "Your
	// task:" would start it working on nothing.
	if strings.TrimSpace(o.Task) != "" {
		o.Task = ChannelBrief(*ch) + o.Task
	}
	o.Labels = maps.Clone(o.Labels)
	if o.Labels == nil {
		o.Labels = map[string]string{}
	}
	o.Labels[workload.ChannelLabel] = o.Channel
	return o, ch.Spec.MCPServers, nil
}

func (s *Store) Create(ctx context.Context, o CreateOpts) (*agentsv1.Session, error) {
	o, channelMCP, err := s.inChannel(ctx, o)
	if err != nil {
		return nil, err
	}
	se := &agentsv1.Session{
		ObjectMeta: metav1.ObjectMeta{Namespace: s.Kube.Namespace},
		Spec:       agentsv1.SessionSpec{Task: o.Task, Repo: o.Repo, Image: o.Image, Agent: o.Agent, Model: o.Model},
	}
	if err := checkHeadless(o); err != nil {
		return nil, err
	}
	se.Spec.Headless = o.Headless
	if len(o.Command) > 0 {
		if o.Agent != "" && o.Agent != commandAgent {
			return nil, fmt.Errorf("a command session runs no agent; drop --agent %s", o.Agent)
		}
		se.Spec.Agent, se.Spec.Command = commandAgent, o.Command
	}
	se.Labels = maps.Clone(o.Labels)
	se.Annotations = maps.Clone(o.Annotations)
	if se.Annotations == nil {
		se.Annotations = map[string]string{}
	}
	if o.Handoff {
		se.Annotations[workload.HandoffAnnotation] = trueWord
	}
	se.Spec.Playbook = o.Playbook
	if o.CPU != "" || o.Memory != "" {
		se.Spec.Resources = &agentsv1.SessionResources{CPU: o.CPU, Memory: o.Memory}
	}
	if o.User > 0 {
		se.Spec.User = &o.User
	}
	// A member's helper starts only with no secret in it, and with the
	// greenhouse's own settings: she writes none of them.
	me, member := s.callerIsMember(ctx)
	if member {
		if err := s.checkMemberCreate(ctx, me, o, se); err != nil {
			return nil, err
		}
		o.AllowHosts = false
	}
	se.Spec.Unconfined = o.Unconfined
	se.Spec.RuntimeClassName = o.RuntimeClass
	se.Spec.IdleSleepMinutes = o.IdleSleep
	if err := s.withInheritedMCP(ctx, se, o, channelMCP); err != nil {
		return nil, err
	}
	se.Spec.Owner = o.Owner
	if se.Spec.Owner == "" {
		se.Spec.Owner = s.defaultOwner(ctx)
	}
	name, generate, err := s.newHelperName(ctx, o.Name, me, member)
	if err != nil {
		return nil, err
	}
	se.Name, se.GenerateName = name, generate
	if o.EnvSecret != "" {
		se.Annotations["tinysystems.io/env-secret"] = o.EnvSecret
	}
	if len(se.Annotations) == 0 {
		se.Annotations = nil
	}
	if se.Spec.Agent == workload.AgentGemini && !member {
		if err := s.keepGeminiKeyOut(ctx); err != nil {
			return nil, err
		}
	}
	if se.Spec.Agent != commandAgent {
		if err := s.allowAgentHosts(ctx, se.Spec.Agent, o.AllowHosts); err != nil {
			return nil, err
		}
	}
	if err := workload.ApplyDefaultRuntimeClass(ctx, s.Kube.Client, se); err != nil {
		return nil, err
	}
	want := *se.Spec.DeepCopy()
	// The owner is advisory: a greenhouse whose CRD predates it (no tiny
	// init since) drops it, and the session starts unowned, as sessions
	// did before requests. Never a reason to refuse.
	want.Owner = ""
	if err := s.Kube.Client.Create(ctx, se); err != nil {
		return nil, err
	}
	if err := workload.RefuseIfPruned(ctx, s.Kube.Client, want, se); err != nil {
		// The one field an older runtime drops here is headless: say what
		// to do in the words the app and CLI use.
		return nil, headlessPruned(want, se, err)
	}
	// No manager exists: the creator materialises the workload, and the
	// ownerRef ties its lifetime to the Session CR.
	if err := workload.EnsureNew(ctx, s.Kube.Client, se, false); err != nil {
		if errors.Is(err, workload.ErrNotThisHelpers) {
			// Something under its name it didn't make: the new helper goes
			// too (taking anything that claimed it as owner with it).
			_ = s.Kube.Client.Delete(ctx, se, client.Preconditions{UID: &se.UID})
			return nil, fmt.Errorf("session could not start: %w", err)
		}
		// The Session exists: hand it back with the error so a caller
		// that rolls back (a playbook run) can delete it.
		return se, fmt.Errorf("session created but workload failed: %w", err)
	}
	return se, nil
}

// HelperName is what a helper asked for as asked is called for whoever
// this store acts as: a member's carry her name first (see helperName),
// anyone else's are named as asked. Callers that look a helper up before
// creating it (tiny deliver --ensure) use it so both name the same one.
func (s *Store) HelperName(ctx context.Context, asked string) (string, error) {
	me, member := s.callerIsMember(ctx)
	if !member {
		return asked, nil
	}
	name, _, err := helperName(asked, me, true)
	if err == nil && name == "" {
		err = errors.New("name the helper")
	}
	return name, err
}

// newHelperName is helperName for a helper about to be made here, refused
// when its Deployment or workspace is already there (workload.NameTaken).
func (s *Store) newHelperName(ctx context.Context, asked, me string, member bool) (name, generate string, err error) {
	if name, generate, err = helperName(asked, me, member); err != nil {
		return "", "", err
	}
	return name, generate, workload.NameTaken(ctx, s.Kube.Client, s.Kube.Namespace, name)
}

// helperName is what a new helper is called: the name asked for, or one
// the API server makes up. A member's helpers carry her name first: the
// greenhouse lets her start no others (tiny-member-names). What follows
// her name is a plain name: never a second prefix (m-y--m-ann--x reads as
// ann's), nor one ending in -agent (its pods' names would hold -agent-
// twice).
func helperName(asked, me string, member bool) (name, generate string, err error) {
	if !member {
		if asked == "" {
			return "", "s-", nil
		}
		return asked, "", nil
	}
	who, _ := roles.MemberName(me)
	prefix := roles.HelperPrefix(who)
	if asked == "" {
		return "", prefix, nil
	}
	rest := strings.TrimPrefix(asked, prefix)
	if rest == "" || strings.Contains(rest, "--") || strings.HasSuffix(rest, "-agent") {
		return "", "", fmt.Errorf("%q: a helper's name is letters, digits and single dashes, not ending in -agent", asked)
	}
	return prefix + rest, "", nil
}

// Delete removes a session; its pod and workspace cascade away.
func (s *Store) Delete(ctx context.Context, name string) error {
	return s.Kube.Client.Delete(ctx, &agentsv1.Session{
		ObjectMeta: metav1.ObjectMeta{Namespace: s.Kube.Namespace, Name: name},
	})
}

// DeleteAll removes every session in the namespace. Each one takes its
// workspace and transcript with it — the caller gates this behind a typed
// confirmation, not a keystroke. Returns how many were asked to delete.
func (s *Store) DeleteAll(ctx context.Context) (int, error) {
	list := &agentsv1.SessionList{}
	if err := s.Kube.Client.List(ctx, list, client.InNamespace(s.Kube.Namespace)); err != nil {
		return 0, err
	}
	n := 0
	for i := range list.Items {
		if err := s.Kube.Client.Delete(ctx, &list.Items[i]); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// Pause scales a session's workload to zero, freeing its CPU and memory
// while keeping the workspace and transcript. Idempotent: pausing a paused
// session is a no-op.
func (s *Store) Pause(ctx context.Context, name string) error {
	if err := s.scaleWorkload(ctx, name, 0); err != nil {
		return err
	}
	return s.setPaused(ctx, name, true)
}

// Resume scales the workload back to one; a fresh pod replays the
// transcript and the agent picks up where it left off.
func (s *Store) Resume(ctx context.Context, name string) error {
	if err := s.scaleWorkload(ctx, name, 1); err != nil {
		return err
	}
	return s.setPaused(ctx, name, false)
}

// Wake brings back a session that put itself to sleep after waiting idle.
// It reports whether the session was asleep. A paused session stays
// paused: pausing is a person's decision, and only Resume undoes it.
func (s *Store) Wake(ctx context.Context, name string) (bool, error) {
	se, err := s.session(ctx, name)
	if err != nil {
		return false, err
	}
	if !se.Status.Asleep || se.Annotations[PausedAnnotation] == trueWord {
		return false, nil
	}
	// It stays marked asleep, and shows as waking, until its new pod's
	// agent can take the message; the pod clears the mark then.
	if err := s.scaleWorkload(ctx, name, 1); err != nil {
		return true, err
	}
	return true, nil
}

// SetIdleSleep changes how long a session waits for a message before it
// sleeps; nil is the default, 0 never. A running pod reads it on its next
// tick.
func (s *Store) SetIdleSleep(ctx context.Context, name string, minutes *int32) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		se, err := s.session(ctx, name)
		if err != nil {
			return err
		}
		se.Spec.IdleSleepMinutes = minutes
		if err := s.Kube.Client.Update(ctx, se); err != nil {
			return err
		}
		if minutes != nil && se.Spec.IdleSleepMinutes == nil {
			return ErrIdleSleepUnsupported
		}
		return nil
	})
}

// ErrIdleSleepUnsupported is a cluster whose Session CRD predates idle
// sleep: the API server dropped the setting without a word.
var ErrIdleSleepUnsupported = errors.New("this cluster's tiny is too old for idle sleep; run tiny init to upgrade it")

// PauseAll pauses every session not already paused. Reversible and cheap,
// so unlike DeleteAll it needs no typed confirmation. Returns how many it
// paused.
func (s *Store) PauseAll(ctx context.Context) (int, error) {
	return s.setAllPaused(ctx, true)
}

// ResumeAll brings every paused session back.
func (s *Store) ResumeAll(ctx context.Context) (int, error) {
	return s.setAllPaused(ctx, false)
}

func (s *Store) setAllPaused(ctx context.Context, pause bool) (int, error) {
	list := &agentsv1.SessionList{}
	if err := s.Kube.Client.List(ctx, list, client.InNamespace(s.Kube.Namespace)); err != nil {
		return 0, err
	}
	n := 0
	for i := range list.Items {
		alreadyPaused := list.Items[i].Annotations[PausedAnnotation] == trueWord
		if pause == alreadyPaused {
			continue // already in the wanted state
		}
		name := list.Items[i].Name
		var err error
		if pause {
			err = s.Pause(ctx, name)
		} else {
			err = s.Resume(ctx, name)
		}
		if err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

func (s *Store) scaleWorkload(ctx context.Context, name string, replicas int32) error {
	depName := name + "-agent" // workload.DeploymentName(session)
	var route workload.EgressRoute
	reshape := false
	if replicas > 0 {
		var err error
		if reshape, err = s.reshapesOnWake(ctx, name); err != nil {
			return err
		}
	}
	if reshape {
		r, err := workload.CurrentEgress(ctx, s.Kube.Client, s.Kube.Namespace)
		if err != nil {
			return err
		}
		route = r
	}
	if replicas > 0 && !reshape {
		// A member waking someone else's open helper: through its scale,
		// the one thing the greenhouse lets her change on it.
		return s.scaleOnly(ctx, depName, replicas)
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		dep := &appsv1.Deployment{}
		if err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: depName}, dep); err != nil {
			return err
		}
		dep.Spec.Replicas = &replicas
		if reshape {
			// Waking: move off a moving default tag onto this client's
			// release, or the helper downloads the agent image again.
			workload.RefreshImages(workload.ResolveImages(ctx, s.Kube.Client, s.Kube.Namespace), &dep.Spec.Template.Spec)
			// And onto the garden's internet route as it is now.
			workload.RefreshEgress(route, s.Kube.Namespace, &dep.Spec.Template.Spec)
			// A helper made before the token moved to its sidecar gets
			// there now, not by a restart of a live helper at update.
			workload.NarrowToken(&dep.Spec.Template.Spec)
		}
		return s.Kube.Client.Update(ctx, dep)
	})
}

// scaleOnly sets a Deployment's replica count through its scale
// subresource, touching nothing else.
func (s *Store) scaleOnly(ctx context.Context, depName string, replicas int32) error {
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: s.Kube.Namespace, Name: depName}}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		sc := &autoscalingv1.Scale{}
		if err := s.Kube.Client.SubResource("scale").Get(ctx, dep, sc); err != nil {
			return err
		}
		sc.Spec.Replicas = replicas
		return s.Kube.Client.SubResource("scale").Update(ctx, dep, client.WithSubResourceBody(sc))
	})
}

func (s *Store) setPaused(ctx context.Context, name string, paused bool) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		se := &agentsv1.Session{}
		if err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: name}, se); err != nil {
			return err
		}
		if se.Annotations == nil {
			se.Annotations = map[string]string{}
		}
		if paused {
			se.Annotations[PausedAnnotation] = trueWord
		} else {
			delete(se.Annotations, PausedAnnotation)
		}
		return s.Kube.Client.Update(ctx, se)
	})
}

// Birth reports where a starting session is on its way to running, as a
// human-readable stage. Empty stage means the agent is up; failure carries a
// terminal reason (bad image, unschedulable) so callers stop waiting instead
// of hoping.
func (s *Store) Birth(ctx context.Context, name string) (stage, pod, failure string, err error) {
	se := &agentsv1.Session{}
	if err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: name}, se); err != nil {
		return "", "", "", err
	}
	// No manager records pods anymore: find the workload's pod live.
	pods := &corev1.PodList{}
	if err := s.Kube.Client.List(ctx, pods, client.InNamespace(s.Kube.Namespace),
		client.MatchingLabels{workload.SessionLabel: name}); err != nil {
		return "", "", "", err
	}
	if len(pods.Items) == 0 {
		return "creating workspace and pod", "", "", nil
	}
	p := &pods.Items[0]
	for _, cs := range p.Status.ContainerStatuses {
		if cs.Name == agentContainer && cs.State.Terminated != nil && cs.State.Terminated.ExitCode != 0 {
			if cs.State.Terminated.ExitCode >= 128 {
				return "restarting after interruption", p.Name, "", nil
			}
			return "", p.Name, orDefault(strings.TrimSpace(cs.State.Terminated.Message), "agent exited"), nil
		}
	}
	switch p.Status.Phase {
	case corev1.PodRunning:
		return "", p.Name, "", nil
	case corev1.PodFailed:
		reason := p.Status.Message
		for _, cs := range p.Status.ContainerStatuses {
			if t := cs.State.Terminated; t != nil && t.Message != "" {
				reason = strings.TrimSpace(t.Message)
			}
		}
		return "", p.Name, orDefault(reason, "pod failed"), nil
	}
	// Pending: name the specific wait, and surface pull errors as terminal —
	// they self-retry forever and the user should see the reason now.
	for _, cs := range allContainerStatuses(p) {
		if w := cs.State.Waiting; w != nil {
			switch w.Reason {
			case "ErrImagePull", "ImagePullBackOff", "InvalidImageName":
				return "", p.Name, fmt.Sprintf("%s: %s", w.Reason, w.Message), nil
			case creatingReason:
				return "pulling images / creating containers", p.Name, "", nil
			case initingReason:
				return "preparing workspace", p.Name, "", nil
			}
		}
	}
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status != corev1.ConditionTrue {
			return "waiting for a node: " + c.Message, p.Name, "", nil
		}
	}
	return "starting", p.Name, "", nil
}

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}

// ClearAttention resolves a session's open attention cards — the hook-driven
// "waiting for your input" kind. Attaching IS the acknowledgement: the human
// is looking now. Tool questions (ask_human and gated actions) are real
// blockers and are never touched here, nor are permission prompts: opening
// a helper doesn't answer one (ClearPermissions does, on attach).
func (s *Store) ClearAttention(ctx context.Context, session string) {
	list := &agentsv1.QuestionList{}
	if err := s.Kube.Client.List(ctx, list, client.InNamespace(s.Kube.Namespace)); err != nil {
		return // best effort: worst case the card stays until answered
	}
	for i := range list.Items {
		q := &list.Items[i]
		if q.Spec.Session.Name != session || q.Answered() || q.Spec.Reason != "notification" {
			continue
		}
		q.Status.Answer = "seen"
		q.Status.AnsweredBy = s.signer(ctx)
		_ = s.Kube.Client.Status().Update(ctx, q)
	}
}

// signer is the name housekeeping answers carry: this client's verified
// username, or none when it can't be told (the policy accepts an unsigned
// answer, never a wrongly signed one).
func (s *Store) signer(ctx context.Context) string {
	id, err := s.Me(ctx)
	if err != nil {
		return ""
	}
	return id.Username
}

// ClearPermissions resolves a session's open permission cards when the
// human attaches to its terminal: they answer the agent's prompt there,
// and its watcher stops once the prompt is gone.
func (s *Store) ClearPermissions(ctx context.Context, session string) {
	list := &agentsv1.QuestionList{}
	if err := s.Kube.Client.List(ctx, list, client.InNamespace(s.Kube.Namespace)); err != nil {
		return
	}
	for i := range list.Items {
		q := &list.Items[i]
		if q.Spec.Session.Name != session || q.Answered() || q.Spec.Reason != reasonPermission {
			continue
		}
		q.Status.Answer = "answered in the terminal"
		q.Status.AnsweredBy = s.signer(ctx)
		_ = s.Kube.Client.Status().Update(ctx, q)
	}
}

// reasonPermission marks the agent's own approval prompt (tools.ReasonPermission).
const reasonPermission = "permission"

// settingsCM is the switchboard ConfigMap's well-known name; trueWord its
// on-state.
const (
	settingsCM = "tiny-settings"
	trueWord   = "true"
)

// keyEgress is the switchboard key for the egress policy.
const keyEgress = "egress"

// keyEgressProxy switches the policy from "http/https anywhere" to "only
// through the allow-list".
const keyEgressProxy = "egressProxy"

// NamespaceSettings mirrors the tiny-settings switchboard for the UI.
type NamespaceSettings struct {
	Zot          bool
	ZotNodeTrust bool
	Minio        bool
	Web          bool
	Egress       bool
	EgressProxy  bool
	RunnerRepo   string
	RepoKey      bool // tiny-repo-keys present (read-only status)
	// Observed truth per add-on: "", "running", "starting", or a failure.
	ZotState    string
	MinioState  string
	WebState    string
	EgressState string
	ProxyState  string
}

// LoadSettings reads the switchboard plus adjacent status.
func (s *Store) LoadSettings(ctx context.Context) (NamespaceSettings, error) {
	out := NamespaceSettings{}
	cm := &corev1.ConfigMap{}
	err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: settingsCM}, cm)
	if err == nil {
		out.Zot = cm.Data["zot"] == trueWord
		out.ZotNodeTrust = cm.Data["zotNodeTrust"] == trueWord
		out.Minio = cm.Data[featureMinio] == trueWord
		out.Web = cm.Data["web"] == trueWord
		out.Egress = cm.Data[keyEgress] == trueWord
		out.EgressProxy = cm.Data[keyEgressProxy] == trueWord
		out.RunnerRepo = cm.Data["runnerRepo"]
	} else if apierrors.IsNotFound(err) {
		// Never configured: the safe default. A namespace that HAS a
		// switchboard without this key predates the add-on and keeps its
		// egress, because silently cutting a session off from something
		// it reached yesterday is not a default, it is a surprise.
		out.Egress = true
	} else {
		return out, err
	}
	sec := &corev1.Secret{}
	if err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: "tiny-repo-keys"}, sec); err == nil {
		out.RepoKey = true
	}
	out.ZotState = s.addonState(ctx, "tiny-zot", out.Zot)
	out.MinioState = s.addonState(ctx, "tiny-minio", out.Minio)
	out.WebState = s.addonState(ctx, "tiny-web", out.Web)
	if out.EgressProxy {
		out.ProxyState = s.addonState(ctx, "tiny-egress", out.EgressProxy)
	}
	if out.Egress {
		// Not a pod, so addonState cannot speak for it: what matters is
		// whether the cluster enforces the policy at all.
		out.EgressState = (&addons.Applier{Client: s.Kube.Client}).EgressState(ctx, s.Kube.Namespace)
	}
	return out, nil
}

// EnsureNamespaceDefaults brings a brand-new namespace up with the
// defaults it should have, and leaves a configured one alone.
//
// Never fatal: a cluster where this client cannot write a NetworkPolicy
// is a cluster where sessions should still start. The caller is told, and
// the settings screen shows the policy missing.
func (s *Store) EnsureNamespaceDefaults(ctx context.Context) error {
	cm := &corev1.ConfigMap{}
	err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: settingsCM}, cm)
	if err == nil {
		return nil // already configured; not ours to change
	}
	if !apierrors.IsNotFound(err) {
		return err
	}
	return s.SaveSettings(ctx, NamespaceSettings{Egress: true})
}

// SaveSettings writes the switchboard; whoever toggled it does the work.
func (s *Store) SaveSettings(ctx context.Context, ns NamespaceSettings) error {
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: s.Kube.Namespace, Name: settingsCM},
		Data: map[string]string{
			"zot":          boolWord(ns.Zot),
			"zotNodeTrust": boolWord(ns.ZotNodeTrust),
			featureMinio:   boolWord(ns.Minio),
			"web":          boolWord(ns.Web),
			keyEgress:      boolWord(ns.Egress),
			keyEgressProxy: boolWord(ns.EgressProxy),
			"runnerRepo":   ns.RunnerRepo,
		},
	}
	existing := &corev1.ConfigMap{}
	err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: settingsCM}, existing)
	if apierrors.IsNotFound(err) {
		if err := s.Kube.Client.Create(ctx, cm); err != nil {
			return err
		}
		return s.applyAddons(ctx, ns)
	}
	if err != nil {
		return err
	}
	// Merge, don't replace: the same ConfigMap carries the dev loop's image
	// overrides (agentImage/sidecarImage/webImage), and a settings save must
	// not silently wipe them.
	if existing.Data == nil {
		existing.Data = map[string]string{}
	}
	maps.Copy(existing.Data, cm.Data)
	if err := s.Kube.Client.Update(ctx, existing); err != nil {
		return err
	}
	if err := s.applyAddons(ctx, ns); err != nil {
		return err
	}
	return s.refreshEgress(ctx)
}

// refreshEgress moves every session onto the namespace's internet route
// as it stands. A helper keeps the pod it was made with, so switching
// the allow-list on would otherwise cut off every helper already in the
// garden. A running helper restarts once and resumes its conversation;
// a paused one picks the change up when it wakes.
func (s *Store) refreshEgress(ctx context.Context) error {
	route, err := workload.CurrentEgress(ctx, s.Kube.Client, s.Kube.Namespace)
	if err != nil {
		return err
	}
	deps := &appsv1.DeploymentList{}
	if err := s.Kube.Client.List(ctx, deps, client.InNamespace(s.Kube.Namespace), client.HasLabels{workload.SessionLabel}); err != nil {
		return err
	}
	var errs []error
	for i := range deps.Items {
		key := client.ObjectKeyFromObject(&deps.Items[i])
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			dep := &appsv1.Deployment{}
			if err := s.Kube.Client.Get(ctx, key, dep); err != nil {
				return err
			}
			if !workload.RefreshEgress(route, s.Kube.Namespace, &dep.Spec.Template.Spec) {
				return nil
			}
			// Its pod is replaced anyway: with the API token in its sidecar.
			workload.NarrowToken(&dep.Spec.Template.Spec)
			return s.Kube.Client.Update(ctx, dep)
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", key.Name, err))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("settings saved, but some helpers keep their old internet route: %w", errors.Join(errs...))
	}
	return nil
}

// ReapplyAddons makes the namespace's add-ons match the switchboard as it
// stands. This is the upgrade path: a new CLI ships new add-on specs (a
// proxy that also resolves, a web page with a new port) and, with no
// manager running, nothing would roll them out until someone toggled the
// checkbox off and on. tiny init calls it.
func (s *Store) ReapplyAddons(ctx context.Context) error {
	ns, err := s.LoadSettings(ctx)
	if err != nil {
		return err
	}
	if err := s.applyAddons(ctx, ns); err != nil {
		return err
	}
	return s.refreshEgress(ctx)
}

// applyAddons makes the cluster match the switchboard — done HERE, by the
// toggling client, because nothing else is running to do it.
func (s *Store) applyAddons(ctx context.Context, ns NamespaceSettings) error {
	ap := &addons.Applier{Client: s.Kube.Client}
	namespace := s.Kube.Namespace
	if ns.Minio {
		if err := ap.EnsureMinio(ctx, namespace); err != nil {
			return fmt.Errorf("minio: %w", err)
		}
	} else if err := ap.TeardownMinioAddon(ctx, namespace); err != nil {
		return fmt.Errorf("minio teardown: %w", err)
	}
	if ns.Zot {
		if err := ap.EnsureZot(ctx, namespace, ns.ZotNodeTrust); err != nil {
			return fmt.Errorf("zot: %w", err)
		}
	} else if err := ap.TeardownZotAddon(ctx, namespace); err != nil {
		return fmt.Errorf("zot teardown: %w", err)
	}
	if ns.Web {
		img := workload.ResolveImages(ctx, s.Kube.Client, namespace).Web
		if err := ap.EnsureWebAddon(ctx, namespace, img); err != nil {
			return fmt.Errorf("web: %w", err)
		}
	} else if err := ap.TeardownWebAddon(ctx, namespace); err != nil {
		return fmt.Errorf("web teardown: %w", err)
	}
	// The proxy must exist before the policy stops allowing the internet,
	// or sessions lose their route in the gap between the two writes.
	viaProxy := ns.Egress && ns.EgressProxy
	if viaProxy {
		img := workload.ResolveImages(ctx, s.Kube.Client, namespace).Sidecar
		if err := ap.EnsureProxyAddon(ctx, namespace, img); err != nil {
			return fmt.Errorf("egress proxy: %w", err)
		}
	}
	if ns.Egress {
		if err := ap.EnsureEgressPolicy(ctx, namespace, viaProxy); err != nil {
			return fmt.Errorf("egress policy: %w", err)
		}
	} else if err := ap.TeardownEgressPolicy(ctx, namespace); err != nil {
		return fmt.Errorf("egress policy teardown: %w", err)
	}
	if !viaProxy {
		if err := ap.TeardownProxyAddon(ctx, namespace); err != nil {
			return fmt.Errorf("egress proxy teardown: %w", err)
		}
	}
	if ns.RunnerRepo != "" {
		img := workload.ResolveImages(ctx, s.Kube.Client, namespace).Sidecar
		if err := ap.EnsureRunnerAddon(ctx, namespace, ns.RunnerRepo, img); err != nil {
			return fmt.Errorf("runner: %w", err)
		}
	} else if err := ap.TeardownRunnerAddon(ctx, namespace); err != nil {
		return fmt.Errorf("runner teardown: %w", err)
	}
	return nil
}

func boolWord(b bool) string {
	if b {
		return trueWord
	}
	return "false"
}

// Add-on observed states, and the container whose life is the session.
const (
	stateRunning   = "running"
	stateStarting  = "starting"
	agentContainer = "agent"
	appLabelKey    = "app"
	// sessionApp is the app label a helper's pods carry.
	sessionApp     = "tiny-session"
	creatingReason = "ContainerCreating"
	initingReason  = "PodInitializing"
)

// addonState is one add-on's observed truth: "" (off), "running",
// "starting", or a failure reason worth reading.
func (s *Store) addonState(ctx context.Context, name string, enabled bool) string {
	if !enabled {
		return ""
	}
	dep := &appsv1.Deployment{}
	if err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: name}, dep); err != nil {
		if apierrors.IsNotFound(err) {
			return stateStarting // reconciler has not materialised it yet
		}
		return "unknown: " + err.Error()
	}
	if dep.Status.ReadyReplicas > 0 {
		return stateRunning
	}
	// Not ready: dig the pod for the reason, sessions-style.
	pods := &corev1.PodList{}
	if err := s.Kube.Client.List(ctx, pods, client.InNamespace(s.Kube.Namespace), client.MatchingLabels{appLabelKey: name}); err == nil {
		for _, p := range pods.Items {
			all := allContainerStatuses(&p)
			for _, cs := range all {
				if w := cs.State.Waiting; w != nil && w.Reason != "" && w.Reason != creatingReason && w.Reason != initingReason {
					if w.Message != "" {
						return w.Reason + ": " + w.Message
					}
					return w.Reason
				}
			}
			for _, c := range p.Status.Conditions {
				if c.Type == corev1.PodScheduled && c.Status != corev1.ConditionTrue && c.Message != "" {
					return c.Message
				}
			}
		}
	}
	return stateStarting
}

// OriginAnnotation records where a session's work came from — an issue,
// a ticket, a chat thread. tiny does not parse it; it is an opaque string
// an event source writes and later reads back, which is how the CLI stays
// ignorant of GitHub.
const OriginAnnotation = "tinysystems.io/origin"

// PausedAnnotation marks a session whose workload has been scaled to zero
// on purpose. The PVC and transcript stay; only the pod (and its CPU and
// memory) go. Resume scales it back and the agent replays the transcript.
const PausedAnnotation = "tinysystems.io/paused"

// DisplayNameAnnotation holds the name the operator gave a session. It
// wins over the agent's own name for its conversation.
const DisplayNameAnnotation = "tinysystems.io/display-name"

// maxDisplayName caps a session's human name; it labels a row, not a text.
const maxDisplayName = 80

// humanName is what to call a session: the operator's name for it, else
// the agent's.
func humanName(se *agentsv1.Session) string {
	if n := strings.TrimSpace(se.Annotations[DisplayNameAnnotation]); n != "" {
		return n
	}
	return strings.TrimSpace(se.Status.ConversationName)
}

// Rename gives a session the operator's own name. An empty name removes
// it, so the agent's name for its conversation shows again.
func (s *Store) Rename(ctx context.Context, name, display string) error {
	display = strings.Join(strings.Fields(display), " ")
	if len([]rune(display)) > maxDisplayName {
		return fmt.Errorf("a name is at most %d characters", maxDisplayName)
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cur := &agentsv1.Session{}
		if err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: name}, cur); err != nil {
			return err
		}
		if cur.Annotations[DisplayNameAnnotation] == display {
			return nil
		}
		if display == "" {
			delete(cur.Annotations, DisplayNameAnnotation)
		} else {
			if cur.Annotations == nil {
				cur.Annotations = map[string]string{}
			}
			cur.Annotations[DisplayNameAnnotation] = display
		}
		return s.Kube.Client.Update(ctx, cur)
	})
}

// SetOrigin stamps the origin on a session. It creates nothing, so the
// caller must run it AFTER the session exists — a missing session is a
// silent no-op, which is exactly how the first delivery lost its origin.
func (s *Store) SetOrigin(ctx context.Context, name, origin string) error {
	se := &agentsv1.Session{}
	err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: name}, se)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if se.Annotations[OriginAnnotation] == origin {
		return nil
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cur := &agentsv1.Session{}
		if gerr := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: name}, cur); gerr != nil {
			return gerr
		}
		if cur.Annotations == nil {
			cur.Annotations = map[string]string{}
		}
		cur.Annotations[OriginAnnotation] = origin
		return s.Kube.Client.Update(ctx, cur)
	})
}

// Broadcast appends the same message to every unfinished session's inbox —
// the fleet-wide megaphone behind the TUI's [b] and `tiny broadcast`. Done
// sessions are skipped; everything else gets the message durably, including
// paused and restarting pods. Returns who was reached; per-session failures
// don't stop the rest.
func (s *Store) Broadcast(ctx context.Context, text string) (delivered []string, err error) {
	if strings.TrimSpace(text) == "" {
		return nil, fmt.Errorf("empty message")
	}
	list := &agentsv1.SessionList{}
	if err := s.Kube.Client.List(ctx, list, client.InNamespace(s.Kube.Namespace)); err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	var firstErr error
	for i := range list.Items {
		se := &list.Items[i]
		if se.Status.Phase == agentsv1.SessionDone || se.DeletionTimestamp != nil {
			continue
		}
		if err := s.SendText(ctx, se.Name, text); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("%s: %w", se.Name, err)
			}
			continue
		}
		delivered = append(delivered, se.Name)
	}
	if len(delivered) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return delivered, firstErr
}

// SendText appends a message to the session's durable inbox; the session's
// own pod delivers it into the agent's prompt and replays anything
// undelivered after a restart. Nothing is written on sand.
func (s *Store) SendText(ctx context.Context, session, text string) error {
	return s.sendText(ctx, session, text, false)
}

// QueueText is SendText for after the agent's current turn: the message
// waits in the inbox until the turn ends, then goes alone.
func (s *Store) QueueText(ctx context.Context, session, text string) error {
	return s.sendText(ctx, session, text, true)
}

func (s *Store) sendText(ctx context.Context, session, text string, queued bool) error {
	if strings.TrimSpace(text) == "" {
		return fmt.Errorf("empty message")
	}
	if err := s.appendInbox(ctx, session, text, queued); err != nil {
		return err
	}
	// A sleeping session wakes for its mail; the new pod delivers it.
	if _, err := s.Wake(ctx, session); err != nil {
		return fmt.Errorf("message saved, but the session could not wake: %w", err)
	}
	return nil
}

func (s *Store) appendInbox(ctx context.Context, session, text string, queued bool) error {
	// The sidecar updates status on its own clock; a read-modify-write
	// without retry silently drops messages on conflict.
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		se := &agentsv1.Session{}
		if err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: session}, se); err != nil {
			return err
		}
		se.Spec.Inbox = append(se.Spec.Inbox, agentsv1.InboxMessage{
			ID:     fmt.Sprintf("m-%d", time.Now().UnixNano()),
			Text:   text,
			Queued: queued,
		})
		// The mailbox is not a log: keep the tail, the pod prunes nothing.
		if len(se.Spec.Inbox) > 20 {
			se.Spec.Inbox = se.Spec.Inbox[len(se.Spec.Inbox)-20:]
		}
		if err := s.Kube.Client.Update(ctx, se); err != nil {
			return err
		}
		// An older Session CRD drops the field without a word, and the
		// message would go at once while the caller believes it waits.
		if queued && !se.Spec.Inbox[len(se.Spec.Inbox)-1].Queued {
			return ErrQueueUnsupported
		}
		return nil
	})
}

// ErrQueueUnsupported is a cluster whose Session CRD predates queued
// messages: the message was sent at once instead.
var ErrQueueUnsupported = errors.New("this cluster's tiny is too old to hold a message for later, so it was sent at once; run tiny init to upgrade it")

// UploadFile puts a local file into the session's workspace under
// /workspace/uploads/ and drops an inbox line so the agent knows it
// arrived. This is what a file dragged onto the fleet screen becomes.
// Finished sessions work too — an inspection pod carries the copy.
func (s *Store) UploadFile(ctx context.Context, session, localPath string, progress func(done, total int64)) (string, error) {
	return s.uploadFile(ctx, session, localPath, true, progress)
}

// AttachFile puts a local file into the session's workspace like
// UploadFile, but says nothing to the agent: the caller mentions the path
// in the message it sends with it (an image pasted into a chat).
func (s *Store) AttachFile(ctx context.Context, session, localPath string) (string, error) {
	return s.uploadFile(ctx, session, localPath, false, nil)
}

func (s *Store) uploadFile(ctx context.Context, session, localPath string, announce bool, progress func(done, total int64)) (string, error) {
	st, err := os.Stat(localPath)
	if err != nil {
		return "", err
	}
	if st.IsDir() {
		return "", fmt.Errorf("%s is a directory — drop a file", localPath)
	}

	se := &agentsv1.Session{}
	if err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: session}, se); err != nil {
		return "", err
	}
	pod, container, cleanup := se.Status.Pod, agentContainer, func() {}
	if pod == "" || se.Status.Phase != agentsv1.SessionRunning {
		shellPod, err := s.EnsureShellPod(ctx, session)
		if err != nil {
			return "", err
		}
		pod, container = shellPod, ShellContainer
		cleanup = func() {
			cctx, ccancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer ccancel()
			_ = s.DeleteShellPod(cctx, session)
		}
	}
	defer cleanup()

	remote, err := s.streamUpload(ctx, pod, container, localPath, progress)
	if err != nil {
		return "", err
	}
	if announce {
		// The agent discovers the file the same way it hears everything else.
		_ = s.SendText(ctx, session, "The human uploaded a file for you: "+remote)
	}
	return remote, nil
}

// droppedPath recognizes a terminal file-drop: pastes arrive as the path,
// possibly single-quoted (iTerm) or with backslash-escaped spaces.
func droppedPath(paste string) (string, bool) {
	p := strings.TrimSpace(paste)
	p = strings.Trim(p, "'\"")
	p = strings.ReplaceAll(p, `\ `, " ")
	if !strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "~/") {
		return "", false
	}
	if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(p, "~/") {
		p = filepath.Join(home, p[2:])
	}
	if _, err := os.Stat(p); err != nil {
		return "", false
	}
	return p, true
}

// PublishSessionSecret creates <session>-env labeled for that session —
// the only shape of secret the controller will mount from the env-secret
// annotation.
func (s *Store) PublishSessionSecret(ctx context.Context, session string, data map[string]string) error {
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: s.Kube.Namespace,
			Name:      session + "-env",
			Labels:    map[string]string{"tinysystems.io/for-session": session},
		},
		StringData: data,
	}
	err := s.Kube.Client.Create(ctx, sec)
	if apierrors.IsAlreadyExists(err) {
		existing := &corev1.Secret{}
		if err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: sec.Name}, existing); err != nil {
			return err
		}
		existing.StringData = data
		existing.Labels = sec.Labels
		return s.Kube.Client.Update(ctx, existing)
	}
	return err
}

// ListOutbox names the pending bundles in a session pod's outbox.
func (s *Store) ListOutbox(ctx context.Context, pod string) ([]string, error) {
	if err := s.refuseSeatPod(ctx, pod); err != nil {
		return nil, err
	}
	var out strings.Builder
	err := s.execStream(ctx, pod, agentContainer,
		[]string{"sh", "-c", "ls /workspace/outbox/*.bundle 2>/dev/null || true"},
		nil, &out, io.Discard)
	if err != nil {
		return nil, err
	}
	var names []string
	for line := range strings.SplitSeq(strings.TrimSpace(out.String()), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			names = append(names, filepath.Base(line))
		}
	}
	return names, nil
}

// FetchOutboxBundle streams one bundle out of the pod to a local path.
// The original stays put: AckOutboxBundle retires it only after its
// branch reaches GitHub, so a failed push re-exports on the next run.
func (s *Store) FetchOutboxBundle(ctx context.Context, pod, name, localPath string) error {
	if err := s.refuseSeatPod(ctx, pod); err != nil {
		return err
	}
	if !bundleNameOK.MatchString(name) {
		return fmt.Errorf("bundle name %q is not a valid outbox name", name)
	}
	f, err := os.Create(localPath)
	if err != nil {
		return err
	}
	if err := s.execStream(ctx, pod, agentContainer,
		[]string{"cat", "/workspace/outbox/" + name}, nil, f, io.Discard); err != nil {
		_ = f.Close()
		_ = os.Remove(localPath)
		return err
	}
	return f.Close()
}

// bundleNameOK is the strict shape of an outbox bundle name — anything
// else (paths, dashes-first, shell metacharacters) is refused before any
// name reaches an exec argv.
var bundleNameOK = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*\.bundle$`)

// AckOutboxBundle retires a bundle AFTER its branch reached GitHub — the
// courier acks only what it pushed, so a failed push leaves the bundle in
// place for the next run. No shell: argv only.
func (s *Store) AckOutboxBundle(ctx context.Context, pod, name string) error {
	if !bundleNameOK.MatchString(name) {
		return fmt.Errorf("bundle name %q is not a valid outbox name", name)
	}
	if err := s.execStream(ctx, pod, agentContainer,
		[]string{"mkdir", "-p", "/workspace/outbox/.done"}, nil, io.Discard, io.Discard); err != nil {
		return err
	}
	return s.execStream(ctx, pod, agentContainer,
		[]string{"mv", "/workspace/outbox/" + name, "/workspace/outbox/.done/"},
		nil, io.Discard, io.Discard)
}

// gitBin is git, found on the PATH wherever it runs.
const gitBin = "git"

// RepoRemote is where the session's project came from: its git origin,
// or "" without one. A helper started from a folder on a laptop has the
// folder's origin.
func (s *Store) RepoRemote(ctx context.Context, pod string) (string, error) {
	var out strings.Builder
	err := s.execStream(ctx, pod, agentContainer,
		[]string{gitBin, "-C", "/workspace/repo", "remote", "get-url", "origin"}, nil, &out, io.Discard)
	if err != nil {
		return "", nil //nolint:nilerr // no origin is an answer, not a failure
	}
	return strings.TrimSpace(out.String()), nil
}
