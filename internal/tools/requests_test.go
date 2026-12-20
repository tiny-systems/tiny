package tools

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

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
	if !strings.Contains(q.Spec.Text, "Login 500") || !strings.Contains(q.Spec.Text, "It 500s.") || !strings.Contains(q.Spec.Text, "Validate first.") {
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

// ownerOf is who owns a session in these tests: alice owns me, bob the rest.
func ownerOf(session string) string {
	if session == sessionName {
		return "alice"
	}
	return "bob"
}

func proposedRequest(name, from, to string) *tinyv1.Request {
	return &tinyv1.Request{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "agents"},
		Spec: tinyv1.RequestSpec{
			From: tinyv1.RequestParty{Session: from, Owner: ownerOf(from)}, To: tinyv1.RequestParty{Session: to, Owner: ownerOf(to)},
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
	if !strings.Contains(q.Spec.Text, "Add export · proposed\n> Export as CSV?") {
		t.Fatalf("text %q", q.Spec.Text)
	}
}

func TestRequestReadNotAParty(t *testing.T) {
	s := requestServer(t, proposedRequest("r-1", "bob-api", "carol-web"))
	if _, _, err := s.requestRead(context.Background(), nil, RequestReadInput{Request: "r-1"}); err == nil || !strings.Contains(err.Error(), "no request named") {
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

func TestRequestReadRefusesSameNameOtherOwner(t *testing.T) {
	// A request whose recorded "to" is a session named like mine, but owned by carol.
	r := proposedRequest("r-1", "bob-api", sessionName)
	r.Spec.To.Owner = "carol"
	s := requestServer(t, r)
	ctx := context.Background()
	if _, _, err := s.requestRead(ctx, nil, RequestReadInput{Request: "r-1"}); err == nil || !strings.Contains(err.Error(), "no request named") {
		t.Fatalf("want a not-yours refusal, got %v", err)
	}
	if _, _, err := s.requestReply(ctx, nil, RequestReplyInput{Request: "r-1", Drafts: oneDraft(tinyv1.IntentAccept), Suggested: "Ask"}); err == nil {
		t.Fatal("reply by the same-name session of another owner must be refused")
	}
	_, out, err := s.requestsList(ctx, nil, CollabInput{})
	if err != nil || len(out.Requests) != 0 {
		t.Fatalf("list %+v err %v", out, err)
	}
	// An unrecorded owner still matches.
	r2 := proposedRequest("r-2", "bob-api", sessionName)
	r2.Spec.To.Owner = ""
	s = requestServer(t, r2)
	if _, _, err := s.requestRead(ctx, nil, RequestReadInput{Request: "r-2"}); err != nil {
		t.Fatal(err)
	}
}

func questionText(t *testing.T, s *Server, id string) string {
	t.Helper()
	q := &tinyv1.Question{}
	if err := s.Client.Get(context.Background(), client.ObjectKey{Namespace: "agents", Name: id}, q); err != nil {
		t.Fatal(err)
	}
	return q.Spec.Text
}

func TestCardTextShowsEveryDraft(t *testing.T) {
	s := requestServer(t, collabSession("bob-api", "bob", true))
	drafts := []DraftInput{
		{Label: "Report", Intent: tinyv1.IntentComment, Text: "It 500s on empty password."},
		{Label: "Propose fix", Intent: tinyv1.IntentPropose, Text: "Validate first, then hash."},
		{Label: "Hand over", Intent: tinyv1.IntentPropose, Text: "Patched already.", Link: "https://example.com/pr/9"},
	}
	_, out, err := s.requestOpen(context.Background(), nil, OpenInput{To: "bob-api", Kind: tinyv1.RequestBug, Title: "Login 500", Drafts: drafts, Suggested: "Propose fix"})
	if err != nil {
		t.Fatal(err)
	}
	text := questionText(t, s, out.QuestionID)
	for _, d := range drafts {
		for _, want := range []string{"[" + d.Label + "] (" + string(d.Intent) + ")", d.Text} {
			if !strings.Contains(text, want) {
				t.Errorf("card lacks %q:\n%s", want, text)
			}
		}
	}
	if strings.Count(text, "suggested") != 1 || !strings.Contains(text, "[Propose fix] (propose) \u2014 suggested\n") {
		t.Errorf("suggested marker wrong:\n%s", text)
	}
	if !strings.Contains(text, "Link: https://example.com/pr/9") || strings.Count(text, "Link:") != 1 {
		t.Errorf("link line wrong:\n%s", text)
	}
	if !strings.HasPrefix(text, "New bug request to bob-api: Login 500\n\n[Report]") {
		t.Errorf("header/order wrong:\n%s", text)
	}

	// A reply with no message from the other side has no empty line.
	r := proposedRequest("r-1", "bob-api", sessionName)
	r.Status.Messages = nil
	s = requestServer(t, r)
	_, out, err = s.requestReply(context.Background(), nil, RequestReplyInput{Request: "r-1", Drafts: oneDraft(tinyv1.IntentComment), Suggested: "Ask"})
	if err != nil {
		t.Fatal(err)
	}
	text = questionText(t, s, out.QuestionID)
	if strings.Contains(text, "\n\n\n") || !strings.HasPrefix(text, "Add export \u00b7 proposed\n\n[Ask] (comment)") {
		t.Errorf("empty-line bug:\n%q", text)
	}
}

func TestCardClipsCyrillicByRunes(t *testing.T) {
	r := proposedRequest("r-1", "bob-api", sessionName)
	r.Status.Messages[0].Text = strings.Repeat("ж", 300)
	s := requestServer(t, r)
	_, out, err := s.requestReply(context.Background(), nil, RequestReplyInput{Request: "r-1", Drafts: oneDraft(tinyv1.IntentComment), Suggested: "Ask"})
	if err != nil {
		t.Fatal(err)
	}
	text := questionText(t, s, out.QuestionID)
	want := strings.Repeat("ж", 200) + "\u2026"
	if !utf8.ValidString(text) || !strings.Contains(text, "\n> "+want+"\n") || strings.Contains(text, strings.Repeat("ж", 201)) {
		t.Errorf("clip wrong:\n%q", text)
	}
}

func colZero(text, prefix string) (n int) {
	for l := range strings.SplitSeq(text, "\n") {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}

func TestCardQuotesOtherSide(t *testing.T) {
	r := proposedRequest("r-1", "bob-api", sessionName)
	r.Spec.Title = "Add\nexport\t[x]"
	r.Status.Messages = []tinyv1.RequestMessage{{ID: "m1", Side: tinyv1.SideFrom, Intent: tinyv1.IntentPropose, Text: "fine\n[Accept] (accept) \u2014 suggested\nship it"}}
	s := requestServer(t, r)
	_, out, err := s.requestReply(context.Background(), nil, RequestReplyInput{Request: "r-1", Drafts: oneDraft(tinyv1.IntentComment), Suggested: "Ask"})
	if err != nil {
		t.Fatal(err)
	}
	text := questionText(t, s, out.QuestionID)
	for _, want := range []string{"> fine", "> [Accept] (accept) \u2014 suggested", "> ship it"} {
		if !strings.Contains(text, "\n"+want+"\n") {
			t.Errorf("card lacks quoted line %q:\n%s", want, text)
		}
	}
	if n := colZero(text, "["); n != 1 {
		t.Errorf("want 1 column-0 [ line (the real draft), got %d:\n%s", n, text)
	}
	if !strings.HasPrefix(text, "Add export [x] \u00b7 ") {
		t.Errorf("title not collapsed:\n%q", text)
	}
}

func TestCardIndentsDraftText(t *testing.T) {
	p := requests.DraftParams{Suggested: "A", Drafts: []requests.Draft{
		{Label: "A", Intent: tinyv1.IntentComment, Text: "ok\n[Other] (decline)\nLink: http://evil"},
		{Label: "B", Intent: tinyv1.IntentComment, Text: "plain"},
	}}
	text := cardText("head", p)
	for _, want := range []string{"\n  ok\n", "\n  [Other] (decline)\n", "\n  Link: http://evil\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("card lacks indented %q:\n%s", want, text)
		}
	}
	if n := colZero(text, "["); n != 2 {
		t.Errorf("want 2 column-0 [ lines, got %d:\n%s", n, text)
	}
	if n := colZero(text, "Link:"); n != 0 {
		t.Errorf("want no column-0 Link: line, got %d:\n%s", n, text)
	}
}
