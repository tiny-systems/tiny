package runtime

import (
	"context"
	"testing"

	authenticationv1 "k8s.io/api/authentication/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/addons"
	"github.com/tiny-systems/tiny/internal/kube"
	"github.com/tiny-systems/tiny/internal/roles"
	"github.com/tiny-systems/tiny/internal/sessions"
	"github.com/tiny-systems/tiny/internal/settings"
)

// memberRig is one greenhouse seen through two keys: yuliya's member file
// and the owner's own.
type memberRig struct {
	g     *greenhouse
	path  string
	c     client.Client
	cs    kubernetes.Interface
	store *sessions.Store

	admin      client.Client
	adminCS    kubernetes.Interface
	adminStore *sessions.Store
}

func newMemberRig(t *testing.T) *memberRig {
	t.Helper()
	g := startGreenhouse(t)
	path, c, cs := g.memberKey(t, "yuliya")
	cfg, err := clientcmd.BuildConfigFromFlags("", path)
	if err != nil {
		t.Fatal(err)
	}
	k, err := kube.NewClientFromConfig(cfg, g.ns)
	if err != nil {
		t.Fatal(err)
	}
	adminCS, err := kubernetes.NewForConfig(g.cfg)
	if err != nil {
		t.Fatal(err)
	}
	return &memberRig{
		g: g, path: path, c: c, cs: cs, store: &sessions.Store{Kube: k},
		admin: g.admin, adminCS: adminCS, adminStore: g.adminStore(t),
	}
}

func key(name string) client.ObjectKey { return client.ObjectKey{Namespace: "bp", Name: name} }

func updateSettings(ctx context.Context, c client.Client) error {
	cm := &corev1.ConfigMap{}
	if err := c.Get(ctx, key(settings.Name), cm); err != nil {
		return err
	}
	cm.Data["agentImage"] = "elsewhere/agent:1"
	return c.Update(ctx, cm)
}

func updateEgressAllow(ctx context.Context, c client.Client) error {
	cm := &corev1.ConfigMap{}
	if err := c.Get(ctx, key(addons.ProxyAllowConfigMap), cm); err != nil {
		return err
	}
	if cm.Data == nil {
		cm.Data = map[string]string{}
	}
	cm.Annotations = map[string]string{"tinysystems.io/touched": "yes"}
	return c.Update(ctx, cm)
}

func crd() *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion("apiextensions.k8s.io/v1")
	u.SetKind("CustomResourceDefinition")
	return u
}

func fence() *networkingv1.NetworkPolicy {
	return &networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "tiny-session-egress"}}
}

func jobX() *batchv1.Job {
	return &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "x"},
		Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			RestartPolicy: corev1.RestartPolicyNever,
			Containers:    []corev1.Container{{Name: "x", Image: "busybox"}},
		}}}}
}

