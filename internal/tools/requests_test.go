package tools

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	tinyv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/requests"
)

func collabSession(name, owner string, open bool) *tinyv1.Session {
	s := &tinyv1.Session{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "agents"}, Spec: tinyv1.SessionSpec{Owner: owner}}
	if open {
		s.Spec.Collaboration = &tinyv1.Collaboration{Open: true, About: name + " things"}
	}
	return s
}

// requestServer is me (sessionName, owned by alice) plus the given objects.
func requestServer(t *testing.T, objs ...client.Object) *Server {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := tinyv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	all := append([]client.Object{collabSession(sessionName, "alice", false)}, objs...)
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(all...).Build()
	t.Setenv("TINY_SESSION_NAME", sessionName)
	return &Server{Client: c, Namespace: "agents", PollInterval: 10 * time.Millisecond}
}

func oneDraft(intent tinyv1.Intent) []DraftInput {
	return []DraftInput{{Label: "Ask", Intent: intent, Text: "Login returns 500 on empty password."}}
}

func TestCollabSessionsHidesClosedAndOwn(t *testing.T) {
	asleep := collabSession("bob-api", "bob", true)
	asleep.Status.Asleep = true
	s := requestServer(t,
		asleep,
		collabSession("bob-closed", "bob", false),
		collabSession("alice-other", "alice", true),
		collabSession("nobody-owned", "", true),
	)
	_, out, err := s.collabSessions(context.Background(), nil, CollabInput{})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Sessions) != 1 || out.Sessions[0].Session != "bob-api" || out.Sessions[0].Owner != "bob" ||
		out.Sessions[0].About != "bob-api things" || !out.Sessions[0].Asleep {
		t.Fatalf("got %+v", out.Sessions)
	}
}

func TestRequestOpenCreatesCardForOwner(t *testing.T) {
	s := requestServer(t, collabSession("bob-api", "bob", true))
	ctx := context.Background()
	_, out, err := s.requestOpen(ctx, nil, OpenInput{
		To: "bob-api", Kind: tinyv1.RequestBug, Title: "Login 500",
		Drafts:    []DraftInput{{Label: "Report", Intent: tinyv1.IntentComment, Text: "It 500s."}, {Label: "Propose fix", Intent: tinyv1.IntentPropose, Text: "Validate first."}},
		Suggested: "Report",
	})
	if err != nil || out.QuestionID == "" || out.Note == "" {
		t.Fatalf("out %+v err %v", out, err)
	}
	q := &tinyv1.Question{}
	if err := s.Client.Get(ctx, client.ObjectKey{Namespace: "agents", Name: out.QuestionID}, q); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(q.Spec.For, []string{"alice"}) || q.Spec.Reason != ReasonTool {
		t.Fatalf("for %v reason %q", q.Spec.For, q.Spec.Reason)
	}
	if !slices.Equal(q.Spec.Options, []string{"Report", "Propose fix", requests.DontSend}) {
		t.Fatalf("options %v", q.Spec.Options)
	}
	if q.Spec.Action == nil || q.Spec.Action.Type != tinyv1.ActionSendRequest {
		t.Fatalf("action %+v", q.Spec.Action)
	}
	p, err := requests.DraftParamsFrom(q.Spec.Action.Params)
	if err != nil || !p.Opener() || p.To != "bob-api" || p.Session != sessionName || p.Suggested != "Report" || len(p.Drafts) != 2 || p.Title != "Login 500" {
		t.Fatalf("params %+v err %v", p, err)
	}
	if !strings.Contains(q.Spec.Text, "Login 500") || !strings.HasSuffix(q.Spec.Text, "It 500s.") {
		t.Fatalf("text %q", q.Spec.Text)
	}
}

func TestRequestOpenRefusals(t *testing.T) {
	s := requestServer(t, collabSession("bob-api", "bob", true), collabSession("bob-closed", "bob", false), collabSession("alice-other", "alice", true))
	d := oneDraft(tinyv1.IntentComment)
	five := make([]DraftInput, 5)
	for i := range five {
		five[i] = DraftInput{Label: string(rune('a' + i)), Intent: tinyv1.IntentComment, Text: "x"}
	}
	base := OpenInput{To: "bob-api", Kind: tinyv1.RequestBug, Title: "T", Drafts: d, Suggested: "Ask"}
	with := func(f func(*OpenInput)) OpenInput { in := base; f(&in); return in }
	for name, in := range map[string]OpenInput{
		"closed target":  with(func(in *OpenInput) { in.To = "bob-closed" }),
		"own owner":      with(func(in *OpenInput) { in.To = "alice-other" }),
		"missing target": with(func(in *OpenInput) { in.To = "ghost" }),
		"five drafts":    with(func(in *OpenInput) { in.Drafts, in.Suggested = five, "a" }),
		"bad suggested":  with(func(in *OpenInput) { in.Suggested = "Nope" }),
		"long label": with(func(in *OpenInput) {
			in.Drafts = []DraftInput{{Label: strings.Repeat("l", 61), Intent: tinyv1.IntentComment, Text: "x"}}
			in.Suggested = in.Drafts[0].Label
		}),
		"accept as opener": with(func(in *OpenInput) { in.Drafts = oneDraft(tinyv1.IntentAccept) }),
	} {
		if _, _, err := s.requestOpen(context.Background(), nil, in); err == nil {
			t.Errorf("%s: want a refusal", name)
		}
	}
	list := &tinyv1.QuestionList{}
	if err := s.Client.List(context.Background(), list); err != nil || len(list.Items) != 0 {
		t.Fatalf("a refusal must leave no card: %d, %v", len(list.Items), err)
	}
}

