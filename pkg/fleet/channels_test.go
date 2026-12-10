package fleet

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/kube"
	"github.com/tiny-systems/tiny/internal/sessions"
	"github.com/tiny-systems/tiny/internal/workload"
)

func TestChannelViewsCountsHelpers(t *testing.T) {
	in := func(name, ch string) *agentsv1.Session {
		s := &agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: name}}
		if ch != "" {
			s.Labels = map[string]string{workload.ChannelLabel: ch}
		}
		return s
	}
	ch := &agentsv1.Channel{ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: "website"},
		Spec: agentsv1.ChannelSpec{Title: "Website", Topic: "t"}}
	views, reason, err := runClient(t, ch, in("a", "website"), in("b", "website"), in("c", "")).ChannelViews(t.Context())
	if err != nil || reason != "" {
		t.Fatalf("err = %v, reason = %q", err, reason)
	}
	if len(views) != 1 || views[0].Name != "website" || views[0].Helpers != 2 || views[0].Title != "Website" {
		t.Fatalf("views = %+v", views)
	}
}

func TestChannelViewsExplainsAnOldRuntime(t *testing.T) {
	s := runtime.NewScheme()
	_ = corev1.AddToScheme(s)
	kc := clientfake.NewClientBuilder().WithScheme(s).Build()
	c := &Client{Store: &sessions.Store{Kube: &kube.Client{Client: kc, Namespace: "agents"}}}
	views, reason, err := c.ChannelViews(t.Context())
	if err != nil || views != nil || reason != "update the runtime to use channels" {
		t.Fatalf("views %v, reason %q, err %v", views, reason, err)
	}
}
