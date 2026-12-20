package workload

// A session created while its namesake's workspace PVC was still
// terminating adopted the dying claim; GC swept it and the pod parked
// Pending on a claim that never returned. ensureWorkspace must refuse
// both a terminating claim and one owned by a different session.

import (
	"errors"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
)

func workspaceScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := agentsv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func testSession(uid types.UID) *agentsv1.Session {
	return &agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Name: "s1", Namespace: "ns", UID: uid}}
}

func TestEnsureWorkspaceRefusesTerminatingClaim(t *testing.T) {
	scheme := workspaceScheme(t)
	now := metav1.Now()
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{
		Name: "s1-workspace", Namespace: "ns",
		DeletionTimestamp: &now, Finalizers: []string{"kubernetes.io/pvc-protection"},
	}}
	c := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(pvc).Build()

	err := ensureWorkspace(t.Context(), c, testSession("uid-new"), false)
	if err == nil || !strings.Contains(err.Error(), "still being deleted") {
		t.Fatalf("want loud terminating-claim error, got %v", err)
	}
}

func TestEnsureWorkspaceRefusesForeignClaim(t *testing.T) {
	scheme := workspaceScheme(t)
	old := testSession("uid-old")
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "s1-workspace", Namespace: "ns"}}
	if err := controllerutil.SetControllerReference(old, pvc, scheme); err != nil {
		t.Fatal(err)
	}
	c := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(pvc).Build()

	err := ensureWorkspace(t.Context(), c, testSession("uid-new"), false)
	if err == nil || !strings.Contains(err.Error(), "earlier session") {
		t.Fatalf("want foreign-owner error, got %v", err)
	}
}

// A claim made ahead of the Session under its name (by a member, say)
// has no controller, or another one: never adopted.
func TestEnsureWorkspaceRefusesUncontrolledClaim(t *testing.T) {
	scheme := workspaceScheme(t)
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "s1-workspace", Namespace: "ns"}}
	c := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(pvc).Build()
	if err := ensureWorkspace(t.Context(), c, testSession("uid-new"), false); err == nil {
		t.Fatal("a claim no Session controls was adopted")
	}
}

// The same for the Deployment: one already there under the helper's name
// is used only when this Session controls it.
func TestEnsureRefusesSquattedDeployment(t *testing.T) {
	scheme := workspaceScheme(t)
	if err := appsv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	se := testSession("uid-new")
	claim := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "s1-workspace", Namespace: "ns"}}
	if err := controllerutil.SetControllerReference(se, claim, scheme); err != nil {
		t.Fatal(err)
	}
	for name, owner := range map[string]*agentsv1.Session{"no controller": nil, "another Session": testSession("uid-old")} {
		dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "s1-agent", Namespace: "ns"}}
		if owner != nil {
			if err := controllerutil.SetControllerReference(owner, dep, scheme); err != nil {
				t.Fatal(err)
			}
		}
		c := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(claim.DeepCopy(), dep).Build()
		if err := Ensure(t.Context(), c, se); err == nil || !strings.Contains(err.Error(), "isn't this helper's") {
			t.Errorf("%s: a Deployment this Session doesn't control was adopted: %v", name, err)
		}
	}
	own := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "s1-agent", Namespace: "ns"}}
	if err := controllerutil.SetControllerReference(se, own, scheme); err != nil {
		t.Fatal(err)
	}
	c := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(claim.DeepCopy(), own).Build()
	if err := Ensure(t.Context(), c, se); err != nil {
		t.Errorf("its own Deployment: %v", err)
	}
}

func TestEnsureWorkspaceAcceptsOwnClaimAndCreatesFresh(t *testing.T) {
	scheme := workspaceScheme(t)
	se := testSession("uid-1")
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "s1-workspace", Namespace: "ns"}}
	if err := controllerutil.SetControllerReference(se, pvc, scheme); err != nil {
		t.Fatal(err)
	}
	c := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(pvc).Build()
	if err := ensureWorkspace(t.Context(), c, se, false); err != nil {
		t.Fatalf("own claim must be accepted: %v", err)
	}

	// And with nothing there, a fresh claim is created and owned.
	c2 := clientfake.NewClientBuilder().WithScheme(scheme).Build()
	if err := ensureWorkspace(t.Context(), c2, se, false); err != nil {
		t.Fatalf("fresh create: %v", err)
	}
	got := &corev1.PersistentVolumeClaim{}
	if err := c2.Get(t.Context(), types.NamespacedName{Namespace: "ns", Name: "s1-workspace"}, got); err != nil {
		t.Fatal(err)
	}
	if owner := metav1.GetControllerOf(got); owner == nil || owner.UID != se.UID {
		t.Fatalf("fresh claim not owned by session: %+v", got.OwnerReferences)
	}
}

