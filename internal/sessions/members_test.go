package sessions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/tiny-systems/tiny/internal/kube"
	"github.com/tiny-systems/tiny/internal/roles"
	"github.com/tiny-systems/tiny/internal/settings"
)

// memberStore is a fake greenhouse that knows ServiceAccounts and RBAC.
func memberStore(t *testing.T) *Store {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, rbacv1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	// A greenhouse after tiny init: its namespace and its switchboard.
	c := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "bp"}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: settings.Name}},
	).Build()
	return &Store{Kube: &kube.Client{Client: c, Namespace: "bp", RESTConfig: &rest.Config{Host: "https://h"}}}
}

// TestMemberKubeconfig: a member's file names one cluster (the same server
// and CA as the owner's), one user holding the token, and one context in
// the greenhouse's namespace, already current.
func TestMemberKubeconfig(t *testing.T) {
	cfg := &rest.Config{Host: "https://10.0.0.1:6443", TLSClientConfig: rest.TLSClientConfig{CAData: []byte("ca-bytes")}}
	raw, err := MemberKubeconfig(cfg, "bp", "yuliya", "tok-123")
	if err != nil {
		t.Fatal(err)
	}
	kc, err := clientcmd.Load(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(kc.Clusters) != 1 || len(kc.AuthInfos) != 1 || len(kc.Contexts) != 1 {
		t.Fatalf("clusters %d, users %d, contexts %d, want one each", len(kc.Clusters), len(kc.AuthInfos), len(kc.Contexts))
	}
	cur := kc.Contexts[kc.CurrentContext]
	if cur == nil {
		t.Fatalf("current context %q is not in the file", kc.CurrentContext)
	}
	if kc.CurrentContext != "bp-yuliya" || cur.Namespace != "bp" {
		t.Errorf("context %q namespace %q, want bp-yuliya in bp", kc.CurrentContext, cur.Namespace)
	}
	cl := kc.Clusters[cur.Cluster]
	if cl == nil || cl.Server != cfg.Host || string(cl.CertificateAuthorityData) != "ca-bytes" {
		t.Errorf("cluster = %+v, want server and CA from the owner's config", cl)
	}
	u := kc.AuthInfos[cur.AuthInfo]
	if u == nil || u.Token != "tok-123" {
		t.Errorf("user carries no token")
	}

	// A CA kept in a file is read into the member's file: she has no such
	// path on her machine.
	caFile := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(caFile, []byte("ca-from-file"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg = &rest.Config{Host: "https://h", TLSClientConfig: rest.TLSClientConfig{CAFile: caFile}}
	raw, err = MemberKubeconfig(cfg, "bp", "yuliya", "t")
	if err != nil {
		t.Fatal(err)
	}
	kc, err = clientcmd.Load(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range kc.Clusters {
		if string(c.CertificateAuthorityData) != "ca-from-file" {
			t.Errorf("CA = %q, want the file's bytes", c.CertificateAuthorityData)
		}
	}
}

func TestAddMemberRefusesBadName(t *testing.T) {
	s := memberStore(t)
	for _, name := range []string{"Yuliya", "a_b", strings.Repeat("a", 31)} {
		if _, err := s.AddMember(t.Context(), name); err == nil || !strings.Contains(err.Error(), "lowercase") {
			t.Errorf("AddMember(%q) = %v, want the name rule", name, err)
		}
	}
}

func TestRemoveMemberNoOne(t *testing.T) {
	s := memberStore(t)
	err := s.RemoveMember(t.Context(), "nobody")
	if err == nil || err.Error() != "no one named nobody here" {
		t.Fatalf("RemoveMember of no one = %v", err)
	}
}

// TestRemoveMemberGivenUnderTheOldRule: a key given under the looser name
// rule of an earlier release is still taken back; names that were never
// a member's are still refused.
func TestRemoveMemberGivenUnderTheOldRule(t *testing.T) {
	s := memberStore(t)
	c := s.Kube.Client
	for _, legacy := range []string{"ann--b", "ann-", "x-agent-y"} {
		meta := metav1.ObjectMeta{Namespace: "bp", Name: roles.MemberPrefix + legacy}
		if err := c.Create(t.Context(), &corev1.ServiceAccount{ObjectMeta: meta}); err != nil {
			t.Fatal(err)
		}
		if err := c.Create(t.Context(), &rbacv1.RoleBinding{ObjectMeta: meta,
			RoleRef: rbacv1.RoleRef{Name: roles.MemberRole}}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AddMember(t.Context(), legacy); err == nil {
			t.Errorf("AddMember(%q) accepted", legacy)
		}
		if err := s.RemoveMember(t.Context(), legacy); err != nil {
			t.Fatalf("RemoveMember(%q) = %v", legacy, err)
		}
		for _, o := range []client.Object{&corev1.ServiceAccount{}, &rbacv1.RoleBinding{}} {
			if err := c.Get(t.Context(), client.ObjectKey{Namespace: "bp", Name: meta.Name}, o); !apierrors.IsNotFound(err) {
				t.Errorf("%q: %T after RemoveMember: %v", legacy, o, err)
			}
		}
	}
	for _, bad := range []string{"Ann", "a_b", "-a", strings.Repeat("a", 31)} {
		if err := s.RemoveMember(t.Context(), bad); err == nil || !strings.Contains(err.Error(), "lowercase") {
			t.Errorf("RemoveMember(%q) = %v, want the name rule", bad, err)
		}
	}
}

// TestAddMemberMakesAKey: a ServiceAccount and a binding to the member
// Role, both labelled with her name, and a file holding the token.
func TestAddMemberMakesAKey(t *testing.T) {
	s := memberStore(t)
	key, err := s.AddMember(t.Context(), "yuliya")
	if err != nil {
		t.Fatal(err)
	}
	if key.Name != "yuliya" || key.Username != roles.MemberUsername("bp", "yuliya") || key.Expires.IsZero() {
		t.Errorf("key = %q %q %v", key.Name, key.Username, key.Expires)
	}
	kc, err := clientcmd.Load(key.Kubeconfig)
	if err != nil {
		t.Fatal(err)
	}
	if kc.AuthInfos[kc.Contexts[kc.CurrentContext].AuthInfo].Token != "fake-token" {
		t.Error("the file holds no token")
	}
	c := s.Kube.Client
	sa := &corev1.ServiceAccount{}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "bp", Name: "tiny-member-yuliya"}, sa); err != nil {
		t.Fatal(err)
	}
	if sa.Labels[roles.MemberLabel] != "yuliya" {
		t.Errorf("service account labels %v", sa.Labels)
	}
	rb := &rbacv1.RoleBinding{}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "bp", Name: "tiny-member-yuliya"}, rb); err != nil {
		t.Fatal(err)
	}
	if rb.RoleRef.Kind != "Role" || rb.RoleRef.Name != roles.MemberRole || rb.Labels[roles.MemberLabel] != "yuliya" ||
		len(rb.Subjects) != 1 || rb.Subjects[0].Kind != "ServiceAccount" ||
		rb.Subjects[0].Name != "tiny-member-yuliya" || rb.Subjects[0].Namespace != "bp" {
		t.Errorf("binding = %+v", rb)
	}
	// Her key holds only where the member sandbox binds: a labelled namespace.
	ns := &corev1.Namespace{}
	if err := c.Get(t.Context(), client.ObjectKey{Name: "bp"}, ns); err != nil {
		t.Fatal(err)
	}
	if ns.Labels[settings.RuntimeLabel] != "true" {
		t.Errorf("namespace labels %v, want %s=true", ns.Labels, settings.RuntimeLabel)
	}

	if _, err := s.AddMember(t.Context(), "yuliya"); err == nil || err.Error() != "yuliya already has a key; take it back first" {
		t.Errorf("second key = %v", err)
	}

	if err := s.RemoveMember(t.Context(), "yuliya"); err != nil {
		t.Fatal(err)
	}
	for _, o := range []client.Object{&corev1.ServiceAccount{}, &rbacv1.RoleBinding{}} {
		if err := c.Get(t.Context(), client.ObjectKey{Namespace: "bp", Name: "tiny-member-yuliya"}, o); !apierrors.IsNotFound(err) {
			t.Errorf("%T after RemoveMember: %v", o, err)
		}
	}
}

// TestAddMemberNeedsTheSwitchboard: no key where tiny-settings is missing:
// the namespace can't be labelled for the member sandbox, so a key there
// would hold without it.
func TestAddMemberNeedsTheSwitchboard(t *testing.T) {
	s := memberStore(t)
	if err := s.Kube.Client.Delete(t.Context(),
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: settings.Name}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddMember(t.Context(), "yuliya"); err == nil || !strings.Contains(err.Error(), "tiny init") {
		t.Fatalf("AddMember without tiny-settings = %v, want a refusal naming tiny init", err)
	}
	err := s.Kube.Client.Get(t.Context(), client.ObjectKey{Namespace: "bp", Name: "tiny-member-yuliya"}, &corev1.ServiceAccount{})
	if !apierrors.IsNotFound(err) {
		t.Errorf("service account after a refused key: %v", err)
	}
}