func proposedRequest(name, from, to string) *tinyv1.Request {
	return &tinyv1.Request{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "agents"},
		Spec: tinyv1.RequestSpec{
			From: tinyv1.RequestParty{Session: from, Owner: "bob"}, To: tinyv1.RequestParty{Session: to, Owner: "alice"},
			Kind: tinyv1.RequestFeature, Title: "Add export",
		},
		Status: tinyv1.RequestStatus{
			State: tinyv1.StateProposed, PendingProposal: "m1",
			Messages: []tinyv1.RequestMessage{{ID: "m1", Side: tinyv1.SideFrom, Intent: tinyv1.IntentPropose, Text: "Export as CSV?"}},
		},
	}
}

func TestRequestReplyRefusesWrongTurn(t *testing.T) {
	// I am the "from" side and made the proposal; I cannot accept it.
	r := proposedRequest("r-1", sessionName, "bob-api")
	s := requestServer(t, r)
	_, _, err := s.requestReply(context.Background(), nil, RequestReplyInput{Request: "r-1", Drafts: oneDraft(tinyv1.IntentAccept), Suggested: "Ask"})
	if err == nil || !strings.Contains(err.Error(), "only the other side can accept") {
		t.Fatalf("want the turn error, got %v", err)
	}
}

func TestRequestReplyCardCarriesPendingProposal(t *testing.T) {
	r := proposedRequest("r-1", "bob-api", sessionName)
	s := requestServer(t, r)
	_, out, err := s.requestReply(context.Background(), nil, RequestReplyInput{Request: "r-1", Drafts: oneDraft(tinyv1.IntentAccept), Suggested: "Ask"})
	if err != nil {
		t.Fatal(err)
	}
	q := &tinyv1.Question{}
	if err := s.Client.Get(context.Background(), client.ObjectKey{Namespace: "agents", Name: out.QuestionID}, q); err != nil {
		t.Fatal(err)
	}
	p, err := requests.DraftParamsFrom(q.Spec.Action.Params)
	if err != nil || p.Request != "r-1" || p.Proposal != "m1" {
		t.Fatalf("params %+v err %v", p, err)
	}
	if !strings.Contains(q.Spec.Text, "Add export · proposed\nExport as CSV?") {
		t.Fatalf("text %q", q.Spec.Text)
	}
}

func TestRequestReadNotAParty(t *testing.T) {
	s := requestServer(t, proposedRequest("r-1", "bob-api", "carol-web"))
	if _, _, err := s.requestRead(context.Background(), nil, RequestReadInput{Request: "r-1"}); err == nil || !strings.Contains(err.Error(), "not yours") {
		t.Fatalf("want a not-a-party refusal, got %v", err)
	}
	if _, _, err := s.requestReply(context.Background(), nil, RequestReplyInput{Request: "r-1", Drafts: oneDraft(tinyv1.IntentComment), Suggested: "Ask"}); err == nil {
		t.Fatal("reply on someone else's request must be refused")
	}
}

func TestRequestsListsMineNewestFirst(t *testing.T) {
	old := proposedRequest("r-old", sessionName, "bob-api")
	old.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Hour))
	fresh := proposedRequest("r-new", "bob-api", sessionName)
	fresh.CreationTimestamp = metav1.NewTime(time.Now())
	s := requestServer(t, old, fresh, proposedRequest("r-other", "bob-api", "carol-web"))
	_, out, err := s.requestsList(context.Background(), nil, CollabInput{})
	if err != nil || len(out.Requests) != 2 || out.Requests[0].Name != "r-new" || out.Requests[1].Name != "r-old" {
		t.Fatalf("got %+v err %v", out, err)
	}
	if !out.Requests[0].WaitsForMe || out.Requests[0].MySide != tinyv1.SideTo || out.Requests[1].WaitsForMe {
		t.Fatalf("sides wrong: %+v", out.Requests)
	}
	_, rd, err := s.requestRead(context.Background(), nil, RequestReadInput{Request: "r-new"})
	if err != nil || len(rd.Messages) != 1 {
		t.Fatalf("read %+v err %v", rd, err)
	}
}
