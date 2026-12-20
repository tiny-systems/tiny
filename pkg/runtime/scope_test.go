package runtime

import (
	"bytes"
	"context"
	"os"
	"testing"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	k8syaml "sigs.k8s.io/yaml"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/runtimeinstall"
	"github.com/tiny-systems/tiny/internal/settings"
)

// TestDenyBindingsAreScoped: a binding is cluster-wide and its params are
// looked up before the policy's matchConditions, so one that refuses when
// its params are missing must select greenhouses only, or it refuses every
// matching request in every other namespace, for everyone.
func TestDenyBindingsAreScoped(t *testing.T) {
	raw, err := os.ReadFile("../../config/install/install.yaml")
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for doc := range bytes.SplitSeq(raw, []byte("\n---")) {
		var head metav1.TypeMeta
		if err := k8syaml.Unmarshal(doc, &head); err != nil || head.Kind != "ValidatingAdmissionPolicyBinding" {
			continue
		}
		b := &admissionv1.ValidatingAdmissionPolicyBinding{}
		if err := k8syaml.Unmarshal(doc, b); err != nil {
			t.Fatal(err)
		}
		p := b.Spec.ParamRef
		if p == nil || p.ParameterNotFoundAction == nil || *p.ParameterNotFoundAction != admissionv1.DenyAction {
			continue
		}
		seen++
		m := b.Spec.MatchResources
		if m == nil || m.NamespaceSelector == nil || m.NamespaceSelector.MatchLabels[settings.RuntimeLabel] != "true" {
			t.Errorf("binding %s denies when its params are missing but isn't scoped to namespaces labelled %s=true",
				b.Name, settings.RuntimeLabel)
		}
	}
	if seen == 0 {
		t.Fatal("no binding with parameterNotFoundAction Deny found: the check reads nothing")
	}
}

// TestSandboxBindsGreenhousesOnly: with the member sandbox in force, the
// owner starts a pod in a namespace tiny never touched (no tiny-settings:
// the cluster's own, another team's), and a member in a greenhouse whose
// tiny-settings went missing is still refused.
func TestSandboxBindsGreenhousesOnly(t *testing.T) {
	r := newMemberRig(t)
	r.seedHelpers(t)
	ctx := context.Background()

	ns := &corev1.Namespace{}
	if err := r.admin.Get(ctx, client.ObjectKey{Name: "bp"}, ns); err != nil {
		t.Fatal(err)
	}
	if ns.Labels[settings.RuntimeLabel] != "true" {
		t.Fatalf("Init left bp unlabelled: %v", ns.Labels)
	}

	// The sandbox is in force: her helper outside the sandbox is refused.
	eventually(t, func() error {
		return r.c.Create(ctx, r.newHelper("bare", func(s *agentsv1.Session) { s.Spec.RuntimeClassName = "" }),
			client.DryRunAll)
	}, "only the owner can change this")
	works(t, "start her helper in the sandbox", func() error {
		return r.c.Create(ctx, r.newHelper("boxed", nil), client.DryRunAll)
	})

	// A namespace without tiny-settings: the owner's (any admin's) pod
	// starts, as local-path's helper pod must in kube-system.
	for _, o := range []client.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "plain"}},
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "plain", Name: "default"}},
	} {
		if err := r.admin.Create(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	works(t, "start a pod where tiny isn't", func() error {
		return r.admin.Create(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "plain", Name: "helper-pod"},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "x", Image: "busybox"}}}})
	})

	// The greenhouse's tiny-settings gone: her helper is refused, not let
	// through unchecked.
	gone := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: settings.Name}}
	if err := r.admin.Delete(ctx, gone); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() error {
		return r.c.Create(ctx, r.newHelper("boxed", nil), client.DryRunAll)
	}, "no params found")
}

