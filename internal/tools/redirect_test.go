package tools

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
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	tinyv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/kube"
	"github.com/tiny-systems/tiny/internal/sessions"
)

// openRequestTo is a request bob's session sent me, open with one message.
func openRequestTo(name string) *tinyv1.Request {
	r := proposedRequest(name, "bob-api", sessionName)
	r.Status = tinyv1.RequestStatus{State: tinyv1.StateOpen, Messages: []tinyv1.RequestMessage{
		{ID: "m1", Side: tinyv1.SideFrom, Intent: tinyv1.IntentComment, Text: "export is broken", At: metav1.Now()},
	}}
	return r
}

func redirectDraft(link string) []DraftInput {
	return []DraftInput{{Label: "Moved", Intent: tinyv1.IntentRedirect, Text: "This is handled in r-2.", Link: link}}
}

// A redirect names another request that exists; a missing one or this
// one is refused when the helper drafts.
func TestRequestReplyRedirectNeedsAnotherExistingRequest(t *testing.T) {
	s := requestServer(t, openRequestTo("r-1"), openRequestTo("r-2"))
	ctx := context.Background()
	for link, want := range map[string]string{"r-ghost": "no request", "r-1": "itself", "https://example.com/x": "name of the request"} {
		if _, _, err := s.requestReply(ctx, nil, RequestReplyInput{Request: "r-1", Drafts: redirectDraft(link), Suggested: "Moved"}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("redirect to %q: err = %v, want one containing %q", link, err, want)
		}
	}
	if _, out, err := s.requestReply(ctx, nil, RequestReplyInput{Request: "r-1", Drafts: redirectDraft("r-2"), Suggested: "Moved"}); err != nil || out.QuestionID == "" {
		t.Fatalf("redirect to r-2: out %+v err %v", out, err)
	}
}

// End to end: the helper drafts a redirect with request_reply, its person
// approves the card with Store.Answer, and the request closes handled in
// the other one.
func TestRedirectDraftApprovedClosesRequest(t *testing.T) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{tinyv1.AddToScheme, appsv1.AddToScheme, corev1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	c := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&tinyv1.Session{}, &tinyv1.Question{}, &tinyv1.Request{}).
		WithObjects(collabSession(sessionName, "alice", true), collabSession("bob-api", "bob", true), openRequestTo("r-1"), openRequestTo("r-2")).
		Build()
	t.Setenv("TINY_SESSION_NAME", sessionName)
	srv := &Server{Client: c, Namespace: "agents", PollInterval: 10 * time.Millisecond}
	ctx := context.Background()
	_, out, err := srv.requestReply(ctx, nil, RequestReplyInput{Request: "r-1", Drafts: redirectDraft("r-2"), Suggested: "Moved"})
	if err != nil {
		t.Fatal(err)
	}
	alice := &sessions.Store{Kube: &kube.Client{Client: c, Namespace: "agents"}}
	alice.SetIdentity(sessions.Identity{Username: "alice"})
	if err := alice.Answer(ctx, out.QuestionID, "Moved"); err != nil {
		t.Fatal(err)
	}
	q := &tinyv1.Question{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: "agents", Name: out.QuestionID}, q); err != nil {
		t.Fatal(err)
	}
	r := &tinyv1.Request{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: "agents", Name: "r-1"}, r); err != nil {
		t.Fatal(err)
	}
	if r.Status.State != tinyv1.StateClosed || r.Status.HandledIn != "r-2" || len(r.Status.Messages) != 2 {
		t.Fatalf("after approving the redirect (result %q): %+v", q.Status.Result, r.Status)
	}
	if m := r.Status.Messages[1]; m.Intent != tinyv1.IntentRedirect || m.Link != "r-2" || m.ApprovedBy != "alice" {
		t.Fatalf("message = %+v", m)
	}
}
