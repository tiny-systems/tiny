/*
Package runtimeinstall makes `tiny new` self-sufficient: the session runtime
(two CRDs, the sidecar's ServiceAccount and its admission policy — no pods) travels inside the
binary and is applied on first contact, so the first command a person
learns is the one that does their work.

The manifests are embedded straight from this repo's config/ — the same
files the controller is developed against, so client and runtime cannot
drift apart.
*/
package runtimeinstall

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	k8syaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/restmapper"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/rest"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/config"
	"github.com/tiny-systems/tiny/internal/kube"
	"github.com/tiny-systems/tiny/internal/settings"
)

// ConfirmPrompt is what the CLI shows before first-contact install — kept
// beside the manifests so the words can't drift from what gets applied.
const ConfirmPrompt = "install the tiny session runtime (2 CRDs, a ServiceAccount and its admission policy — no pods)"

// Installed reports whether the runtime is already present — listing
// Sessions proves the CRD is served. Only a missing kind means "not
// installed"; RBAC denials and transient errors must not trigger a
// surprise re-apply.
func Installed(ctx context.Context, k *kube.Client) bool {
	list := &agentsv1.SessionList{}
	err := k.Client.List(ctx, list, client.InNamespace(k.Namespace))
	if err == nil {
		return true
	}
	return !meta.IsNoMatchError(err) && !apierrors.IsNotFound(err)
}

// Apply installs everything embedded: cluster-scoped CRDs as-is, namespaced
// objects into the client's namespace. Server-side apply, so re-running is a
// no-op and upgrades are the same verb as installs.
func Apply(ctx context.Context, restCfg *rest.Config, namespace string) error {
	dyn, err := dynamic.NewForConfig(restCfg)
	if err != nil {
		return err
	}
	disco, err := discovery.NewDiscoveryClientForConfig(restCfg)
	if err != nil {
		return err
	}
	mapper := restmapper.NewDeferredDiscoveryRESTMapper(memory.NewMemCacheClient(disco))

	var docs []*unstructured.Unstructured
	err = fs.WalkDir(config.Manifests, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := config.Manifests.ReadFile(path)
		if err != nil {
			return err
		}
		for doc := range bytes.SplitSeq(raw, []byte("\n---")) {
			if len(bytes.TrimSpace(doc)) == 0 {
				continue
			}
			obj := &unstructured.Unstructured{}
			if err := k8syaml.Unmarshal(doc, &obj.Object); err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			if obj.GetKind() == "" {
				continue
			}
			docs = append(docs, obj)
		}
		return nil
	})
	if err != nil {
		return err
	}

	// CRDs first, then everything else — the mapper cannot map a kind whose
	// definition is not established yet.
	var crds, others []*unstructured.Unstructured
	for _, o := range docs {
		if o.GetKind() == "CustomResourceDefinition" {
			crds = append(crds, o)
		} else {
			others = append(others, o)
		}
	}
	// The namespace itself first — a freshly picked "new namespace" only
	// exists as intent until here.
	nsObj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Namespace",
		"metadata":   map[string]any{"name": namespace},
	}}
	if err := apply(ctx, dyn, mapper, nsObj, ""); err != nil {
		return err
	}
	for _, o := range crds {
		if err := apply(ctx, dyn, mapper, o, ""); err != nil {
			return err
		}
	}
	mapper.Reset()
	// Admission policies before the roles: a policy narrows a right the
	// Role grants (tiny-session-sleep narrows deployments/scale), and a
	// cluster that cannot take the policy must not get the bare right.
	sortForApply(others)
	for _, o := range others {
		if err := apply(ctx, dyn, mapper, o, namespace); err != nil {
			return err
		}
	}
	// Stamp last: the namespace apply above left no stamp (same field
	// manager), so a run that stopped part-way reads as outdated.
	nsObj.SetAnnotations(stampAnnotations(Version()))
	if err := apply(ctx, dyn, mapper, nsObj, ""); err != nil {
		return err
	}
	labelGreenhouses(ctx, dyn)
	return nil
}

// labelGreenhouses marks every other greenhouse on the cluster
// (settings.RuntimeLabel) as far as the caller may. The member sandbox's
// binding just applied is cluster-wide and holds only in labelled
// namespaces; until a greenhouse is labelled its members are refused
// outright (tiny-member-greenhouse), so this spares its owner the wait
// for their own tiny init. Only namespaces whose tiny-settings exists:
// with the label and without it, the sandbox refuses every pod there,
// the owner's too. Best effort: a caller who may not list ConfigMaps
// cluster-wide or patch a namespace leaves it to that namespace's next
// tiny init; nothing here stops the install.
func labelGreenhouses(ctx context.Context, dyn dynamic.Interface) {
	cms, err := dyn.Resource(schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}).
		List(ctx, metav1.ListOptions{FieldSelector: "metadata.name=" + settings.Name})
	if err != nil {
		return
	}
	patch := []byte(`{"metadata":{"labels":{"` + settings.RuntimeLabel + `":"true"}}}`)
	nss := dyn.Resource(schema.GroupVersionResource{Version: "v1", Resource: "namespaces"})
	for _, cm := range cms.Items {
		if cm.GetName() != settings.Name {
			continue
		}
		_, _ = nss.Patch(ctx, cm.GetNamespace(), types.MergePatchType, patch, metav1.PatchOptions{FieldManager: "tiny"})
	}
}

func sortForApply(objs []*unstructured.Unstructured) {
	slices.SortStableFunc(objs, func(a, b *unstructured.Unstructured) int {
		return cmp.Compare(applyRank(a), applyRank(b))
	})
}

func applyRank(o *unstructured.Unstructured) int {
	switch o.GetKind() {
	case "ValidatingAdmissionPolicy":
		return 0
	case "ValidatingAdmissionPolicyBinding":
		return 1
	default:
		return 2
	}
}

func apply(ctx context.Context, dyn dynamic.Interface, mapper meta.RESTMapper, obj *unstructured.Unstructured, namespace string) error {
	gvk := obj.GroupVersionKind()
	mapping, err := mapper.RESTMapping(schema.GroupKind{Group: gvk.Group, Kind: gvk.Kind}, gvk.Version)
	if err != nil {
		return fmt.Errorf("map %s: %w", gvk.Kind, err)
	}
	var iface dynamic.ResourceInterface = dyn.Resource(mapping.Resource)
	if mapping.Scope.Name() == meta.RESTScopeNameNamespace {
		ns := namespace
		if ns == "" {
			ns = "default"
		}
		obj.SetNamespace(ns)
		iface = dyn.Resource(mapping.Resource).Namespace(ns)
	}
	data, err := obj.MarshalJSON()
	if err != nil {
		return err
	}
	_, err = iface.Patch(ctx, obj.GetName(), types.ApplyPatchType, data, metav1.PatchOptions{
		FieldManager: "tiny",
		Force:        ptrBool(true),
	})
	if err != nil {
		return fmt.Errorf("apply %s/%s: %w", strings.ToLower(gvk.Kind), obj.GetName(), err)
	}
	return nil
}

func ptrBool(b bool) *bool { return &b }