// TestInitLabelsAnOlderGreenhouse: a greenhouse installed before the label
// gets it at its next tiny init.
func TestInitLabelsAnOlderGreenhouse(t *testing.T) {
	g := startGreenhouse(t)
	ctx := context.Background()
	unlabel := []byte(`{"metadata":{"labels":{"` + settings.RuntimeLabel + `":null}}}`)
	if err := g.admin.Patch(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "bp"}},
		client.RawPatch(types.MergePatchType, unlabel)); err != nil {
		t.Fatal(err)
	}
	if err := Init(ctx, g.cfg, "bp", Options{EgressProxy: true}); err != nil {
		t.Fatal(err)
	}
	ns := &corev1.Namespace{}
	if err := g.admin.Get(ctx, client.ObjectKey{Name: "bp"}, ns); err != nil {
		t.Fatal(err)
	}
	if ns.Labels[settings.RuntimeLabel] != "true" {
		t.Fatalf("bp labels after tiny init: %v, want %s=true", ns.Labels, settings.RuntimeLabel)
	}
}

// TestMemberRefusedOutsideGreenhouse: another greenhouse on the cluster
// that the new, scoped sandbox binding reached before its label did. Her
// key starts nothing there until the owner updates it; the owner's work
// goes on; once labelled, she works again inside the sandbox.
func TestMemberRefusedOutsideGreenhouse(t *testing.T) {
	r := newMemberRig(t)
	r.seedHelpers(t)
	ctx := context.Background()
	works(t, "start her helper in the greenhouse", func() error {
		return r.c.Create(ctx, r.newHelper("boxed", nil), client.DryRunAll)
	})

	setLabel := func(v string) {
		t.Helper()
		val := "null"
		if v != "" {
			val = `"` + v + `"`
		}
		p := []byte(`{"metadata":{"labels":{"` + settings.RuntimeLabel + `":` + val + `}}}`)
		if err := r.admin.Patch(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "bp"}},
			client.RawPatch(types.MergePatchType, p)); err != nil {
			t.Fatal(err)
		}
	}
	const refusal = "the owner needs to update this greenhouse before members can start helpers here"

	setLabel("")
	eventually(t, func() error {
		return r.c.Create(ctx, r.newHelper("boxed", nil), client.DryRunAll)
	}, refusal)
	works(t, "the owner starts a helper while unlabelled", func() error {
		return r.admin.Create(ctx, &agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "owners-new"},
			Spec: agentsv1.SessionSpec{Task: "t", Owner: r.adminName}}, client.DryRunAll)
	})

	setLabel("false")
	eventually(t, func() error {
		return r.c.Create(ctx, r.newHelper("boxed", nil), client.DryRunAll)
	}, refusal)

	setLabel("true")
	works(t, "start her helper once labelled", func() error {
		return r.c.Create(ctx, r.newHelper("boxed", nil), client.DryRunAll)
	})
	eventually(t, func() error {
		return r.c.Create(ctx, r.newHelper("bare", func(s *agentsv1.Session) { s.Spec.RuntimeClassName = "" }),
			client.DryRunAll)
	}, "only the owner can change this")
}

// TestInstallLabelsOtherGreenhouses: installing the runtime anywhere
// labels every namespace on the cluster whose tiny-settings exists, and
// none without (the sandbox would refuse every pod there).
func TestInstallLabelsOtherGreenhouses(t *testing.T) {
	g := startGreenhouse(t)
	ctx := context.Background()
	for _, o := range []client.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "older"}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "older", Name: settings.Name}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "keysonly"}},
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "keysonly", Name: "tiny-member-x"}},
	} {
		if err := g.admin.Create(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	if err := runtimeinstall.Apply(ctx, g.cfg, "bp"); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"older": "true", "keysonly": "", "bp": "true"} {
		ns := &corev1.Namespace{}
		if err := g.admin.Get(ctx, client.ObjectKey{Name: name}, ns); err != nil {
			t.Fatal(err)
		}
		if got := ns.Labels[settings.RuntimeLabel]; got != want {
			t.Errorf("%s: %s=%q, want %q", name, settings.RuntimeLabel, got, want)
		}
	}
}
