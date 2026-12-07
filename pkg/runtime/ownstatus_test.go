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
