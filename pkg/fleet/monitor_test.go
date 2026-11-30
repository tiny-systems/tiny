package fleet

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/tiny-systems/tiny/internal/kube"
	"github.com/tiny-systems/tiny/internal/sessions"
	"github.com/tiny-systems/tiny/internal/workload"
)

func sessionPod(name, session string, phase corev1.PodPhase) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: name,
			Labels:          map[string]string{workload.SessionLabel: session},
			OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: session + "-rs", APIVersion: "apps/v1"}}},
		Status: corev1.PodStatus{Phase: phase},
	}
}

func monitorClient(t *testing.T, objs ...client.Object) (*Client, client.Client) {
	t.Helper()
	s := runtime.NewScheme()
	if err := corev1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	kc := clientfake.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build()
	return &Client{Store: &sessions.Store{Kube: &kube.Client{Client: kc, Namespace: "agents",
		RESTConfig: &rest.Config{Host: "http://127.0.0.1:1"}}}}, kc
}

func TestMonitorCountsDeadAndNamesProblems(t *testing.T) {
	running := sessionPod("fern-a", "s-fern", corev1.PodRunning)
	running.Spec.NodeName = "box"
	running.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}

	pulling := sessionPod("basil-a", "s-basil", corev1.PodPending)
	pulling.Spec.NodeName = "box"
	ev := &corev1.Event{ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: "e1"},
		InvolvedObject: corev1.ObjectReference{Name: "basil-a"}, Reason: "Pulling",
		LastTimestamp: metav1.NewTime(time.Now())}

	stuck := sessionPod("ivy-a", "s-ivy", corev1.PodPending)
	stuck.Spec.NodeName = "box"
	stuck.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "agent", Image: "ghcr.io/tiny-systems/agent:nope",
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reasonPullBackOff}}}}

	unplaced := sessionPod("oak-a", "s-oak", corev1.PodPending)
	unplaced.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse,
		Reason: corev1.PodReasonUnschedulable, Message: "0/1 nodes are available: 1 Insufficient memory."}}

	dead1 := sessionPod("fern-old1", "s-fern", corev1.PodFailed)
	dead2 := sessionPod("fern-old2", "s-fern", corev1.PodFailed)
	other := sessionPod("tiny-web", "", corev1.PodFailed)
	other.Labels = nil

	lone := sessionPod("by-hand", "", corev1.PodFailed)
	lone.Labels, lone.OwnerReferences = nil, nil
	c, _ := monitorClient(t, running, pulling, ev, stuck, unplaced, dead1, dead2, other, lone)
	m, err := c.Monitor(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if m.Dead != 3 {
		t.Fatalf("dead %d, want 3 (replaced pods of sessions and services; not a pod nothing replaced)", m.Dead)
	}
	if h := m.Helpers["s-fern"]; h.Stage != "" || h.CPU != -1 {
		t.Fatalf("running helper %+v: no stage, usage unknown without a kubelet", h)
	}
	if st := m.Helpers["s-basil"].Stage; st == "" || st[:11] != "Downloading" {
		t.Fatalf("pulling stage %q", st)
	}
	if st := m.Helpers["s-oak"].Stage; st != "Waiting for room on the computer" {
		t.Fatalf("unplaced stage %q", st)
	}
	if len(m.Problems) != 2 || m.Problems[0].Session != "s-ivy" || m.Problems[0].Reason != reasonPullBackOff ||
		m.Problems[1].Session != "s-oak" || m.Problems[1].Reason != corev1.PodReasonUnschedulable {
		t.Fatalf("problems %+v", m.Problems)
	}

	st, err := c.Stage(t.Context(), "s-basil")
	if err != nil || st[:11] != "Downloading" {
		t.Fatalf("Stage = %q, %v", st, err)
	}
	if st, _ := c.Stage(t.Context(), "s-ivy"); st == "" {
		t.Fatal("Stage of a stuck pod names the problem")
	}
}

func TestCleanUpDeletesOnlyFailedSessionPods(t *testing.T) {
	keep := sessionPod("fern-a", "s-fern", corev1.PodRunning)
	starting := sessionPod("fern-b", "s-fern", corev1.PodPending)
	dead := sessionPod("fern-old", "s-fern", corev1.PodFailed)
	other := sessionPod("tiny-web", "", corev1.PodFailed)
	other.Labels = nil
	lone := sessionPod("by-hand", "", corev1.PodFailed)
	lone.Labels, lone.OwnerReferences = nil, nil
	c, kc := monitorClient(t, keep, starting, dead, other, lone)
	n, err := c.CleanUp(t.Context())
	if err != nil || n != 2 {
		t.Fatalf("CleanUp = %d, %v; want 2", n, err)
	}
	left := &corev1.PodList{}
	if err := kc.List(t.Context(), left); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, p := range left.Items {
		names[p.Name] = true
	}
	if names["fern-old"] || names["tiny-web"] || !names["fern-a"] || !names["fern-b"] || !names["by-hand"] {
		t.Fatalf("left %v", names)
	}
}

func TestAgentSizeReadsTheAgentContainer(t *testing.T) {
	q := resource.MustParse
	p := &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{
		{Name: "controller", Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: q("1")}}},
		{Name: "agent", Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: q("2"), corev1.ResourceMemory: q("4Gi")},
			Limits:   corev1.ResourceList{corev1.ResourceMemory: q("4Gi")},
		}},
	}}}
	if cpu, mem := agentSize(p); cpu != 2 || mem != 4 {
		t.Fatalf("agentSize = %v cores, %v GB; want 2, 4", cpu, mem)
	}
	bare := &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "agent"}}}}
	if cpu, mem := agentSize(bare); cpu != 0 || mem != 0 {
		t.Fatalf("no size = %v, %v; want 0, 0", cpu, mem)
	}
}
