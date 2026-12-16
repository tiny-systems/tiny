package runtimeinstall

import (
	"bytes"
	"context"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	k8syaml "k8s.io/apimachinery/pkg/util/yaml"

	"github.com/tiny-systems/tiny/config"
	"github.com/tiny-systems/tiny/internal/kube"
)

const (
	sessionsCRD = "sessions.agents.tinysystems.io"
	channelsCRD = "channels.agents.tinysystems.io"
	requestsCRD = "requests.agents.tinysystems.io"
)

var crdGVK = schema.GroupVersionKind{Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition"}

// MissingFields lists Session spec fields this binary knows and the
// cluster's CRD doesn't, and "Channel" or "Request" when the cluster has no such CRD. The API server drops those fields without an
// error, so an outdated runtime makes newer flags silently do nothing.
// Creates refuse that case on their own (see workload.RefuseIfPruned);
// this is the early warning, shown before anything is attempted.
//
// It returns nil whenever it can't tell: CRDs are cluster-scoped and many
// namespace users may not read them, and a warning built on a guess is
// worse than none.
func MissingFields(ctx context.Context, k *kube.Client) []string {
	want := embeddedSpecFields()
	if len(want) == 0 {
		return nil
	}
	crd := &unstructured.Unstructured{}
	crd.SetGroupVersionKind(crdGVK)
	if err := k.Client.Get(ctx, types.NamespacedName{Name: sessionsCRD}, crd); err != nil {
		return nil
	}
	have := specFields(crd.Object)
	if len(have) == 0 {
		return nil
	}
	var missing []string
	for _, f := range want {
		if !slices.Contains(have, f) {
			missing = append(missing, f)
		}
	}
	// A runtime from before channels lacks the whole Channel CRD. Only a
	// clear NotFound counts: the sessions CRD was just readable, so this
	// one is too unless it doesn't exist.
	ch := &unstructured.Unstructured{}
	ch.SetGroupVersionKind(crdGVK)
	if err := k.Client.Get(ctx, types.NamespacedName{Name: channelsCRD}, ch); apierrors.IsNotFound(err) {
		missing = append(missing, "Channel")
	}
	// Likewise a runtime from before requests.
	rq := &unstructured.Unstructured{}
	rq.SetGroupVersionKind(crdGVK)
	if err := k.Client.Get(ctx, types.NamespacedName{Name: requestsCRD}, rq); apierrors.IsNotFound(err) {
		missing = append(missing, "Request")
	}
	return missing
}

func embeddedSpecFields() []string {
	raw, err := config.Manifests.ReadFile("crd/bases/agents.tinysystems.io_sessions.yaml")
	if err != nil {
		return nil
	}
	obj := map[string]any{}
	if err := k8syaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096).Decode(&obj); err != nil {
		return nil
	}
	return specFields(obj)
}

// specFields reads the Session schema's spec properties, plus its status
// properties as "status.<name>": a status field the CRD lacks is dropped
// just as silently (show_user's status.shown on an old runtime).
func specFields(obj map[string]any) []string {
	versions, _, _ := unstructured.NestedSlice(obj, "spec", "versions")
	if len(versions) == 0 {
		return nil
	}
	v, ok := versions[0].(map[string]any)
	if !ok {
		return nil
	}
	props, _, _ := unstructured.NestedMap(v, "schema", "openAPIV3Schema", "properties", "spec", "properties")
	status, _, _ := unstructured.NestedMap(v, "schema", "openAPIV3Schema", "properties", "status", "properties")
	out := make([]string, 0, len(props)+len(status))
	for name := range props {
		out = append(out, name)
	}
	// Each agent the CRD accepts counts as a field too ("agent=gemini"):
	// an older CRD refuses a newer agent outright, which is as much an
	// outdated runtime as a dropped field.
	enum, _, _ := unstructured.NestedSlice(props, "agent", "enum")
	for _, a := range enum {
		if name, ok := a.(string); ok {
			out = append(out, "agent="+name)
		}
	}
	for name := range status {
		out = append(out, "status."+name)
	}
	slices.Sort(out)
	return out
}
