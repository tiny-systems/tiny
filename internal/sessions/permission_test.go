package sessions

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/workload"
)

// A permission card's answer goes to the agent's prompt (its watcher types
// it), never to the inbox as a message; opening a helper leaves the card,
// attaching to its terminal clears it.
func TestPermissionCards(t *testing.T) {
	s, _ := modelAuthStore(t, switchboard(map[string]string{"egress": trueWord}))
	// Answers are written to status, as on a real cluster.
	s.Kube.Client = clientfake.NewClientBuilder().WithScheme(s.Kube.Client.Scheme()).
		WithObjects(switchboard(map[string]string{"egress": trueWord})).
		WithStatusSubresource(&agentsv1.Question{}, &agentsv1.Session{}).Build()
	s.SetIdentity(Identity{Username: "anna"})
	ctx := t.Context()
	if _, err := s.Create(ctx, CreateOpts{Name: "g", Agent: workload.AgentGemini, Task: "x"}); err != nil {
		t.Fatal(err)
	}
	card := func(name string) {
		q := &agentsv1.Question{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "agents"},
			Spec: agentsv1.QuestionSpec{Text: "Gemini asks", Options: []string{"Allow once", "Decline"}, Reason: reasonPermission,
				Session: agentsv1.SessionRef{Name: "g"}}}
		if err := s.Kube.Client.Create(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	get := func(name string) *agentsv1.Question {
		q := &agentsv1.Question{}
		if err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: "agents", Name: name}, q); err != nil {
			t.Fatal(err)
		}
		return q
	}

	card("q-1")
	if err := s.Answer(ctx, "q-1", "Allow once"); err != nil {
		t.Fatal(err)
	}
	se := &agentsv1.Session{}
	if err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: "agents", Name: "g"}, se); err != nil {
		t.Fatal(err)
	}
	if len(se.Spec.Inbox) != 0 {
		t.Fatalf("a permission answer reached the inbox: %+v", se.Spec.Inbox)
	}

	card("q-2")
	s.ClearAttention(ctx, "g")
	if get("q-2").Answered() {
		t.Fatal("opening the helper answered the agent's prompt")
	}
	s.ClearPermissions(ctx, "g")
	if got := get("q-2").Status.Answer; got != "answered in the terminal" {
		t.Fatalf("attach left %q", got)
	}
}

// With the egress proxy on, a stored Gemini key goes behind the gateway
// and leaves tiny-agent-env; a key stored earlier moves when a Gemini
// session starts. Claude's gateway switching off keeps it there.
func TestGeminiKeyBehindTheGateway(t *testing.T) {
	s, c := modelAuthStore(t, switchboard(map[string]string{"egress": trueWord, "egressProxy": trueWord}),
		allowList("api.anthropic.com\ngenerativelanguage.googleapis.com\ncloudcode-pa.googleapis.com\noauth2.googleapis.com\n"),
		agentEnv(map[string]string{"GEMINI_API_KEY": "old-key", "CLAUDE_CODE_OAUTH_TOKEN": "tok"}))
	ctx := t.Context()
	if _, err := s.Create(ctx, CreateOpts{Name: "g", Agent: workload.AgentGemini, Task: "x"}); err != nil {
		t.Fatal(err)
	}
	if got := secretKeys(t, c, workload.AgentEnvSecret); got["GEMINI_API_KEY"] != "" {
		t.Fatalf("the key is still in tiny-agent-env: %v", got)
	}
	if got := secretKeys(t, c, workload.ModelCredentialSecret); got["GEMINI_API_KEY"] != "old-key" {
		t.Fatalf("gateway secret: %v", got)
	}
	if in, err := s.GeminiKeyInGateway(ctx); err != nil || !in {
		t.Fatalf("in gateway: %v %v", in, err)
	}

	// Claude's gateway on and off around it leaves the Gemini key alone.
	if _, err := s.GatewayOn(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.GatewayOff(ctx); err != nil {
		t.Fatal(err)
	}
	if got := secretKeys(t, c, workload.ModelCredentialSecret); got["GEMINI_API_KEY"] != "old-key" || got["CLAUDE_CODE_OAUTH_TOKEN"] != "" {
		t.Fatalf("after Claude's gateway off: %v", got)
	}

	if err := s.RemoveGeminiKey(ctx); err != nil {
		t.Fatal(err)
	}
	if in, _ := s.GeminiKeyInGateway(ctx); in {
		t.Fatal("removed, still in the gateway")
	}
}
