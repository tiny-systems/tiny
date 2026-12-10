package v1alpha1

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

// TestChannelValidation runs the real CRD: the caps on a channel's name,
// title and topic are enforced by the API server, for every client.
func TestChannelValidation(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS not set; run via make test")
	}
	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "config", "crd", "bases")},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Stop() })
	scheme := runtime.NewScheme()
	if err := AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	create := func(name string, spec ChannelSpec) error {
		return c.Create(context.Background(), &Channel{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"}, Spec: spec})
	}
	if err := create("website", ChannelSpec{Title: "Website", Topic: "tinysystems.io"}); err != nil {
		t.Fatalf("valid channel rejected: %v", err)
	}
	bad := map[string]struct {
		name string
		spec ChannelSpec
	}{
		"long topic": {"a", ChannelSpec{Topic: strings.Repeat("x", 4001)}},
		"long title": {"b", ChannelSpec{Title: strings.Repeat("x", 81)}},
		"long name":  {strings.Repeat("c", 41), ChannelSpec{}},
		"bad name":   {"Web Site", ChannelSpec{}},
	}
	for what, b := range bad {
		if err := create(b.name, b.spec); err == nil {
			t.Errorf("%s accepted", what)
		}
	}
}
