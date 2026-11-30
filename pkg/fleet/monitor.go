package fleet

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/tiny-systems/tiny/internal/workload"
)

// Monitor is what a fleet's machines and helpers are doing right now:
// how busy each node is, what each helper uses, what is stuck, and how
// many finished pods are lying around.
type Monitor struct {
	Nodes []NodeUse `json:"nodes"`
	// Helpers is keyed by session name; only sessions with a live pod.
	Helpers map[string]HelperUse `json:"helpers"`
	// Problems are pods that won't run as they are, newest first.
	Problems []Problem `json:"problems"`
	// Dead counts failed pods left behind in the namespace (evicted when
	// the disk filled, killed by a restart): pods of sessions and of
	// tiny's own services that a ReplicaSet has already replaced. They
	// hold nothing; CleanUp removes them.
	Dead int `json:"dead"`
}

// NodeUse is one node: health and how much of it is in use. Numbers the
// kubelet won't give are -1.
type NodeUse struct {
	NodeHealth
	CPUUsed    float64 `json:"cpuUsed"`  // cores
	CPUTotal   float64 `json:"cpuTotal"` // allocatable cores
	MemUsedGB  float64 `json:"memUsedGB"`
	MemTotalGB float64 `json:"memTotalGB"`
}

// HelperUse is what one session's pod uses, and, while it starts, what
// it is waiting on.
type HelperUse struct {
	CPU    float64 `json:"cpu"`    // cores, -1 when unknown
	MemGB  float64 `json:"memGB"`  // -1 when unknown
	DiskGB float64 `json:"diskGB"` // workspace used, -1 when unknown
	// CPUSize and MemSizeGB are the size it was given: the cores its
	// agent requests and the memory it may use. 0 when it asked for none
	// and takes what the machine has free.
	CPUSize   float64 `json:"cpuSize"`
	MemSizeGB float64 `json:"memSizeGB"`
	// Stage says what a starting helper waits on ("Downloading the
	// helper's software"); empty once it runs.
	Stage string `json:"stage,omitempty"`
}

// Problem is one pod that won't run as it is.
type Problem struct {
	Session string `json:"session"`
	Pod     string `json:"pod"`
	// Reason is Kubernetes' own word (ImagePullBackOff, Unschedulable…);
	// Text says it plainly.
	Reason string `json:"reason"`
	Text   string `json:"text"`
}

const (
	gib               = 1 << 30
	reasonPullBackOff = "ImagePullBackOff"
	reasonCrashLoop   = "CrashLoopBackOff"
	reasonPulling     = "Pulling"
	containerAgent    = "agent"
	initWorkspace     = "workspace-perms"
	initInjectAgent   = "inject-agent"
)

// sessionPods lists the namespace's pods matching sel.
func (c *Client) sessionPods(ctx context.Context, pods *corev1.PodList, sel client.ListOption) error {
	return c.Kube.Client.List(ctx, pods, client.InNamespace(c.Kube.Namespace), sel)
}

// Monitor reads nodes, the namespace's session pods and their events,
// and the kubelet's usage numbers, in one pass.
func (c *Client) Monitor(ctx context.Context) (Monitor, error) {
	m := Monitor{Helpers: map[string]HelperUse{}}
	pods := &corev1.PodList{}
	if err := c.Kube.Client.List(ctx, pods, client.InNamespace(c.Kube.Namespace)); err != nil {
		return m, fmt.Errorf("list pods: %w", err)
	}
	var events []corev1.Event
	if anyStarting(pods.Items) {
		el := &corev1.EventList{}
		if c.Kube.Client.List(ctx, el, client.InNamespace(c.Kube.Namespace)) == nil {
			events = el.Items
		}
	}
	live := map[string]string{}    // pod -> session
	running := map[string]string{} // session -> pod, for the workspace size
	for i := range pods.Items {
		p := &pods.Items[i]
		session := p.Labels[workload.SessionLabel]
		if replaced(p) {
			m.Dead++
			continue
		}
		done := p.Status.Phase == corev1.PodFailed || p.Status.Phase == corev1.PodSucceeded
		if session == "" || p.DeletionTimestamp != nil || done {
			continue
		}
		live[p.Name] = session
		if pr, ok := podProblem(p); ok {
			pr.Session = session
			m.Problems = append(m.Problems, pr)
		}
		cpuSize, memSize := agentSize(p)
		m.Helpers[session] = HelperUse{CPU: -1, MemGB: -1, DiskGB: -1,
			CPUSize: cpuSize, MemSizeGB: memSize, Stage: podStage(p, events)}
		if p.Status.Phase == corev1.PodRunning {
			running[session] = p.Name
		}
	}
	slices.SortFunc(m.Problems, func(a, b Problem) int { return strings.Compare(a.Session, b.Session) })

	nodes := &corev1.NodeList{}
	if err := c.Kube.Client.List(ctx, nodes); err == nil {
		for _, n := range nodes.Items {
			u := NodeUse{NodeHealth: nodeHealth(n), CPUUsed: -1, MemUsedGB: -1,
				CPUTotal:   n.Status.Allocatable.Cpu().AsApproximateFloat64(),
				MemTotalGB: n.Status.Allocatable.Memory().AsApproximateFloat64() / gib}
			if s, ok := c.nodeSummary(ctx, n.Name); ok {
				u.DiskFreeGB, u.DiskTotalGB = s.disk()
				u.CPUUsed, u.MemUsedGB = s.Node.CPU.cores(), s.Node.Memory.gb()
				for _, ps := range s.Pods {
					session, ok := live[ps.PodRef.Name]
					if !ok || ps.PodRef.Namespace != c.Kube.Namespace {
						continue
					}
					h := m.Helpers[session]
					h.CPU, h.MemGB = ps.CPU.cores(), ps.Memory.gb()
					h.DiskGB = s.workspaceGB(ps.Volume)
					m.Helpers[session] = h
				}
			}
			m.Nodes = append(m.Nodes, u)
		}
	}
	// Where the kubelet couldn't tell, measure the workspace itself.
	for session, pod := range running {
		if h := m.Helpers[session]; h.DiskGB < 0 {
			h.DiskGB = c.workspaceSize(pod)
			m.Helpers[session] = h
		}
	}
	return m, nil
}

