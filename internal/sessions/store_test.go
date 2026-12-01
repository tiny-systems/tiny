package sessions

import (
	"context"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/kube"
	"github.com/tiny-systems/tiny/internal/workload"
)

func runningPod(session string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: session + "-agent"},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{{
				Name:  "agent",
				State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
			}},
		},
	}
}

func session(name, phase string, age time.Duration, now time.Time) agentsv1.Session {
	return agentsv1.Session{
		ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: metav1.NewTime(now.Add(-age))},
		Spec:       agentsv1.SessionSpec{Task: "task of " + name},
		Status:     agentsv1.SessionStatus{Phase: agentsv1.SessionPhase(phase)},
	}
}

func question(name, sessionName, text, answer string, age time.Duration, now time.Time) agentsv1.Question {
	q := agentsv1.Question{
		ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: metav1.NewTime(now.Add(-age))},
		Spec:       agentsv1.QuestionSpec{Text: text, Session: agentsv1.SessionRef{Name: sessionName}},
	}
	q.Status.Answer = answer
	return q
}

// The screen's core truths: rows keep CREATION order (nothing jumps when a
// question arrives — the ✳ glyph is the signal, position is not), answered
// questions don't count, the newest open question represents its session.
func TestJoinKeepsCreationOrder(t *testing.T) {
	now := time.Now()
	snap := join(
		[]agentsv1.Session{
			session("api-fix", "Running", 1*time.Minute, now),
			session("flaky", "Running", 3*time.Hour, now),
			session("done", "Done", 5*time.Hour, now),
		},
		[]agentsv1.Question{
			question("q-old", "flaky", "old question", "", 2*time.Hour, now),
			question("q-new", "flaky", "newest question", "", 1*time.Minute, now),
			question("q-ans", "api-fix", "already answered", "yes", 1*time.Hour, now),
		},
		map[string]*corev1.Pod{
			"api-fix": runningPod("api-fix"),
			"flaky":   runningPod("flaky"),
			// "done" has no pod: a finished session's workload is gone.
		},
		now,
	)

	// Oldest first, question or not: done(5h), flaky(3h), api-fix(1m).
	for i, want := range []string{"done", "flaky", "api-fix"} {
		if snap.Rows[i].Name != want {
			t.Fatalf("row%d = %s, want %s — creation order must hold", i, snap.Rows[i].Name, want)
		}
	}
	flaky := snap.Rows[1]
	if !flaky.NeedsHuman() || flaky.Question.Name != "q-new" {
		t.Fatalf("newest open question must represent flaky: %+v", flaky.Question)
	}
	if snap.Rows[2].NeedsHuman() {
		t.Fatalf("an answered question must not mark a row: %+v", snap.Rows[2])
	}
	if g := flaky.Glyph(); g != "✳" {
		t.Fatalf("glyph %q", g)
	}
	if g := snap.Rows[0].Glyph(); g != "✓" {
		t.Fatalf("done glyph %q", g)
	}
}

// A question nobody can place still reaches the screen — someone is waiting.
func TestJoinKeepsUnattributedQuestions(t *testing.T) {
	now := time.Now()
	snap := join(nil, []agentsv1.Question{question("q-x", "", "hello?", "", time.Minute, now)}, nil, now)
	if len(snap.Loose) != 1 || snap.Loose[0].Spec.Text != "hello?" {
		t.Fatalf("loose = %+v", snap.Loose)
	}
}

// The megaphone reaches every unfinished session and only those: Done and
// deleting sessions are skipped, everyone else gets the same durable inbox
// line even when one delivery fails.
func TestBroadcastSkipsFinishedSessions(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := agentsv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	running := session("api-fix", "Running", time.Hour, now)
	pending := session("fresh", "", time.Minute, now)
	done := session("shipped", "Done", 2*time.Hour, now)
	for _, se := range []*agentsv1.Session{&running, &pending, &done} {
		se.Namespace = "default"
	}
	fc := clientfake.NewClientBuilder().WithScheme(scheme).
		WithObjects(&running, &pending, &done).Build()
	store := &Store{Kube: &kube.Client{Client: fc, Namespace: "default"}}

	delivered, err := store.Broadcast(t.Context(), "demo at 10 — wrap up")
	if err != nil {
		t.Fatalf("broadcast: %v", err)
	}
	if len(delivered) != 2 {
		t.Fatalf("delivered = %v, want api-fix and fresh", delivered)
	}
	for _, name := range []string{"api-fix", "fresh"} {
		se := &agentsv1.Session{}
		if err := fc.Get(t.Context(), client.ObjectKey{Namespace: "default", Name: name}, se); err != nil {
			t.Fatal(err)
		}
		if len(se.Spec.Inbox) != 1 || se.Spec.Inbox[0].Text != "demo at 10 — wrap up" {
			t.Fatalf("%s inbox = %+v", name, se.Spec.Inbox)
		}
	}
	se := &agentsv1.Session{}
	if err := fc.Get(t.Context(), client.ObjectKey{Namespace: "default", Name: "shipped"}, se); err != nil {
		t.Fatal(err)
	}
	if len(se.Spec.Inbox) != 0 {
		t.Fatalf("done session got broadcast: %+v", se.Spec.Inbox)
	}
}

