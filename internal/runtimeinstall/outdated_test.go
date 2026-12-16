package runtimeinstall

import (
	"context"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/tiny-systems/tiny/internal/kube"
)

func crdWith(fields ...string) *unstructured.Unstructured {
	props, status := map[string]any{}, map[string]any{}
	var agents []any
	for _, f := range fields {
		if name, ok := strings.CutPrefix(f, "agent="); ok {
			agents = append(agents, name)
			continue
		}
		if name, ok := strings.CutPrefix(f, "status."); ok {
			status[name] = map[string]any{"type": "string"}
			continue
		}
		props[f] = map[string]any{"type": "string"}
	}
	if agents != nil {
		props["agent"] = map[string]any{"type": "string", "enum": agents}
	}
	u := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{"versions": []any{map[string]any{
			"name": "v1alpha1",
			"schema": map[string]any{"openAPIV3Schema": map[string]any{"properties": map[string]any{
				"spec":   map[string]any{"properties": props},
				"status": map[string]any{"properties": status},
			}}},
		}}},
	}}
	u.SetGroupVersionKind(crdGVK)
	u.SetName(sessionsCRD)
	return u
}

func fakeKube(objs ...*unstructured.Unstructured) *kube.Client {
	b := clientfake.NewClientBuilder().WithScheme(runtime.NewScheme())
	for _, o := range objs {
		b = b.WithObjects(o)
	}
	return &kube.Client{Client: b.Build(), Namespace: "agents"}
}

// A cluster installed before runtimeClassName existed must be reported, so
// the user upgrades before --runtime-class silently does nothing.
func TestMissingFieldsNamesWhatAnOldClusterLacks(t *testing.T) {
	missing := MissingFields(context.Background(), fakeKube(crdWith("task", "repo", "image")))
	if !slices.Contains(missing, "runtimeClassName") || !slices.Contains(missing, "mcpServers") {
		t.Fatalf("missing = %v, want runtimeClassName and mcpServers among them", missing)
	}
	if !slices.Contains(missing, "status.shown") {
		t.Fatalf("missing = %v, want status.shown (show_user) among them", missing)
	}
	if slices.Contains(missing, "task") {
		t.Fatal("a field the cluster has was reported missing")
	}
}

func channelCRDObj() *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(crdGVK)
	u.SetName(channelsCRD)
	return u
}

func requestCRDObj() *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(crdGVK)
	u.SetName(requestsCRD)
	return u
}

func TestUpToDateClusterReportsNothing(t *testing.T) {
	if m := MissingFields(context.Background(), fakeKube(crdWith(embeddedSpecFields()...), channelCRDObj(), requestCRDObj())); len(m) != 0 {
		t.Fatalf("current CRD reported missing %v", m)
	}
}

// Can't read the CRD (absent, or no RBAC for cluster-scoped objects): say
// nothing rather than guess.
func TestUnreadableCRDStaysQuiet(t *testing.T) {
	if m := MissingFields(context.Background(), fakeKube()); m != nil {
		t.Fatalf("no CRD visible, but reported %v", m)
	}
}

func TestEmbeddedCRDHasTheNewestFields(t *testing.T) {
	f := embeddedSpecFields()
	if !slices.Contains(f, "runtimeClassName") || !slices.Contains(f, "task") {
		t.Fatalf("embedded spec fields = %v", f)
	}
}

// A CRD from before gemini refuses agent: gemini outright; that is an
// outdated runtime too.
func TestMissingFieldsNamesANewerAgent(t *testing.T) {
	have := slices.DeleteFunc(embeddedSpecFields(), func(f string) bool { return f == "agent=gemini" })
	missing := MissingFields(context.Background(), fakeKube(crdWith(have...), channelCRDObj(), requestCRDObj()))
	if !slices.Equal(missing, []string{"agent=gemini"}) {
		t.Fatalf("missing = %v, want [agent=gemini]", missing)
	}
}

// A cluster from before channels has no Channel CRD at all; that is an
// outdated runtime too, and the app says "update the runtime".
func TestMissingFieldsReportsAbsentChannelCRD(t *testing.T) {
	m := MissingFields(context.Background(), fakeKube(crdWith(embeddedSpecFields()...), requestCRDObj()))
	if !slices.Contains(m, "Channel") {
		t.Fatalf("missing = %v, want Channel", m)
	}
}

// A cluster from before requests has sessions and channels CRDs but no
// Request CRD, and its sessions CRD lacks owner and collaboration.
func TestOutdatedReportsMissingRequestCRD(t *testing.T) {
	have := slices.DeleteFunc(embeddedSpecFields(), func(f string) bool {
		return f == "owner" || f == "collaboration"
	})
	m := MissingFields(context.Background(), fakeKube(crdWith(have...), channelCRDObj()))
	for _, want := range []string{"Request", "owner", "collaboration"} {
		if !slices.Contains(m, want) {
			t.Errorf("missing = %v, want %q among them", m, want)
		}
	}
	if m := MissingFields(context.Background(), fakeKube(crdWith(embeddedSpecFields()...), channelCRDObj(), requestCRDObj())); len(m) != 0 {
		t.Errorf("current cluster reported missing %v", m)
	}
}
