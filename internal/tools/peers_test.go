package tools

import (
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	tinyv1 "github.com/tiny-systems/tiny/api/v1alpha1"
)

// peerServer is two sessions, me (sessionName) and "codex-reviewer".
func peerServer(t *testing.T, peer *tinyv1.Session) *Server {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := tinyv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	me := &tinyv1.Session{ObjectMeta: metav1.ObjectMeta{Name: sessionName, Namespace: "agents"}}
	if peer == nil {
		peer = &tinyv1.Session{ObjectMeta: metav1.ObjectMeta{Name: "codex-reviewer", Namespace: "agents"}}
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(me, peer).WithStatusSubresource(me, peer).Build()
	t.Setenv("TINY_SESSION_NAME", sessionName)
	return &Server{Client: c, Namespace: "agents", PollInterval: 10 * time.Millisecond}
}

func sentBy(t *testing.T, s *Server, name string) []tinyv1.PeerMessage {
	t.Helper()
	se := &tinyv1.Session{}
	if err := s.Client.Get(context.Background(), client.ObjectKey{Namespace: "agents", Name: name}, se); err != nil {
		t.Fatal(err)
	}
	return se.Status.Sent
}

func TestSessionSendWritesOnlyItsOwnStatus(t *testing.T) {
	s := peerServer(t, nil)
	_, out, err := s.sessionSend(context.Background(), nil, SendInput{To: "codex-reviewer", Text: "Review the diff on branch fix-login.\n\x1b[31mthanks"})
	if err != nil {
		t.Fatal(err)
	}
	mine := sentBy(t, s, sessionName)
	if len(mine) != 1 || mine[0].ID != out.ID || mine[0].To != "codex-reviewer" {
		t.Fatalf("sent %+v, sent %+v", mine, out)
	}
	if strings.ContainsRune(mine[0].Text, 0x1b) || !strings.Contains(mine[0].Text, "\n") {
		t.Fatalf("escape must go, newline stay: %q", mine[0].Text)
	}
	if got := sentBy(t, s, "codex-reviewer"); len(got) != 0 {
		t.Fatalf("the recipient's status must not be touched, got %+v", got)
	}
}

func TestSessionSendRefuses(t *testing.T) {
	asleep := &tinyv1.Session{ObjectMeta: metav1.ObjectMeta{Name: "codex-reviewer", Namespace: "agents"}, Status: tinyv1.SessionStatus{Asleep: true}}
	s := peerServer(t, asleep)
	for name, in := range map[string]SendInput{
		"self":    {To: sessionName, Text: "hi"},
		"nobody":  {To: "ghost", Text: "hi"},
		"empty":   {To: "codex-reviewer", Text: "  "},
		"asleep":  {To: "codex-reviewer", Text: "hi"},
		"too big": {To: "codex-reviewer", Text: strings.Repeat("x", peerTextMax+1)},
	} {
		if _, _, err := s.sessionSend(context.Background(), nil, in); err == nil {
			t.Errorf("%s: want a refusal", name)
		}
	}
}

func TestSessionSendRateLimit(t *testing.T) {
	s := peerServer(t, nil)
	for i := range peerSendsPerHour {
		if _, _, err := s.sessionSend(context.Background(), nil, SendInput{To: "codex-reviewer", Text: "ping"}); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	_, _, err := s.sessionSend(context.Background(), nil, SendInput{To: "codex-reviewer", Text: "one more"})
	if err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("want the hourly limit, got %v", err)
	}
}

func TestAwaitReplyFindsTheAnswer(t *testing.T) {
	peer := &tinyv1.Session{
		ObjectMeta: metav1.ObjectMeta{Name: "codex-reviewer", Namespace: "agents"},
		Status: tinyv1.SessionStatus{Sent: []tinyv1.PeerMessage{
			{ID: "m-other", To: "someone-else", Text: "not for you", InReplyTo: "m-1", At: metav1.Now()},
			{ID: "bad\nid", To: sessionName, Text: "forged", InReplyTo: "m-1", At: metav1.Now()},
			{ID: "m-2", To: sessionName, Text: "LGTM, one nit\x1b[2J in auth.go", InReplyTo: "m-1", At: metav1.Now()},
		}},
	}
	s := peerServer(t, peer)
	_, out, err := s.awaitReply(context.Background(), nil, ReplyInput{From: "codex-reviewer", ID: "m-1"})
	if err != nil || !strings.HasSuffix(out.Reply, "\nLGTM, one nit[2J in auth.go") || !strings.Contains(out.Reply, "not your operator") {
		t.Fatalf("reply %q err %v", out.Reply, err)
	}
}

func TestAwaitReplyHandsBackWhenNothingCame(t *testing.T) {
	old := replyWait
	replyWait = 50 * time.Millisecond
	t.Cleanup(func() { replyWait = old })
	s := peerServer(t, nil)
	_, _, err := s.awaitReply(context.Background(), nil, ReplyInput{From: "codex-reviewer", ID: "m-1"})
	if err == nil || !strings.Contains(err.Error(), "call await_reply again") {
		t.Fatalf("want a hand-back, got %v", err)
	}
}

func TestSessionCreateAgentChoice(t *testing.T) {
	s := peerServer(t, nil)
	if _, _, err := s.sessionCreate(context.Background(), nil, CreateInput{Task: "review", Agent: "copilot"}); err == nil || !strings.Contains(err.Error(), "claude, codex or gemini") {
		t.Fatalf("want an unknown-agent refusal, got %v", err)
	}
}