// A namespace nobody has configured comes up contained. One that HAS a
// switchboard is left exactly as its owner set it — flipping a control
// someone relies on is a surprise, not a default.
func TestEgressDefaultsOnOnlyForUnconfiguredNamespaces(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		cm   *corev1.ConfigMap
		want bool
	}{
		{"never configured", nil, true},
		{"predates the add-on", &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: settingsCM},
			Data:       map[string]string{"zot": trueWord},
		}, false},
		{"explicitly turned off", &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: settingsCM},
			Data:       map[string]string{keyEgress: "false"},
		}, false},
		{"explicitly on", &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: settingsCM},
			Data:       map[string]string{keyEgress: trueWord},
		}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := clientfake.NewClientBuilder().WithScheme(scheme)
			if tc.cm != nil {
				b = b.WithObjects(tc.cm)
			}
			s := &Store{Kube: &kube.Client{Client: b.Build(), Namespace: "team-a"}}
			got, err := s.LoadSettings(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if got.Egress != tc.want {
				t.Fatalf("Egress = %v, want %v", got.Egress, tc.want)
			}
		})
	}
}

// The first delivery is the one that creates the session, so stamping the
// origin before it exists loses it exactly when it matters. SetOrigin is a
// no-op on a missing session by design; the caller has to order it right.
func TestSetOriginNeedsTheSessionToExist(t *testing.T) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, agentsv1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	se := &agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: "root"}}
	fc := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(se).Build()
	s := &Store{Kube: &kube.Client{Client: fc, Namespace: "agents"}}

	// Missing session: silently does nothing, which is the trap.
	if err := s.SetOrigin(t.Context(), "nope", "github:owner/repo#1"); err != nil {
		t.Fatalf("missing session should be a no-op, got %v", err)
	}
	// Existing session: the annotation lands.
	if err := s.SetOrigin(t.Context(), "root", "github:owner/repo#5"); err != nil {
		t.Fatal(err)
	}
	var got agentsv1.Session
	if err := fc.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "root"}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Annotations[OriginAnnotation] != "github:owner/repo#5" {
		t.Fatalf("origin = %q, want the stamped value", got.Annotations[OriginAnnotation])
	}
}

// DeleteAll must remove every session and report the count. It is gated in
// the UI behind a typed confirmation; this covers the store side.
func TestDeleteAll(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := agentsv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	a := session("a", "Running", time.Hour, now)
	b := session("b", "Done", time.Hour, now)
	c := session("c", "", time.Minute, now)
	for _, se := range []*agentsv1.Session{&a, &b, &c} {
		se.Namespace = "agents"
	}
	fc := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(&a, &b, &c).Build()
	s := &Store{Kube: &kube.Client{Client: fc, Namespace: "agents"}}

	n, err := s.DeleteAll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("deleted %d, want 3", n)
	}
	var left agentsv1.SessionList
	if err := fc.List(t.Context(), &left, client.InNamespace("agents")); err != nil {
		t.Fatal(err)
	}
	if len(left.Items) != 0 {
		t.Fatalf("%d sessions survived DeleteAll", len(left.Items))
	}
}

// Pause scales the workload to zero and marks the session; Resume undoes
// both. The PVC and Session object must survive — only the pod goes.
func TestPauseResume(t *testing.T) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{agentsv1.AddToScheme, appsv1.AddToScheme, corev1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	se := session("root", "Running", time.Hour, now)
	se.Namespace = "agents"
	one := int32(1)
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: "root-agent"},
		Spec: appsv1.DeploymentSpec{Replicas: &one, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: agentContainer, Image: "ghcr.io/tiny-systems/agent:main", ImagePullPolicy: corev1.PullAlways}},
		}}},
	}
	fc := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(&se, dep).Build()
	s := &Store{Kube: &kube.Client{Client: fc, Namespace: "agents"}}
	// A released client: waking moves the helper off ":main".
	t.Cleanup(func() { workload.DefaultImageTag = "main" })
	workload.SetDefaultImageTag("v0.19.15")

	if err := s.Pause(t.Context(), "root"); err != nil {
		t.Fatal(err)
	}
	var d appsv1.Deployment
	_ = fc.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "root-agent"}, &d)
	if *d.Spec.Replicas != 0 {
		t.Fatalf("after pause replicas = %d, want 0", *d.Spec.Replicas)
	}
	var got agentsv1.Session
	_ = fc.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "root"}, &got)
	if got.Annotations[PausedAnnotation] != trueWord {
		t.Fatal("session not marked paused")
	}

	if err := s.Resume(t.Context(), "root"); err != nil {
		t.Fatal(err)
	}
	_ = fc.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "root-agent"}, &d)
	if *d.Spec.Replicas != 1 {
		t.Fatalf("after resume replicas = %d, want 1", *d.Spec.Replicas)
	}
	if c := d.Spec.Template.Spec.Containers[0]; c.Image != "ghcr.io/tiny-systems/agent:0.19.15" || c.ImagePullPolicy != corev1.PullIfNotPresent {
		t.Fatalf("after resume agent = %s %s, want the release image, pulled if not present", c.Image, c.ImagePullPolicy)
	}
	_ = fc.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "root"}, &got)
	if got.Annotations[PausedAnnotation] == trueWord {
		t.Fatal("paused annotation not cleared on resume")
	}
}