// The artifact store is handed to agents as "http://tiny-minio:9000", a
// bare short name. NO_PROXY matches a host exactly or as a domain
// suffix, so ".svc" does not cover it — without the exact name the store
// dies the moment the egress allow-list is switched on.
func TestNoProxyCoversInNamespaceServices(t *testing.T) {
	list := noProxyList("http://10.96.0.5:3128", "10.96.0.5")
	for _, host := range []string{"tiny-minio", "tiny-zot", "tiny-egress"} {
		if !slices.Contains(strings.Split(list, ","), host) {
			t.Errorf("NO_PROXY is missing %q — that traffic would be proxied and refused", host)
		}
	}
	if !strings.Contains(list, ".svc") {
		t.Error("NO_PROXY is missing .svc — expose_port URLs would be proxied")
	}
	if noProxyList("", "") != "" {
		t.Error("NO_PROXY should be empty when no proxy is configured")
	}
}

// Kubernetes defaults to Always only for :latest, so a moving tag like
// :main is cached on the node forever — a runner installed once keeps the
// binary it first pulled, however many releases later.
func TestPullPolicyFollowsTagMutability(t *testing.T) {
	always := []string{
		"ghcr.io/tiny-systems/controller:main",
		"ghcr.io/tiny-systems/agent:latest",
		"ghcr.io/tiny-systems/controller:dev-1a2b3c",
		"ghcr.io/tiny-systems/agent", // no tag means :latest
		"ghcr.io/x/y:master",
	}
	cached := []string{
		"ghcr.io/tiny-systems/agent:0.10.1",
		"ghcr.io/tiny-systems/controller:v0.9.0",
		"golang:1.26",
		// A registry with a port must not be mistaken for a tag.
		"10.43.0.5:5000/library/golang:1.26",
	}
	for _, img := range always {
		if got := PullPolicyFor(img); got != corev1.PullAlways {
			t.Errorf("PullPolicyFor(%q) = %v, want Always — a moving tag must be refetched", img, got)
		}
	}
	for _, img := range cached {
		if got := PullPolicyFor(img); got != corev1.PullIfNotPresent {
			t.Errorf("PullPolicyFor(%q) = %v, want IfNotPresent — a version tag is immutable", img, got)
		}
	}
}

// TestEnsureChecksTheDeploymentFirst: a squatted Deployment is refused
// before the workspace is made, so its pod never binds the real one.
func TestEnsureChecksTheDeploymentFirst(t *testing.T) {
	scheme := workspaceScheme(t)
	if err := appsv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	se := testSession("uid-new")
	squat := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "s1-agent", Namespace: "ns"}}
	c := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(squat).Build()
	if err := Ensure(t.Context(), c, se); err == nil {
		t.Fatal("a squatted Deployment was adopted")
	}
	err := c.Get(t.Context(), types.NamespacedName{Namespace: "ns", Name: "s1-workspace"}, &corev1.PersistentVolumeClaim{})
	if err == nil {
		t.Fatal("the workspace was made next to a squatted Deployment")
	}
}

// TestEnsureNewAdoptsNothing: right after its Session is made, a
// Deployment or workspace under its name carrying its genuine uid (a
// member's key racing the greenhouse's checks) is still never used.
func TestEnsureNewAdoptsNothing(t *testing.T) {
	scheme := workspaceScheme(t)
	if err := appsv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	se := testSession("uid-new")
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "s1-agent", Namespace: "ns"}}
	dep.Spec.Template.Labels = map[string]string{SessionLabel: "s1", appLabel: sessionApp}
	claim := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "s1-workspace", Namespace: "ns"}}
	for _, o := range []metav1.Object{dep, claim} {
		if err := controllerutil.SetControllerReference(se, o, scheme); err != nil {
			t.Fatal(err)
		}
	}
	for name, objs := range map[string][]client.Object{
		"her Deployment": {dep.DeepCopy()},
		"her workspace":  {claim.DeepCopy()},
	} {
		c := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
		if err := EnsureNew(t.Context(), c, se, false); err == nil || !errors.Is(err, ErrNotThisHelpers) {
			t.Errorf("%s with the genuine uid: %v", name, err)
		}
		// And it doesn't outlive the refusal.
		for _, o := range objs {
			if err := c.Get(t.Context(), client.ObjectKeyFromObject(o), o.DeepCopyObject().(client.Object)); err == nil {
				t.Errorf("%s: still there after the refusal", name)
			}
		}
	}
}

