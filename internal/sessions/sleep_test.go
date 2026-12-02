package sessions

import (
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/kube"
)

// sleepFixture is a session whose pod put itself to sleep: status asleep,
// Deployment at zero.
func sleepFixture(t *testing.T, paused bool) (*Store, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{agentsv1.AddToScheme, appsv1.AddToScheme, corev1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	se := session("nap", "Running", time.Hour, time.Now())
	se.Namespace = "agents"
	se.Status.Asleep = true
	if paused {
		se.Annotations = map[string]string{PausedAnnotation: trueWord}
	}
	zero := int32(0)
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: "nap-agent"},
		Spec: appsv1.DeploymentSpec{Replicas: &zero, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: agentContainer, Image: "ghcr.io/tiny-systems/agent:main"}},
		}}},
	}
	fc := clientfake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&agentsv1.Session{}).WithObjects(&se, dep).Build()
	return &Store{Kube: &kube.Client{Client: fc, Namespace: "agents"}}, fc
}

func replicas(t *testing.T, c client.Client) int32 {
	t.Helper()
	var d appsv1.Deployment
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "nap-agent"}, &d); err != nil {
		t.Fatal(err)
	}
	return *d.Spec.Replicas
}

func napping(t *testing.T, c client.Client) *agentsv1.Session {
	t.Helper()
	var se agentsv1.Session
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "nap"}, &se); err != nil {
		t.Fatal(err)
	}
	return &se
}

// A message to a sleeping session lands in its inbox and wakes it.
func TestMessageWakesASleepingSession(t *testing.T) {
	s, c := sleepFixture(t, false)
	if err := s.SendText(t.Context(), "nap", "are you there?"); err != nil {
		t.Fatal(err)
	}
	if n := replicas(t, c); n != 1 {
		t.Fatalf("replicas after a message = %d, want 1", n)
	}
	se := napping(t, c)
	// The new pod clears the mark once its agent takes input; until then
	// the fleet shows it waking.
	if !se.Status.Asleep {
		t.Fatal("the client cleared the asleep mark; the pod must, when its agent is ready")
	}
	if len(se.Spec.Inbox) != 1 || se.Spec.Inbox[0].Text != "are you there?" {
		t.Fatalf("inbox = %+v", se.Spec.Inbox)
	}
}

// Pausing is a person's decision: a message waits in the inbox and the
// session stays down until it is resumed.
func TestMessageLeavesAPausedSessionPaused(t *testing.T) {
	s, c := sleepFixture(t, true)
	if err := s.SendText(t.Context(), "nap", "later"); err != nil {
		t.Fatal(err)
	}
	if n := replicas(t, c); n != 0 {
		t.Fatalf("a paused session woke: replicas = %d", n)
	}
	if woke, err := s.Wake(t.Context(), "nap"); err != nil || woke {
		t.Fatalf("Wake on a paused session = %v, %v", woke, err)
	}
}

// The fleet shows a sleeping session as asleep, and a paused one as
// paused only.
func TestRowAsleep(t *testing.T) {
	for _, paused := range []bool{false, true} {
		s, _ := sleepFixture(t, paused)
		snap, err := s.Load(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		r := snap.Rows[0]
		if r.Asleep == paused || r.Paused != paused {
			t.Fatalf("paused=%v: row asleep=%v paused=%v", paused, r.Asleep, r.Paused)
		}
		want := "☾"
		if paused {
			want = "⏸"
		}
		if g := r.Glyph(); g != want {
			t.Fatalf("paused=%v: glyph %q, want %q", paused, g, want)
		}
	}
}

func TestSetIdleSleep(t *testing.T) {
	s, c := sleepFixture(t, false)
	two := int32(120)
	if err := s.SetIdleSleep(t.Context(), "nap", &two); err != nil {
		t.Fatal(err)
	}
	if m := napping(t, c).Spec.IdleSleepMinutes; m == nil || *m != 120 {
		t.Fatalf("idle sleep = %v, want 120", m)
	}
	if err := s.SetIdleSleep(t.Context(), "nap", nil); err != nil {
		t.Fatal(err)
	}
	if m := napping(t, c).Spec.IdleSleepMinutes; m != nil {
		t.Fatalf("default left %d", *m)
	}
}

// While the woken pod is up but its agent isn't ready, the session reads
// as waking, not asleep and not waiting.
func TestRowWaking(t *testing.T) {
	se := session("nap", "Running", time.Hour, time.Now())
	se.Status.Asleep = true
	se.Status.Turn = "idle"
	up := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "nap-agent-1-a"}}
	r := join([]agentsv1.Session{se}, nil, map[string]*corev1.Pod{"nap": up}, time.Now()).Rows[0]
	if !r.Waking || r.Asleep || phaseWord(r) != "waking up" {
		t.Fatalf("waking=%v asleep=%v word=%q", r.Waking, r.Asleep, phaseWord(r))
	}
	// The pod that just went to sleep, terminating: still asleep.
	gone := up.DeepCopy()
	gone.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	r = join([]agentsv1.Session{se}, nil, map[string]*corev1.Pod{"nap": gone}, time.Now()).Rows[0]
	if r.Waking || !r.Asleep {
		t.Fatalf("terminating pod: waking=%v asleep=%v", r.Waking, r.Asleep)
	}
}
