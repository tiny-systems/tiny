package sessions

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestBetterPodSkipsLeftovers(t *testing.T) {
	at := func(min int) metav1.Time {
		return metav1.NewTime(time.Unix(0, 0).Add(time.Duration(min) * time.Minute))
	}
	pod := func(name string, created int, phase corev1.PodPhase, deleting bool) *corev1.Pod {
		p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: at(created)}, Status: corev1.PodStatus{Phase: phase}}
		if deleting {
			now := at(99)
			p.DeletionTimestamp = &now
		}
		return p
	}
	evicted := pod("evicted", 1, corev1.PodFailed, false)
	newerEvicted := pod("newer-evicted", 5, corev1.PodFailed, false)
	live := pod("live", 3, corev1.PodRunning, false)
	starting := pod("booting", 4, corev1.PodPending, false)
	dying := pod("dying", 6, corev1.PodRunning, true)

	pick := func(pods ...*corev1.Pod) string {
		var cur *corev1.Pod
		for _, p := range pods {
			if cur == nil || betterPod(p, cur) {
				cur = p
			}
		}
		return cur.Name
	}
	for _, c := range []struct {
		want string
		pods []*corev1.Pod
	}{
		{"live", []*corev1.Pod{evicted, live, newerEvicted}},
		{"live", []*corev1.Pod{dying, live}},
		{"booting", []*corev1.Pod{live, starting, evicted}},
		{"newer-evicted", []*corev1.Pod{evicted, newerEvicted, dying}},
	} {
		if got := pick(c.pods...); got != c.want {
			t.Errorf("picked %s, want %s", got, c.want)
		}
	}
}