// Stage says what one session's pod is waiting on while it starts, or ""
// once it runs (or has no pod).
func (c *Client) Stage(ctx context.Context, session string) (string, error) {
	pods := &corev1.PodList{}
	if err := c.sessionPods(ctx, pods, client.MatchingLabels{workload.SessionLabel: session}); err != nil {
		return "", err
	}
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.DeletionTimestamp != nil || p.Status.Phase == corev1.PodFailed || p.Status.Phase == corev1.PodSucceeded {
			continue
		}
		if pr, ok := podProblem(p); ok {
			return pr.Text, nil
		}
		el := &corev1.EventList{}
		_ = c.Kube.Client.List(ctx, el, client.InNamespace(c.Kube.Namespace))
		return podStage(p, el.Items), nil
	}
	return "", nil
}

// CleanUp deletes the failed pods Monitor counts as Dead and says how
// many it removed. Running and starting pods are never touched, nor a
// failed pod nothing has replaced.
func (c *Client) CleanUp(ctx context.Context) (int, error) {
	pods := &corev1.PodList{}
	if err := c.Kube.Client.List(ctx, pods, client.InNamespace(c.Kube.Namespace)); err != nil {
		return 0, fmt.Errorf("list pods: %w", err)
	}
	n := 0
	for i := range pods.Items {
		p := &pods.Items[i]
		if !replaced(p) {
			continue
		}
		if err := c.Kube.Client.Delete(ctx, p); client.IgnoreNotFound(err) != nil {
			return n, fmt.Errorf("delete pod %s: %w", p.Name, err)
		}
		n++
	}
	return n, nil
}

// replaced is a failed pod a ReplicaSet owns: the ReplicaSet has started
// another in its place, so this one is only a leftover.
func replaced(p *corev1.Pod) bool {
	if p.Status.Phase != corev1.PodFailed {
		return false
	}
	for _, o := range p.OwnerReferences {
		if o.Kind == "ReplicaSet" {
			return true
		}
	}
	return false
}

func nodeHealth(n corev1.Node) NodeHealth {
	nh := NodeHealth{Name: n.Name, DiskFreeGB: -1, DiskTotalGB: -1}
	for _, cond := range n.Status.Conditions {
		on := cond.Status == corev1.ConditionTrue
		switch cond.Type {
		case corev1.NodeReady:
			nh.Ready = on
		case corev1.NodeDiskPressure:
			nh.DiskPressure = on
		case corev1.NodeMemoryPressure:
			nh.MemoryPressure = on
		}
	}
	return nh
}

func anyStarting(pods []corev1.Pod) bool {
	for i := range pods {
		if pods[i].Status.Phase == corev1.PodPending || (pods[i].Status.Phase == corev1.PodRunning && !podReady(&pods[i])) {
			return true
		}
	}
	return false
}

func podReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// podProblem names what keeps a pod from running, if anything does.
func podProblem(p *corev1.Pod) (Problem, bool) {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Reason == corev1.PodReasonUnschedulable {
			return Problem{Pod: p.Name, Reason: c.Reason, Text: "No room on the computer for it: " + firstLine(c.Message)}, true
		}
	}
	statuses := slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses)
	for _, s := range statuses {
		w := s.State.Waiting
		if w == nil {
			continue
		}
		switch w.Reason {
		case reasonPullBackOff, "ErrImagePull", "InvalidImageName":
			text := "Can't download its software (" + shortImage(s.Image) + ")"
			return Problem{Pod: p.Name, Reason: w.Reason, Text: text}, true
		case reasonCrashLoop:
			return Problem{Pod: p.Name, Reason: w.Reason, Text: "Keeps crashing on start (" + s.Name + ")"}, true
		case "CreateContainerConfigError", "CreateContainerError":
			return Problem{Pod: p.Name, Reason: w.Reason, Text: "Can't be started: " + firstLine(w.Message)}, true
		}
	}
	return Problem{}, false
}

