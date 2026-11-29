package fleet

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const stagePodName = "s-a-agent-1"

func stagePod(node string, init, main []corev1.ContainerStatus, ready bool) *corev1.Pod {
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: stagePodName},
		Spec: corev1.PodSpec{
			NodeName: node,
			InitContainers: []corev1.Container{
				{Name: initWorkspace, Image: "busybox:1.36"},
				{Name: initInjectAgent, Image: "agent:1"},
			},
			Containers: []corev1.Container{{Name: containerAgent, Image: "agent:1"}},
		},
		Status: corev1.PodStatus{InitContainerStatuses: init, ContainerStatuses: main},
	}
	if ready {
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	}
	return p
}

func states(steps []StartStep) string {
	var b strings.Builder
	for _, s := range steps {
		b.WriteString(s.State[:1])
	}
	return b.String()
}

func TestStartSteps(t *testing.T) {
	ended := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}}
	running := corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	waiting := corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}}
	backoff := corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reasonPullBackOff}}
	st := func(states ...corev1.ContainerState) []corev1.ContainerStatus {
		out := make([]corev1.ContainerStatus, len(states))
		for i, s := range states {
			out[i] = corev1.ContainerStatus{Name: containerAgent, Image: "agent:1", State: s}
		}
		return out
	}
	node := &corev1.Node{Status: corev1.NodeStatus{Images: []corev1.ContainerImage{
		{Names: []string{"busybox:1.36", "agent:1"}, SizeBytes: 900 << 20},
	}}}
	pulling := []corev1.Event{{
		InvolvedObject: corev1.ObjectReference{Name: stagePodName},
		Reason:         reasonPulling, Message: `Pulling image "agent:1"`,
	}}
	unscheduled := stagePod("", nil, nil, false)
	unscheduled.Status.Conditions = []corev1.PodCondition{{
		Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Message: "0/1 nodes: Insufficient memory",
	}}

	for _, c := range []struct {
		name   string
		pod    *corev1.Pod
		events []corev1.Event
		want   string
	}{
		{"no pod", nil, nil, "nttt"},
		{"no room", unscheduled, nil, "fttt"},
		{"pulling", stagePod("n1", st(waiting, waiting), nil, false), pulling, "dntt"},
		{"pull fails", stagePod("n1", st(backoff), nil, false), nil, "dftt"},
		{"init running", stagePod("n1", st(ended, running), st(waiting), false), nil, "ddnt"},
		{"agent setting up", stagePod("n1", st(ended, ended), st(running), false), nil, "dddn"},
		{"ready", stagePod("n1", st(ended, ended), st(running), true), nil, "dddd"},
	} {
		if got := states(startSteps(c.pod, node, c.events)); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func TestStripANSI(t *testing.T) {
	if got := stripANSI("\x1b[1;32mok\x1b[0m done"); got != "ok done" {
		t.Errorf("%q", got)
	}
}

func TestImageIn(t *testing.T) {
	if got := imageIn(`Pulling image "ghcr.io/x/agent:0.19.15"`); got != "ghcr.io/x/agent:0.19.15" {
		t.Errorf("%q", got)
	}
}