// TestEnsureNewLeavesTheOwnersOwnAlone: what a just-made Session finds
// under its name is removed only when it is provably a helper's part made
// ahead (controlled by a Session of this name, a Deployment with tiny's
// labels). The owner's own disk or Deployment of that name, with no such
// owner, is refused and kept.
func TestEnsureNewLeavesTheOwnersOwnAlone(t *testing.T) {
	scheme := workspaceScheme(t)
	if err := appsv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	se := testSession("uid-new")
	tinyLabels := map[string]string{SessionLabel: "s1", appLabel: sessionApp}
	sessionRef := func(name string) []metav1.OwnerReference {
		return []metav1.OwnerReference{{APIVersion: agentsv1.GroupVersion.String(), Kind: "Session",
			Name: name, UID: "made-up", Controller: ptr(true)}}
	}
	legacyClaim := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "s1-workspace", Namespace: "ns"}}
	legacyDep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "s1-agent", Namespace: "ns"}}
	legacyDep.Spec.Template.Labels = tinyLabels
	otherRefClaim := legacyClaim.DeepCopy()
	otherRefClaim.OwnerReferences = []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "StatefulSet",
		Name: "s1", UID: "db", Controller: ptr(true)}}
	otherSessionClaim := legacyClaim.DeepCopy()
	otherSessionClaim.OwnerReferences = sessionRef("s2")
	unlabelledDep := legacyDep.DeepCopy()
	unlabelledDep.OwnerReferences = sessionRef("s1")
	unlabelledDep.Spec.Template.Labels = map[string]string{"app": "mine"}
	foreignGroupDep := legacyDep.DeepCopy()
	foreignGroupDep.OwnerReferences = sessionRef("s1")
	foreignGroupDep.OwnerReferences[0].APIVersion = "example.com/v1"
	for name, o := range map[string]client.Object{
		"the owner's own workspace":               legacyClaim,
		"a workspace a StatefulSet keeps":         otherRefClaim,
		"a workspace of another helper":           otherSessionClaim,
		"the owner's own Deployment":              legacyDep,
		"a Deployment without tiny's labels":      unlabelledDep,
		"a Deployment of another group's Session": foreignGroupDep,
	} {
		c := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(o.DeepCopyObject().(client.Object)).Build()
		if err := EnsureNew(t.Context(), c, se, false); err == nil || !errors.Is(err, ErrNotThisHelpers) {
			t.Errorf("%s: %v, want a refusal", name, err)
		}
		if err := c.Get(t.Context(), client.ObjectKeyFromObject(o), o.DeepCopyObject().(client.Object)); err != nil {
			t.Errorf("%s: taken away: %v", name, err)
		}
	}

	// One made ahead for this helper (a Session of its name, any uid) goes.
	for name, o := range map[string]client.Object{
		"a workspace made ahead": func() client.Object {
			p := legacyClaim.DeepCopy()
			p.OwnerReferences = sessionRef("s1")
			return p
		}(),
		"a Deployment made ahead": func() client.Object {
			d := legacyDep.DeepCopy()
			d.OwnerReferences = sessionRef("s1")
			return d
		}(),
	} {
		c := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(o).Build()
		if err := EnsureNew(t.Context(), c, se, false); err == nil || !errors.Is(err, ErrNotThisHelpers) {
			t.Errorf("%s: %v, want a refusal", name, err)
		}
		if err := c.Get(t.Context(), client.ObjectKeyFromObject(o), o.DeepCopyObject().(client.Object)); !apierrors.IsNotFound(err) {
			t.Errorf("%s: still there: %v", name, err)
		}
	}
}

// TestNameTaken: a name whose Deployment or workspace is already there
// is refused before a Session is made under it.
func TestNameTaken(t *testing.T) {
	scheme := workspaceScheme(t)
	if err := appsv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	for name, objs := range map[string][]client.Object{
		"a workspace":  {&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "s1-workspace", Namespace: "ns"}}},
		"a Deployment": {&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "s1-agent", Namespace: "ns"}}},
	} {
		c := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
		if err := NameTaken(t.Context(), c, "ns", "s1"); !errors.Is(err, ErrNameTaken) {
			t.Errorf("%s: %v", name, err)
		}
	}
	c := clientfake.NewClientBuilder().WithScheme(scheme).Build()
	if err := NameTaken(t.Context(), c, "ns", "s1"); err != nil {
		t.Errorf("free name: %v", err)
	}
	if err := NameTaken(t.Context(), c, "ns", ""); err != nil {
		t.Errorf("generated name: %v", err)
	}
}