// podStage says what a starting pod waits on, from its status and the
// newest event about it.
func podStage(p *corev1.Pod, events []corev1.Event) string {
	if podReady(p) {
		return ""
	}
	if p.Spec.NodeName == "" {
		return "Waiting for room on the computer"
	}
	var last *corev1.Event
	for i := range events {
		e := &events[i]
		if e.InvolvedObject.Name != p.Name {
			continue
		}
		if last == nil || eventTime(e).After(eventTime(last)) {
			last = e
		}
	}
	if last != nil && last.Reason == reasonPulling {
		return "Downloading its software (the first time takes a minute)"
	}
	for _, s := range p.Status.InitContainerStatuses {
		if s.State.Running != nil {
			if s.Name == initWorkspace {
				return "Preparing the workspace"
			}
			return "Setting up the agent"
		}
	}
	return "Starting the agent"
}

// eventTime is when an event last happened, whichever field the cluster
// filled.
func eventTime(e *corev1.Event) time.Time {
	switch {
	case !e.LastTimestamp.IsZero():
		return e.LastTimestamp.Time
	case !e.EventTime.IsZero():
		return e.EventTime.Time
	}
	return e.CreationTimestamp.Time
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	return s
}

func shortImage(img string) string {
	if i := strings.LastIndex(img, "/"); i >= 0 {
		return img[i+1:]
	}
	return img
}

// summary is the part of the kubelet's stats summary read here.
type summary struct {
	Node struct {
		CPU    cpuStat `json:"cpu"`
		Memory memStat `json:"memory"`
		FS     struct {
			Available *float64 `json:"availableBytes"`
			Capacity  *float64 `json:"capacityBytes"`
		} `json:"fs"`
	} `json:"node"`
	Pods []struct {
		PodRef struct {
			Name      string `json:"name"`
			Namespace string `json:"namespace"`
		} `json:"podRef"`
		CPU    cpuStat   `json:"cpu"`
		Memory memStat   `json:"memory"`
		Volume []volStat `json:"volume"`
	} `json:"pods"`
}

type volStat struct {
	Name     string   `json:"name"`
	Used     *float64 `json:"usedBytes"`
	Capacity *float64 `json:"capacityBytes"`
}

// workspaceGB is the workspace volume's used gigabytes, or -1. A volume
// that is just a folder on the node's disk (local-path) reports the whole
// disk as its own, which says nothing about the workspace: -1 too.
func (s summary) workspaceGB(vols []volStat) float64 {
	for _, v := range vols {
		if v.Name != "workspace" || v.Used == nil {
			continue
		}
		if v.Capacity != nil && s.Node.FS.Capacity != nil && *v.Capacity >= *s.Node.FS.Capacity*0.95 {
			return -1
		}
		return *v.Used / gib
	}
	return -1
}

type cpuStat struct {
	NanoCores *float64 `json:"usageNanoCores"`
}

func (s cpuStat) cores() float64 {
	if s.NanoCores == nil {
		return -1
	}
	return *s.NanoCores / 1e9
}

type memStat struct {
	WorkingSet *float64 `json:"workingSetBytes"`
}

func (s memStat) gb() float64 {
	if s.WorkingSet == nil {
		return -1
	}
	return *s.WorkingSet / gib
}

func (s summary) disk() (free, total float64) {
	if s.Node.FS.Available == nil || s.Node.FS.Capacity == nil {
		return -1, -1
	}
	return *s.Node.FS.Available / gib, *s.Node.FS.Capacity / gib
}

// nodeSummary reads the kubelet's stats summary for a node.
func (c *Client) nodeSummary(ctx context.Context, node string) (summary, bool) {
	var s summary
	rc, err := restClientFor(setGroupVersionV1(c.Kube.RESTConfig))
	if err != nil {
		return s, false
	}
	raw, err := rc.Get().AbsPath("/api/v1/nodes", node, "proxy", "stats", "summary").DoRaw(ctx)
	if err != nil || json.Unmarshal(raw, &s) != nil {
		return s, false
	}
	return s, true
}

// agentSize is the CPU cores and memory (GB) a pod's agent container was
// given: its CPU request, and its memory limit (or request).
func agentSize(p *corev1.Pod) (cpu, memGB float64) {
	for _, c := range p.Spec.Containers {
		if c.Name != containerAgent {
			continue
		}
		if q, ok := c.Resources.Requests[corev1.ResourceCPU]; ok {
			cpu = q.AsApproximateFloat64()
		}
		if q, ok := c.Resources.Limits[corev1.ResourceMemory]; ok {
			memGB = q.AsApproximateFloat64() / gib
		} else if q, ok := c.Resources.Requests[corev1.ResourceMemory]; ok {
			memGB = q.AsApproximateFloat64() / gib
		}
	}
	return cpu, memGB
}