// `tiny new --runtime-class gvisor` against a cluster whose CRD predates the
// field must not start an unsandboxed session. Create refuses, and nothing
// is left behind.
func TestCreateRefusesWhenTheClusterPrunesAField(t *testing.T) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, agentsv1.AddToScheme, appsv1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	fc := interceptor.NewClient(clientfake.NewClientBuilder().WithScheme(scheme).Build(), interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if s, ok := obj.(*agentsv1.Session); ok {
				s.Spec.RuntimeClassName = ""
			}
			return c.Create(ctx, obj, opts...)
		},
	})
	store := &Store{Kube: &kube.Client{Client: fc, Namespace: "agents"}}
	_, err := store.Create(t.Context(), CreateOpts{Name: "gv", Task: "t", RuntimeClass: "gvisor"})
	if err == nil || !strings.Contains(err.Error(), "runtimeClassName") {
		t.Fatalf("want a refusal naming runtimeClassName, got %v", err)
	}
	var list agentsv1.SessionList
	if err := fc.List(t.Context(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 0 {
		t.Fatalf("refused create left %d session(s) behind", len(list.Items))
	}
	var deps appsv1.DeploymentList
	if err := fc.List(t.Context(), &deps); err != nil {
		t.Fatal(err)
	}
	if len(deps.Items) != 0 {
		t.Fatal("a workload was created for a refused session")
	}
}

// Switching the allow-list on must not cut off the helpers already in the
// garden: each one's pod moves onto the proxy (it restarts once).
func TestRefreshEgressRewiresExistingHelpers(t *testing.T) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{agentsv1.AddToScheme, appsv1.AddToScheme, corev1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	one := int32(1)
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: "root-agent", Labels: map[string]string{workload.SessionLabel: "root"}},
		Spec: appsv1.DeploymentSpec{Replicas: &one, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: agentContainer, Env: []corev1.EnvVar{{Name: "HTTPS_PROXY"}, {Name: "NO_PROXY"}}}},
		}}},
	}
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: settingsCM}, Data: map[string]string{keyEgress: trueWord, keyEgressProxy: trueWord}}
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: "tiny-egress"}, Spec: corev1.ServiceSpec{ClusterIP: "10.43.1.2"}}
	fc := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(dep, cm, svc).Build()
	s := &Store{Kube: &kube.Client{Client: fc, Namespace: "agents"}}

	if err := s.refreshEgress(t.Context()); err != nil {
		t.Fatal(err)
	}
	var d appsv1.Deployment
	_ = fc.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "root-agent"}, &d)
	pod := d.Spec.Template.Spec
	if got := pod.Containers[0].Env[0].Value; got != "http://10.43.1.2:3128" {
		t.Fatalf("HTTPS_PROXY = %q, want the garden's proxy", got)
	}
	if pod.DNSConfig == nil || pod.DNSConfig.Nameservers[0] != "10.43.1.2" {
		t.Fatalf("DNS = %+v, want the proxy as resolver", pod.DNSConfig)
	}
}

// An agent that exits on an explained error every few minutes and is
// started again reads as stuck with its reason, not as running.
func TestLivePhaseRestartLoop(t *testing.T) {
	pod := func(restarts int32, msg string, ago time.Duration) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "p"},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
				Name:         agentContainer,
				RestartCount: restarts,
				State:        corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
				LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
					ExitCode: 1, Message: msg, FinishedAt: metav1.NewTime(time.Now().Add(-ago)),
				}},
			}}},
		}
	}
	handoff := "tiny: handoff never arrived after 10 minutes"
	if phase, _, msg := livePhase(pod(69, handoff, 5*time.Minute)); phase != "stuck" || msg != "Keeps restarting: handoff never arrived after 10 minutes" {
		t.Fatalf("looping: %q %q", phase, msg)
	}
	for name, p := range map[string]*corev1.Pod{
		"one restart":     pod(1, handoff, time.Minute),
		"no reason (OOM)": pod(5, "", time.Minute),
		"long ago":        pod(5, handoff, time.Hour),
	} {
		if phase, _, _ := livePhase(p); phase != string(agentsv1.SessionRunning) {
			t.Errorf("%s: phase %q", name, phase)
		}
	}
}
