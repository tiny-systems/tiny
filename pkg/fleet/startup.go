package fleet

import (
	"bufio"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Step states.
const (
	StepDone = "done"
	StepNow  = "now"
	StepTodo = "todo"
	StepFail = "fail"
)

// StartStep is one stage of a helper starting up.
type StartStep struct {
	Key    string `json:"key"` // machine, download, workspace, agent
	Label  string `json:"label"`
	State  string `json:"state"` // done, now, todo, fail
	Detail string `json:"detail,omitempty"`
}

// StartEvent is one thing the cluster recorded about the pod.
type StartEvent struct {
	At      time.Time `json:"at"`
	Warning bool      `json:"warning"`
	Text    string    `json:"text"`
}

// Startup is everything that says how far a helper's start has got: the
// stages, what Kubernetes recorded about its pod, and the last lines its
// starting container printed.
type Startup struct {
	Pod     string       `json:"pod"`
	Node    string       `json:"node,omitempty"`
	Since   time.Time    `json:"since"`
	Steps   []StartStep  `json:"steps"`
	Events  []StartEvent `json:"events"`
	Log     []string     `json:"log"`
	LogFrom string       `json:"logFrom,omitempty"` // container the log lines come from
	Problem string       `json:"problem,omitempty"`
	Ready   bool         `json:"ready"`
}

const (
	startupEvents  = 8
	startupLogTail = int64(40)
)

// Startup reads one helper's start in detail. A helper without a pod yet
// gets the stages, all still to do.
func (c *Client) Startup(ctx context.Context, session string) (Startup, error) {
	p, err := c.LivePod(ctx, session)
	if err != nil {
		return Startup{}, err
	}
	if p == nil {
		return Startup{Steps: startSteps(nil, nil, nil)}, nil
	}
	el := &corev1.EventList{}
	_ = c.Kube.Client.List(ctx, el, client.InNamespace(c.Kube.Namespace),
		client.MatchingFields{"involvedObject.name": p.Name})
	var node *corev1.Node
	if p.Spec.NodeName != "" {
		n := &corev1.Node{}
		if c.Kube.Client.Get(ctx, client.ObjectKey{Name: p.Spec.NodeName}, n) == nil {
			node = n
		}
	}
	s := Startup{Pod: p.Name, Node: p.Spec.NodeName, Since: p.CreationTimestamp.Time, Ready: podReady(p)}
	s.Steps = startSteps(p, node, el.Items)
	s.Events = startEvents(p.Name, el.Items)
	if pr, bad := podProblem(p); bad {
		s.Problem = pr.Text
	}
	if name := logContainer(p); name != "" && c.Kube.RESTConfig != nil {
		s.LogFrom = name
		s.Log = c.tailLog(ctx, p.Name, name)
	}
	return s, nil
}

// startSteps lays the pod's status out as the four stages a person
// recognizes. p may be nil: nothing has started. Each stage runs only
// once the one before it is done.
func startSteps(p *corev1.Pod, node *corev1.Node, events []corev1.Event) []StartStep {
	steps := []StartStep{
		{Key: "machine", Label: "Find a machine", State: StepTodo},
		{Key: "download", Label: "Download its software", State: StepTodo},
		{Key: "workspace", Label: "Prepare the workspace", State: StepTodo},
		{Key: containerAgent, Label: "Start the agent", State: StepTodo},
	}
	if p == nil {
		steps[0].State, steps[0].Detail = StepNow, "creating its pod"
		return steps
	}
	stages := []func() (string, string){
		func() (string, string) { return machineStage(p) },
		func() (string, string) { return downloadStage(p, node, events) },
		func() (string, string) { return workspaceStage(p) },
		func() (string, string) { return agentStage(p) },
	}
	for i, stage := range stages {
		steps[i].State, steps[i].Detail = stage()
		if steps[i].State != StepDone {
			break
		}
	}
	return steps
}

func machineStage(p *corev1.Pod) (state, detail string) {
	if p.Spec.NodeName != "" {
		return StepDone, p.Spec.NodeName
	}
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Message != "" {
			return StepFail, "no room: " + firstLine(c.Message)
		}
	}
	return StepNow, "waiting for a machine"
}

// downloadStage covers every image the pod needs: held by the machine,
// being pulled, or refused.
func downloadStage(p *corev1.Pod, node *corev1.Node, events []corev1.Event) (state, detail string) {
	held := map[string]int64{}
	if node != nil {
		for _, img := range node.Status.Images {
			for _, n := range img.Names {
				held[n] = img.SizeBytes
			}
		}
	}
	for _, cs := range allStatuses(p) {
		if w := cs.State.Waiting; w != nil {
			switch w.Reason {
			case reasonPullBackOff, "ErrImagePull", "InvalidImageName":
				return StepFail, "can't download " + shortImage(cs.Image)
			}
		}
	}
	if last := newestEvent(p.Name, events); last != nil && last.Reason == reasonPulling {
		img := imageIn(last.Message)
		detail = "downloading " + shortImage(img)
		if size := held[img]; size > 0 {
			detail += fmt.Sprintf(" (%s)", humanBytes(size))
		}
		return StepNow, detail
	}
	var need []string
	for _, c := range slices.Concat(p.Spec.InitContainers, p.Spec.Containers) {
		if !slices.Contains(need, c.Image) {
			need = append(need, c.Image)
		}
	}
	var missing []string
	var sizes int64
	for _, img := range need {
		size, ok := held[img]
		if !ok {
			missing = append(missing, shortImage(img))
		}
		sizes += size
	}
	// The node's image list lags; a container that already ran proves
	// its image is there.
	if node != nil && len(missing) > 0 && !anyStarted(p) {
		return StepNow, "downloading " + strings.Join(missing, ", ")
	}
	if sizes > 0 {
		return StepDone, humanBytes(sizes) + " on the machine"
	}
	return StepDone, ""
}

