package sessions

import (
	"context"
	"errors"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/kube"
	"github.com/tiny-systems/tiny/internal/workload"
)

func channelStore(t *testing.T, funcs *interceptor.Funcs, objs ...client.Object) (*Store, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, agentsv1.AddToScheme, appsv1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	var c client.WithWatch
	c = clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	if funcs != nil {
		c = interceptor.NewClient(c, *funcs)
	}
	return &Store{Kube: &kube.Client{Client: c, Namespace: "agents"}}, c
}

func channel(name, title, topic string, archived bool) *agentsv1.Channel {
	return &agentsv1.Channel{ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: name},
		Spec: agentsv1.ChannelSpec{Title: title, Topic: topic, Archived: archived}}
}

func TestCreateInChannelLabelsAndBriefs(t *testing.T) {
	ch := channel("website", "Website", "Go generator; never commit .hugo_build.lock", false)
	s, _ := channelStore(t, nil, ch)
	se, err := s.Create(t.Context(), CreateOpts{Name: "fixer", Task: "fix CLS", Channel: "website"})
	if err != nil {
		t.Fatal(err)
	}
	if se.Labels[workload.ChannelLabel] != "website" {
		t.Fatalf("labels = %v", se.Labels)
	}
	brief := ChannelBrief(*ch)
	for _, want := range []string{"#website", "Website", "never commit .hugo_build.lock"} {
		if !strings.Contains(brief, want) {
			t.Fatalf("brief %q lacks %q", brief, want)
		}
	}
	if !strings.HasPrefix(se.Spec.Task, brief) || !strings.HasSuffix(se.Spec.Task, "fix CLS") {
		t.Fatalf("task = %q", se.Spec.Task)
	}
}

func TestCreateInMissingOrArchivedChannelRefuses(t *testing.T) {
	s, c := channelStore(t, nil, channel("old", "", "", true))
	if _, err := s.Create(t.Context(), CreateOpts{Name: "a", Task: "t", Channel: "nope"}); err == nil || !strings.Contains(err.Error(), "no channel #nope") {
		t.Fatalf("missing channel: err = %v", err)
	}
	if _, err := s.Create(t.Context(), CreateOpts{Name: "b", Task: "t", Channel: "old"}); err == nil || !strings.Contains(err.Error(), "#old is archived") {
		t.Fatalf("archived channel: err = %v", err)
	}
	var list agentsv1.SessionList
	if err := c.List(t.Context(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 0 {
		t.Fatalf("refused creates left %d session(s)", len(list.Items))
	}
}

func TestMoveToChannelPatchesOnlyTheLabel(t *testing.T) {
	se := &agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: "fixer"}}
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: "fixer-agent"}}
	s, c := channelStore(t, nil, se, dep, channel("website", "", "", false))
	before := &appsv1.Deployment{}
	_ = c.Get(t.Context(), client.ObjectKeyFromObject(dep), before)
	if err := s.MoveToChannel(t.Context(), "fixer", "website"); err != nil {
		t.Fatal(err)
	}
	got := &agentsv1.Session{}
	_ = c.Get(t.Context(), client.ObjectKeyFromObject(se), got)
	if got.Labels[workload.ChannelLabel] != "website" {
		t.Fatalf("labels = %v", got.Labels)
	}
	after := &appsv1.Deployment{}
	_ = c.Get(t.Context(), client.ObjectKeyFromObject(dep), after)
	if after.ResourceVersion != before.ResourceVersion {
		t.Fatal("moving a helper touched its workload")
	}
	if err := s.MoveToChannel(t.Context(), "fixer", ""); err != nil {
		t.Fatal(err)
	}
	got = &agentsv1.Session{}
	_ = c.Get(t.Context(), client.ObjectKeyFromObject(se), got)
	if _, ok := got.Labels[workload.ChannelLabel]; ok {
		t.Fatalf("direct helper still labeled: %v", got.Labels)
	}
	if err := s.MoveToChannel(t.Context(), "fixer", "nope"); err == nil || !strings.Contains(err.Error(), "no channel #nope") {
		t.Fatalf("move to missing channel: err = %v", err)
	}
}

func TestChannelsWithoutCRD(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = corev1.AddToScheme(scheme)
	c := clientfake.NewClientBuilder().WithScheme(scheme).Build()
	s := &Store{Kube: &kube.Client{Client: c, Namespace: "agents"}}
	if _, err := s.Channels(t.Context()); !errors.Is(err, ErrNoChannels) {
		t.Fatalf("err = %v, want ErrNoChannels", err)
	}
}

func TestChannelsForbidden(t *testing.T) {
	s, _ := channelStore(t, &interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*agentsv1.ChannelList); ok {
				return apierrors.NewForbidden(schema.GroupResource{Group: "agents.tinysystems.io", Resource: "channels"}, "", errors.New("no"))
			}
			return c.List(ctx, list, opts...)
		},
	})
	if _, err := s.Channels(t.Context()); !errors.Is(err, ErrChannelsForbidden) {
		t.Fatalf("err = %v, want ErrChannelsForbidden", err)
	}
}

func TestChannelsSortedAndEditable(t *testing.T) {
	s, _ := channelStore(t, nil, channel("pictag", "", "", false))
	if err := s.CreateChannel(t.Context(), "docs", "Docs", "the docs site"); err != nil {
		t.Fatal(err)
	}
	topic := "new topic"
	if err := s.UpdateChannel(t.Context(), "docs", nil, &topic); err != nil {
		t.Fatal(err)
	}
	if err := s.ArchiveChannel(t.Context(), "pictag", true); err != nil {
		t.Fatal(err)
	}
	list, err := s.Channels(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Name != "docs" || list[0].Spec.Topic != "new topic" || list[0].Spec.Title != "Docs" || !list[1].Spec.Archived {
		t.Fatalf("channels = %+v", list)
	}
}

func TestSnapshotRowCarriesChannel(t *testing.T) {
	se := &agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: "fixer",
		Labels: map[string]string{workload.ChannelLabel: "website"}}}
	s, _ := channelStore(t, nil, se)
	snap, err := s.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Rows) != 1 || snap.Rows[0].Channel != "website" {
		t.Fatalf("rows = %+v", snap.Rows)
	}
}

// A helper started with no task waits for a person; the channel must not
// hand it an empty "Your task:" to start working on.
func TestCreateInChannelWithoutTaskStaysIdle(t *testing.T) {
	s, _ := channelStore(t, nil, channel("website", "Website", "topic", false))
	se, err := s.Create(t.Context(), CreateOpts{Name: "idle", Channel: "website"})
	if err != nil {
		t.Fatal(err)
	}
	if se.Spec.Task != "" || se.Labels[workload.ChannelLabel] != "website" {
		t.Fatalf("task = %q, labels = %v; want no task and the channel label", se.Spec.Task, se.Labels)
	}
}