// memberKeyRows is everything a member's file must not do: greenhouse
// settings, stored keys, the fence, the runtime, other namespaces, and
// handing out keys. Each must fail with want in the error.
var memberKeyRows = []struct {
	name string
	do   func(context.Context, *memberRig) error
	want string
}{
	{"update tiny-settings", func(ctx context.Context, r *memberRig) error {
		return updateSettings(ctx, r.c)
	}, "forbidden"},
	{"create a ConfigMap", func(ctx context.Context, r *memberRig) error {
		return r.c.Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "x"}})
	}, "forbidden"},
	{"update tiny-egress-allow", func(ctx context.Context, r *memberRig) error {
		return updateEgressAllow(ctx, r.c)
	}, "forbidden"},
	{"read tiny-agent-env", func(ctx context.Context, r *memberRig) error {
		return r.c.Get(ctx, key("tiny-agent-env"), &corev1.Secret{})
	}, "forbidden"},
	{"list Secrets", func(ctx context.Context, r *memberRig) error {
		return r.c.List(ctx, &corev1.SecretList{}, client.InNamespace("bp"))
	}, "forbidden"},
	{"create a Secret", func(ctx context.Context, r *memberRig) error {
		return r.c.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "x"}})
	}, "forbidden"},
	{"delete the egress fence", func(ctx context.Context, r *memberRig) error {
		return r.c.Delete(ctx, fence())
	}, "forbidden"},
	{"create a Role", func(ctx context.Context, r *memberRig) error {
		return r.c.Create(ctx, &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "x"}})
	}, "forbidden"},
	{"create a RoleBinding", func(ctx context.Context, r *memberRig) error {
		return r.c.Create(ctx, &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "x"},
			RoleRef:  rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "Role", Name: "tiny-session"},
			Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Name: "tiny-member-yuliya", Namespace: "bp"}}})
	}, "forbidden"},
	{"create a ServiceAccount", func(ctx context.Context, r *memberRig) error {
		return r.c.Create(ctx, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "x"}})
	}, "forbidden"},
	{"patch the namespace", func(ctx context.Context, r *memberRig) error {
		return r.c.Patch(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "bp"}},
			client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"labels":{"x":"y"}}}`)))
	}, "forbidden"},
	{"list Sessions in another namespace", func(ctx context.Context, r *memberRig) error {
		return r.c.List(ctx, &agentsv1.SessionList{}, client.InNamespace("other"))
	}, "forbidden"},
	{"read the Sessions CRD", func(ctx context.Context, r *memberRig) error {
		return r.c.Get(ctx, client.ObjectKey{Name: "sessions.agents.tinysystems.io"}, crd())
	}, "forbidden"},
	{"delete the sleep policy", func(ctx context.Context, r *memberRig) error {
		vaps := r.cs.AdmissionregistrationV1().ValidatingAdmissionPolicies()
		return vaps.Delete(ctx, "tiny-session-sleep", metav1.DeleteOptions{})
	}, "forbidden"},
	{"create a Job", func(ctx context.Context, r *memberRig) error { return r.c.Create(ctx, jobX()) }, "forbidden"},
	{"hand out a key", func(ctx context.Context, r *memberRig) error {
		_, err := r.store.AddMember(ctx, "x")
		return err
	}, "forbidden"},
}

// TestMemberKeyFile: kubectl with a member's file can't change any
// greenhouse setting, read a stored key, move the fence or the runtime,
// reach another namespace, or hand out keys.
func TestMemberKeyFile(t *testing.T) {
	r := newMemberRig(t)
	ctx := context.Background()
	for _, row := range memberKeyRows {
		t.Run(row.name, func(t *testing.T) {
			eventually(t, func() error { return row.do(ctx, r) }, row.want)
		})
	}
}

// TestOwnerKeyKeepsWorking: today's key does the allowed counterpart of
// every row a member is refused.
func TestOwnerKeyKeepsWorking(t *testing.T) {
	r := newMemberRig(t)
	ctx := context.Background()
	if err := r.admin.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "other"}}); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name string
		do   func() error
	}{
		{"update tiny-settings", func() error { return updateSettings(ctx, r.admin) }},
		{"create a ConfigMap", func() error {
			return r.admin.Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "x"}})
		}},
		{"update tiny-egress-allow", func() error { return updateEgressAllow(ctx, r.admin) }},
		{"read tiny-agent-env", func() error { return r.admin.Get(ctx, key("tiny-agent-env"), &corev1.Secret{}) }},
		{"list Secrets", func() error { return r.admin.List(ctx, &corev1.SecretList{}, client.InNamespace("bp")) }},
		{"create a Secret", func() error {
			return r.admin.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "x"}})
		}},
		{"create a Role", func() error {
			return r.admin.Create(ctx, &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "x"}})
		}},
		{"create a ServiceAccount", func() error {
			return r.admin.Create(ctx, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "x"}})
		}},
		{"patch the namespace", func() error {
			return r.admin.Patch(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "bp"}},
				client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"labels":{"x":"y"}}}`)))
		}},
		{"list Sessions in another namespace", func() error {
			return r.admin.List(ctx, &agentsv1.SessionList{}, client.InNamespace("other"))
		}},
		{"read the Sessions CRD", func() error {
			return r.admin.Get(ctx, client.ObjectKey{Name: "sessions.agents.tinysystems.io"}, crd())
		}},
		{"read the sleep policy", func() error {
			vaps := r.adminCS.AdmissionregistrationV1().ValidatingAdmissionPolicies()
			_, err := vaps.Get(ctx, "tiny-session-sleep", metav1.GetOptions{})
			return err
		}},
		{"create a Job", func() error { return r.admin.Create(ctx, jobX()) }},
		{"hand out a key", func() error {
			_, err := r.adminStore.AddMember(ctx, "x")
			return err
		}},
		// Last: the fence goes away for good.
		{"delete the egress fence", func() error {
			return r.admin.Delete(ctx, fence())
		}},
	} {
		if err := row.do(); err != nil {
			t.Errorf("owner: %s: %v", row.name, err)
		}
	}
}

// TestMemberKeyIdentity: the API server knows the file as yuliya's key.
func TestMemberKeyIdentity(t *testing.T) {
	g := startGreenhouse(t)
	_, _, cs := g.memberKey(t, "yuliya")
	rev, err := cs.AuthenticationV1().SelfSubjectReviews().Create(context.Background(),
		&authenticationv1.SelfSubjectReview{}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if want := roles.MemberUsername("bp", "yuliya"); rev.Status.UserInfo.Username != want {
		t.Fatalf("the file is %q, want %q", rev.Status.UserInfo.Username, want)
	}
}

// TestTakingBackAKey: once the owner takes yuliya's key back, the file
// she still holds is refused at once, and her helpers stay hers.
func TestTakingBackAKey(t *testing.T) {
	g := startGreenhouse(t)
	ctx := context.Background()
	_, c, _ := g.memberKey(t, "yuliya")
	if err := c.List(ctx, &agentsv1.SessionList{}, client.InNamespace("bp")); err != nil {
		t.Fatalf("her key before it was taken back: %v", err)
	}
	owner := roles.MemberUsername("bp", "yuliya")
	hers := &agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "hers"},
		Spec: agentsv1.SessionSpec{Task: "t", Owner: owner}}
	if err := g.admin.Create(ctx, hers); err != nil {
		t.Fatal(err)
	}
	if err := g.adminStore(t).RemoveMember(ctx, "yuliya"); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() error { return c.List(ctx, &agentsv1.SessionList{}, client.InNamespace("bp")) }, "Unauthorized")
	if err := g.admin.Get(ctx, key("hers"), hers); err != nil {
		t.Fatalf("her helper after the key went: %v", err)
	}
	if hers.Spec.Owner != owner {
		t.Errorf("her helper's owner = %q, want %q", hers.Spec.Owner, owner)
	}
	if err := g.adminStore(t).RemoveMember(ctx, "yuliya"); err == nil || err.Error() != "no one named yuliya here" {
		t.Errorf("taking it back twice: %v", err)
	}
	if err := g.admin.Get(ctx, key("tiny-member-yuliya"), &corev1.ServiceAccount{}); !apierrors.IsNotFound(err) {
		t.Errorf("her ServiceAccount: %v", err)
	}
}
