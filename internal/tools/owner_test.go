package tools

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	tinyv1 "github.com/tiny-systems/tiny/api/v1alpha1"
)

// Every card a helper makes goes to its own owner: nobody else can
// answer it.
func TestQuestionsGoToOwner(t *testing.T) {
	s, c := relayServer(t)
	s.PollInterval = 10 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, _, _ = s.ask(ctx, nil, AskInput{Question: "deploy?"})
	var qs tinyv1.QuestionList
	if err := c.List(context.Background(), &qs); err != nil {
		t.Fatal(err)
	}
	if len(qs.Items) != 1 || !slices.Equal(qs.Items[0].Spec.For, []string{"m"}) || qs.Items[0].Spec.Session.Name != "me" {
		t.Fatalf("questions %+v", qs.Items)
	}
	// One already addressed (a draft card) keeps its address.
	q, err := s.createQuestion(context.Background(), tinyv1.QuestionSpec{Text: "x", For: []string{"m"},
		Session: s.sessionFor(context.Background())})
	if err != nil || !slices.Equal(q.Spec.For, []string{"m"}) {
		t.Fatalf("addressed card %+v %v", q, err)
	}
}

// A helper from before owners has none to address its cards to.
func TestQuestionsOfAnUnownedHelper(t *testing.T) {
	s, c := relayServer(t)
	se := &tinyv1.Session{}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: relayNS, Name: "me"}, se); err != nil {
		t.Fatal(err)
	}
	se.Spec.Owner = ""
	if err := c.Update(context.Background(), se); err != nil {
		t.Fatal(err)
	}
	q, err := s.createQuestion(context.Background(), tinyv1.QuestionSpec{Text: "x", Session: s.sessionFor(context.Background())})
	if err != nil || len(q.Spec.For) != 0 {
		t.Fatalf("card %+v %v", q, err)
	}
}

func TestSessionListOnlyMine(t *testing.T) {
	s, _ := relayServer(t)
	_, out, err := s.sessionList(context.Background(), nil, ListInput{})
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(out.Sessions))
	for _, r := range out.Sessions {
		names = append(names, r.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"me", "peer"}) {
		t.Fatalf("session_list = %v, want me and peer", names)
	}
}

func TestSessionSendRefusesOtherOwner(t *testing.T) {
	s, c := relayServer(t)
	_, _, err := s.sessionSend(context.Background(), nil, SendInput{To: "other", Text: "hi"})
	if err == nil || err.Error() != "other belongs to someone else; use request_open to ask it" {
		t.Fatalf("send to another owner's helper: %v", err)
	}
	if _, _, err := s.sessionSend(context.Background(), nil, SendInput{To: "peer", Text: "hi"}); err != nil {
		t.Fatalf("send to a helper of the same owner: %v", err)
	}
	me := &tinyv1.Session{}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: relayNS, Name: "me"}, me); err != nil {
		t.Fatal(err)
	}
	if len(me.Status.Sent) != 1 || me.Status.Sent[0].To != "peer" {
		t.Fatalf("sent %+v", me.Status.Sent)
	}
}

// await_reply reads only a helper of the same owner: another owner's
// helper's sent list is not this one's to read.
func TestAwaitReplyOnlyMine(t *testing.T) {
	s, c := relayServer(t)
	other := &tinyv1.Session{}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: relayNS, Name: "other"}, other); err != nil {
		t.Fatal(err)
	}
	other.Status.Sent = []tinyv1.PeerMessage{{ID: "m-2", To: "me", Text: "secret plans", InReplyTo: "m-1", At: metav1.Now()}}
	if err := c.Status().Update(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	s.PollInterval = 10 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, out, err := s.awaitReply(ctx, nil, ReplyInput{From: "other", ID: "m-1"})
	if err == nil || strings.Contains(out.Reply, "secret") {
		t.Fatalf("read another owner's helper: %q %v", out.Reply, err)
	}
}

func TestAwaitAnswerOnlyOwnQuestions(t *testing.T) {
	s, c := relayServer(t)
	theirs := &tinyv1.Question{ObjectMeta: metav1.ObjectMeta{Name: "q-theirs", Namespace: relayNS},
		Spec: tinyv1.QuestionSpec{Text: "x", Session: tinyv1.SessionRef{Name: "other", Kind: kindSession}}}
	if err := c.Create(context.Background(), theirs); err != nil {
		t.Fatal(err)
	}
	s.PollInterval = 10 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, _, err := s.await(ctx, nil, AwaitInput{QuestionID: "q-theirs"})
	if err == nil || !strings.Contains(err.Error(), "isn't one of this session's") {
		t.Fatalf("await another session's question: %v", err)
	}
}

// A card whose helper can't be read isn't sent unaddressed: the lookup's
// error comes back.
func TestQuestionNeedsItsHelper(t *testing.T) {
	s, _ := relayServer(t)
	t.Setenv("TINY_SESSION_NAME", "gone")
	if _, err := s.createQuestion(context.Background(), tinyv1.QuestionSpec{Text: "x",
		Session: s.sessionFor(context.Background())}); err == nil || !strings.Contains(err.Error(), "helper gone is gone") {
		t.Fatalf("a card from a helper that isn't there: %v", err)
	}
}

// Someone else's request is refused without naming its parties.
func TestRequestReadNamesNoStrangers(t *testing.T) {
	s, c := relayServer(t)
	r := &tinyv1.Request{ObjectMeta: metav1.ObjectMeta{Name: "r-1", Namespace: relayNS},
		Spec: tinyv1.RequestSpec{From: tinyv1.RequestParty{Session: "other", Owner: "y"},
			To: tinyv1.RequestParty{Session: "secret-helper", Owner: "z"}, Kind: tinyv1.RequestQuestion, Title: "t"}}
	if err := c.Create(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	me, err := s.self(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = s.myRequest(context.Background(), me, "r-1")
	if err == nil || strings.Contains(err.Error(), "secret-helper") || strings.Contains(err.Error(), "other") {
		t.Fatalf("refusal: %v", err)
	}
}

// In central mode a caller pod that is no helper's raises no card, and
// says so in plain words.
func TestQuestionFromAPodThatIsNoHelper(t *testing.T) {
	s, c := relayServer(t)
	if err := c.Create(context.Background(), &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web-7c9d8-abcde", Namespace: relayNS},
		Status: corev1.PodStatus{PodIP: "10.42.0.9"}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TINY_SESSION_NAME", "")
	ctx := context.WithValue(context.Background(), callerIPKey, "10.42.0.9")
	_, err := s.createQuestion(ctx, tinyv1.QuestionSpec{Text: "x", Session: s.sessionFor(ctx)})
	if err == nil || err.Error() != "only a helper can raise a card here, and web-7c9d8-abcde isn't one" {
		t.Fatalf("a card from a pod that is no helper's: %v", err)
	}
}