// workspaceStage walks the init containers in order.
func workspaceStage(p *corev1.Pod) (state, detail string) {
	for _, cs := range p.Status.InitContainerStatuses {
		t := cs.State.Terminated
		switch {
		case t != nil && t.ExitCode != 0:
			return StepFail, fmt.Sprintf("%s exited %d", cs.Name, t.ExitCode)
		case t != nil:
			continue
		case cs.State.Waiting != nil && cs.State.Waiting.Reason == reasonCrashLoop:
			return StepFail, initWords(cs.Name) + " keeps failing"
		default:
			return StepNow, initWords(cs.Name)
		}
	}
	return StepDone, ""
}

func agentStage(p *corev1.Pod) (state, detail string) {
	for _, cs := range p.Status.ContainerStatuses {
		if cs.Name != containerAgent {
			continue
		}
		switch {
		case cs.State.Running != nil && podReady(p):
			return StepDone, "running since " + cs.State.Running.StartedAt.Format("15:04")
		case cs.State.Running != nil:
			return StepNow, "cloning and setting up"
		case cs.State.Terminated != nil:
			return StepFail, fmt.Sprintf("exited %d %s", cs.State.Terminated.ExitCode, cs.State.Terminated.Reason)
		case cs.State.Waiting != nil && cs.State.Waiting.Reason == reasonCrashLoop:
			return StepFail, "keeps crashing; its last output is below"
		}
	}
	return StepNow, "starting the container"
}

func allStatuses(p *corev1.Pod) []corev1.ContainerStatus {
	return slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses)
}

func initWords(name string) string {
	switch name {
	case initWorkspace:
		return "setting up the workspace folder"
	case initInjectAgent:
		return "installing the agent"
	}
	return name
}

// anyStarted is whether some container has already run, so its image is
// on the machine whatever the node's image list (which lags) says.
func anyStarted(p *corev1.Pod) bool {
	for _, cs := range allStatuses(p) {
		if cs.State.Running != nil || cs.State.Terminated != nil {
			return true
		}
	}
	return false
}

// logContainer is the container worth reading: the init container that is
// running or failed, else the agent once it has started.
func logContainer(p *corev1.Pod) string {
	for _, cs := range p.Status.InitContainerStatuses {
		if cs.State.Running != nil || (cs.State.Terminated != nil && cs.State.Terminated.ExitCode != 0) {
			return cs.Name
		}
		if w := cs.State.Waiting; w != nil && w.Reason == reasonCrashLoop {
			return cs.Name
		}
	}
	for _, cs := range p.Status.ContainerStatuses {
		started := cs.State.Running != nil || cs.State.Terminated != nil || cs.RestartCount > 0
		if cs.Name == containerAgent && started {
			return cs.Name
		}
	}
	return ""
}

func (c *Client) tailLog(ctx context.Context, pod, container string) []string {
	cs, err := kubernetes.NewForConfig(c.Kube.RESTConfig)
	if err != nil {
		return nil
	}
	tail := startupLogTail
	opts := &corev1.PodLogOptions{Container: container, TailLines: &tail}
	stream, err := cs.CoreV1().Pods(c.Kube.Namespace).GetLogs(pod, opts).Stream(ctx)
	if err != nil {
		return nil
	}
	defer func() { _ = stream.Close() }()
	var out []string
	sc := bufio.NewScanner(stream)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		if line := strings.TrimRight(stripANSI(sc.Text()), " \r"); line != "" {
			out = append(out, line)
		}
	}
	return out
}

// stripANSI drops terminal escape sequences, which the agent's own output
// is full of.
func stripANSI(s string) string {
	if !strings.Contains(s, "\x1b") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != 0x1b {
			b.WriteByte(s[i])
			continue
		}
		i++
		if i < len(s) && s[i] == '[' {
			for i++; i < len(s) && (s[i] < 0x40 || s[i] > 0x7e); i++ {
			}
		}
	}
	return b.String()
}

func newestEvent(pod string, events []corev1.Event) *corev1.Event {
	var last *corev1.Event
	for i := range events {
		e := &events[i]
		if e.InvolvedObject.Name != pod {
			continue
		}
		if last == nil || eventTime(e).After(eventTime(last)) {
			last = e
		}
	}
	return last
}

func startEvents(pod string, events []corev1.Event) []StartEvent {
	var out []StartEvent
	for i := range events {
		e := &events[i]
		if e.InvolvedObject.Name != pod {
			continue
		}
		out = append(out, StartEvent{
			At: eventTime(e), Warning: e.Type == corev1.EventTypeWarning, Text: firstLine(e.Message),
		})
	}
	slices.SortStableFunc(out, func(a, b StartEvent) int { return a.At.Compare(b.At) })
	if len(out) > startupEvents {
		out = out[len(out)-startupEvents:]
	}
	return out
}

// imageIn pulls the image out of a kubelet message like
// `Pulling image "ghcr.io/tiny-systems/agent:0.19.15"`.
func imageIn(msg string) string {
	if i := strings.Index(msg, `"`); i >= 0 {
		if j := strings.Index(msg[i+1:], `"`); j >= 0 {
			return msg[i+1 : i+1+j]
		}
	}
	return ""
}

func humanBytes(n int64) string {
	switch {
	case n >= gib:
		return fmt.Sprintf("%.1f GB", float64(n)/gib)
	case n >= 1<<20:
		return fmt.Sprintf("%d MB", n>>20)
	}
	return fmt.Sprintf("%d KB", n>>10)
}
