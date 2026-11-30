package sessions

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/tiny-systems/tiny/internal/addons"
	"github.com/tiny-systems/tiny/internal/workload"
)

func TestCallbackPort(t *testing.T) {
	for raw, want := range map[string]int{
		"https://accounts.google.com/o/oauth2/v2/auth?redirect_uri=http%3A%2F%2F127.0.0.1%3A56007%2Foauth2callback": 56007,
		"https://auth.openai.com/oauth/authorize?redirect_uri=http%3A%2F%2Flocalhost%3A1455%2Fauth%2Fcallback":      1455,
		"https://claude.com/cai/oauth/authorize?code=true&redirect_uri=http%3A%2F%2Flocalhost%3A45497%2Fcallback":   45497,
	} {
		if got, err := callbackPort(raw); err != nil || got != want {
			t.Errorf("%s: got %d, %v; want %d", raw, got, err, want)
		}
	}
	for _, raw := range []string{
		"https://accounts.google.com/o/oauth2/v2/auth?redirect_uri=https%3A%2F%2Fcodeassist.google.com%2Fauthcode",
		"https://evil.example/?redirect_uri=http%3A%2F%2Fevil.example%3A80%2F",
		"https://accounts.google.com/",
	} {
		if _, err := callbackPort(raw); err == nil {
			t.Errorf("%s: want an error", raw)
		}
	}
}

func TestFollowSignInReturnsTheCredential(t *testing.T) {
	cred := `{"tokens":{"refresh_token":"r"}}`
	in := "noise from the cli\nTINY_SIGNIN_CREDENTIAL " + base64.StdEncoding.EncodeToString([]byte(cred)) + "\n"
	got, err := (&Store{}).followSignIn(context.Background(), "p", "codex", strings.NewReader(in),
		func(string) error { t.Fatal("no URL was sent"); return nil }, func() {})
	if err != nil || got != cred {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestFollowSignInReportsWhyItFailed(t *testing.T) {
	in := "TINY_SIGNIN_FAILED Sign-in failed: access_denied\n"
	_, err := (&Store{}).followSignIn(context.Background(), "p", "codex", strings.NewReader(in), nil, func() {})
	if !errors.Is(err, errSignInEnded) || !strings.Contains(err.Error(), "access_denied") {
		t.Fatalf("err = %v", err)
	}
	if _, err := (&Store{}).followSignIn(context.Background(), "p", "codex", strings.NewReader("TINY_SIGNIN_CREDENTIAL\n"), nil, func() {}); err == nil {
		t.Fatal("an empty credential must not pass")
	}
	if _, err := (&Store{}).followSignIn(context.Background(), "p", "codex", strings.NewReader(""), nil, func() {}); !errors.Is(err, errSignInEnded) {
		t.Fatalf("a stream that just ends: %v", err)
	}
}

// The allow-list is checked before any pod starts, and the refusal names
// the hosts so the caller can offer to allow them.
func TestSignInRefusesHostsTheAllowListBlocks(t *testing.T) {
	allow := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: addons.ProxyAllowConfigMap},
		Data:       map[string]string{"hosts": ".anthropic.com\n.openai.com\n"},
	}
	s, c := modelAuthStore(t, switchboard(map[string]string{"egress": trueWord, "egressProxy": trueWord}), allow)
	_, _, err := s.SignIn(context.Background(), workload.AgentGemini, SignInOpts{Open: func(string) error { return nil }})
	var missing *MissingHostsError
	if !errors.As(err, &missing) || strings.Join(missing.Hosts, ",") != "oauth2.googleapis.com,cloudcode-pa.googleapis.com" {
		t.Fatalf("err = %v", err)
	}
	pods := &corev1.PodList{}
	if err := c.List(context.Background(), pods); err != nil || len(pods.Items) != 0 {
		t.Fatalf("no pod should start: %d, %v", len(pods.Items), err)
	}
	// .openai.com covers Codex's login host.
	if err := s.signInHostsAllowed(context.Background(), workload.AgentCodex); err != nil {
		t.Fatalf("codex: %v", err)
	}
	if _, _, err := s.SignIn(context.Background(), "aider", SignInOpts{}); err == nil {
		t.Fatal("an unknown agent must be refused")
	}
}

// The URL comes from the pod, so only the agent's own sign-in page opens.
func TestSignInPageOnlyTheAgentsOwn(t *testing.T) {
	for _, c := range []struct {
		agent, url string
		ok         bool
	}{
		{workload.AgentGemini, "https://accounts.google.com/o/oauth2/v2/auth?x=1", true},
		{workload.AgentCodex, "https://auth.openai.com/oauth/authorize?x=1", true},
		{workload.AgentClaude, "https://claude.com/cai/oauth/authorize?code=true", true},
		{workload.AgentGemini, "http://accounts.google.com/o/oauth2/v2/auth", false},
		{workload.AgentGemini, "https://accounts.google.com.evil.example/", false},
		{workload.AgentGemini, "https://auth.openai.com/oauth/authorize", false},
		{workload.AgentCodex, "https://user@auth.openai.com/", false},
		{workload.AgentCodex, "file:///etc/passwd", false},
	} {
		if err := signInPage(c.agent, c.url); (err == nil) != c.ok {
			t.Errorf("%s %s: err = %v", c.agent, c.url, err)
		}
	}
	// A refused page never reaches Open.
	in := "TINY_SIGNIN_URL https://evil.example/?redirect_uri=http%3A%2F%2Flocalhost%3A1455%2F\n"
	_, err := (&Store{}).followSignIn(context.Background(), "p", workload.AgentCodex, strings.NewReader(in),
		func(string) error { t.Fatal("opened a foreign page"); return nil }, func() {})
	if err == nil {
		t.Fatal("want a refusal")
	}
}
