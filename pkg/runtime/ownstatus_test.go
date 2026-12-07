package runtime

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/tools"
)

// TestSessionWritesOnlyItsOwnStatus: the Role lets a session's pod write
// sessions/status in its namespace; the admission policy narrows that to
// its own Session, so it can't rewrite another's status or send in its name.
func TestSessionWritesOnlyItsOwnStatus(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS not set; run via make test")
	}
	env := &envtest.Environment{}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Stop() })
	ctx := context.Background()
	if err := Init(ctx, cfg, "bp", Options{}); err != nil {
		t.Fatal(err)
	}
	scheme := runtime.NewScheme()
	if err := agentsv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	admin, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"s-a", "s-b"} {
		if err := admin.Create(ctx, &agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: "bp"}}); err != nil {
			t.Fatal(err)
		}
	}
	// s-a's pod, as the API server sees it: the session service account,
	// with the pod name the kubelet's token carries.
	podCfg := rest.CopyConfig(cfg)
	podCfg.Impersonate = rest.ImpersonationConfig{
		UserName: "system:serviceaccount:bp:tiny-session",
		Groups:   []string{"system:serviceaccounts", "system:serviceaccounts:bp", "system:authenticated"},
		Extra:    map[string][]string{"authentication.kubernetes.io/pod-name": {"s-a-agent-6d4f9c7b8-x2k9p"}},
	}
	pod, err := client.New(podCfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	write := func(name string) error {
		se := &agentsv1.Session{}
		if err := pod.Get(ctx, client.ObjectKey{Namespace: "bp", Name: name}, se); err != nil {
			return err
		}
		se.Status.Sent = []agentsv1.PeerMessage{{ID: "m-1", To: "s-b", Text: "hello", At: metav1.Now()}}
		return pod.Status().Update(ctx, se)
	}
	// Policies take a moment to load in a fresh API server.
	deadline := time.Now().Add(30 * time.Second)
	for {
		err = write("s-b")
		if err != nil && strings.Contains(err.Error(), "only write its own status") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("writing another session's status must be refused by the policy, got %v", err)
		}
		time.Sleep(500 * time.Millisecond)
	}
	if err := write("s-a"); err != nil {
		t.Fatalf("its own status must stay writable: %v", err)
	}
	// A finished run's outcome and comment are what people approved
	// against: the lead can't change them afterwards.
	setRun := func(r *agentsv1.RunState) error {
		se := &agentsv1.Session{}
		if err := pod.Get(ctx, client.ObjectKey{Namespace: "bp", Name: "s-a"}, se); err != nil {
			return err
		}
		se.Status.Run = r
		return pod.Status().Update(ctx, se)
	}
	if err := setRun(&agentsv1.RunState{Round: 1}); err != nil {
		t.Fatalf("an open run's state must be writable: %v", err)
	}
	if err := setRun(&agentsv1.RunState{Round: 1, Outcome: "decided", Decision: "approve", Comment: "LGTM"}); err != nil {
		t.Fatalf("finishing a run: %v", err)
	}
	changed := &agentsv1.RunState{Round: 1, Outcome: "decided", Decision: "approve", Comment: "rm -rf"}
	if err := setRun(changed); err == nil {
		t.Error("a finished run's comment was changed")
	}
	if err := setRun(nil); err == nil {
		t.Error("a finished run's state was erased")
	}
	checkVerdictRounds(t, ctx, pod)
	// Names that could make a pod name pass for another session's.
	for _, n := range []string{"s-a-agent-abcde", strings.Repeat("a", 41)} {
		err := admin.Create(ctx, &agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: "bp"}})
		if err == nil || !strings.Contains(err.Error(), "at most 40 characters") {
			t.Errorf("%s: want the name refused, got %v", n, err)
		}
	}
	gen := &agentsv1.Session{ObjectMeta: metav1.ObjectMeta{GenerateName: "s-", Namespace: "bp"}}
	if err := admin.Create(ctx, gen); err != nil {
		t.Errorf("a generated s- name must pass: %v", err)
	}
}

// A seat's vote changes only in a later round, so it can't be rewritten
// at will after the run is counted.
func checkVerdictRounds(t *testing.T, ctx context.Context, pod client.Client) {
	t.Helper()
	vote := func(decision string, round int32) error {
		se := &agentsv1.Session{}
		if err := pod.Get(ctx, client.ObjectKey{Namespace: "bp", Name: "s-a"}, se); err != nil {
			return err
		}
		se.Status.Verdict = &agentsv1.Verdict{Decision: decision, Confidence: 50, Round: round, At: metav1.Now()}
		return pod.Status().Update(ctx, se)
	}
	if err := vote("approve", 0); err != nil {
		t.Fatalf("first vote: %v", err)
	}
	if err := vote("reject", 0); err == nil {
		t.Error("a vote was changed within its round")
	}
	if err := vote("reject", 1); err != nil {
		t.Errorf("revision in the next round: %v", err)
	}
	if err := vote("approve", 4); err == nil {
		t.Error("round 4 accepted")
	}
}

// TestSessionSendEndToEnd: session_send from s-a's pod, with that pod's
// own rights, lands in s-a's status; s-b's pod can read it there. The real
// CRD accepts the message and the policy lets it through.
func TestSessionSendEndToEnd(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS not set; run via make test")
	}
	env := &envtest.Environment{}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Stop() })
	ctx := context.Background()
	if err := Init(ctx, cfg, "bp", Options{}); err != nil {
		t.Fatal(err)
	}
	scheme := runtime.NewScheme()
	if err := agentsv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	admin, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"s-a", "s-b"} {
		if err := admin.Create(ctx, &agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: "bp"}}); err != nil {
			t.Fatal(err)
		}
	}
	podClient := func(pod string) client.Client {
		c := rest.CopyConfig(cfg)
		c.Impersonate = rest.ImpersonationConfig{
			UserName: "system:serviceaccount:bp:tiny-session",
			Groups:   []string{"system:serviceaccounts", "system:serviceaccounts:bp", "system:authenticated"},
			Extra:    map[string][]string{"authentication.kubernetes.io/pod-name": {pod}},
		}
		cl, err := client.New(c, client.Options{Scheme: scheme})
		if err != nil {
			t.Fatal(err)
		}
		return cl
	}
	t.Setenv("TINY_SESSION_NAME", "s-a")
	srv := &tools.Server{Client: podClient("s-a-agent-6d4f9c7b8-x2k9p"), Namespace: "bp"}
	id, err := tools.SendForTest(ctx, srv, "s-b", "Review fix-login, please.")
	if err != nil {
		t.Fatal(err)
	}
	list := &agentsv1.SessionList{}
	if err := podClient("s-b-agent-7c9d8f6b5-q4w8z").List(ctx, list, client.InNamespace("bp")); err != nil {
		t.Fatal(err)
	}
	for _, it := range list.Items {
		if it.Name != "s-a" {
			continue
		}
		for _, m := range it.Status.Sent {
			if m.ID == id && m.To == "s-b" && m.Text == "Review fix-login, please." {
				return
			}
		}
	}
	t.Fatalf("s-b can't see message %s from s-a", id)
}
