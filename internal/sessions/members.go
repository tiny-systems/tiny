package sessions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/tiny-systems/tiny/internal/roles"
)

// memberKeySeconds is how long a member's key lasts unless taken back:
// ten years. The API server may cap it; MemberKey.Expires says what it gave.
const memberKeySeconds int64 = 315360000

// MemberKey is a member's key: a kubeconfig file for one person, valid
// until Expires or until the owner takes it back.
type MemberKey struct {
	Name       string
	Username   string
	Kubeconfig []byte
	Expires    time.Time
}

// AddMember gives name a member's key: a ServiceAccount tiny-member-<name>
// bound to the tiny-member Role, and a long-lived token for it in a
// kubeconfig. Only someone who may create ServiceAccounts and bindings (the
// owner) can; a member's own key is refused by the API server.
func (s *Store) AddMember(ctx context.Context, name string) (MemberKey, error) {
	if err := roles.ValidMemberName(name); err != nil {
		return MemberKey{}, err
	}
	// The member sandbox binds to labelled namespaces only: a key is
	// never handed out where it wouldn't hold.
	if err := s.MarkGreenhouse(ctx); err != nil {
		return MemberKey{}, err
	}
	ns, c := s.Kube.Namespace, s.Kube.Client
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{
		Namespace: ns, Name: roles.MemberPrefix + name,
		Labels: map[string]string{roles.MemberLabel: name},
	}}
	if err := c.Create(ctx, sa); err != nil {
		if apierrors.IsAlreadyExists(err) {
			return MemberKey{}, fmt.Errorf("%s already has a key; take it back first", name)
		}
		return MemberKey{}, fmt.Errorf("make %s's key: %w", name, err)
	}
	// Half a key is no key: whatever fails from here takes the account
	// back with it.
	key, err := s.finishMemberKey(ctx, sa, name)
	if err != nil {
		_ = c.Delete(ctx, sa)
		return MemberKey{}, err
	}
	return key, nil
}

func (s *Store) finishMemberKey(ctx context.Context, sa *corev1.ServiceAccount, name string) (MemberKey, error) {
	ns, c := s.Kube.Namespace, s.Kube.Client
	rb := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: ns, Name: sa.Name,
			Labels: map[string]string{roles.MemberLabel: name},
		},
		RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: roles.MemberRole},
		Subjects: []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: sa.Name, Namespace: ns}},
	}
	// A binding left over from an earlier key (its account was deleted by
	// hand) is reused when it says the same thing.
	if err := c.Create(ctx, rb); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return MemberKey{}, fmt.Errorf("bind %s's key: %w", name, err)
		}
		old := &rbacv1.RoleBinding{}
		if err := c.Get(ctx, client.ObjectKey{Namespace: ns, Name: sa.Name}, old); err != nil {
			return MemberKey{}, fmt.Errorf("bind %s's key: %w", name, err)
		}
		if old.RoleRef != rb.RoleRef || len(old.Subjects) != 1 || old.Subjects[0] != rb.Subjects[0] {
			return MemberKey{}, fmt.Errorf("bind %s's key: a binding %s already exists and grants something else", name, sa.Name)
		}
	}
	tr := &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{
		ExpirationSeconds: ptr(memberKeySeconds),
	}}
	if err := c.SubResource("token").Create(ctx, sa, tr); err != nil {
		return MemberKey{}, fmt.Errorf("issue %s's key: %w", name, err)
	}
	if tr.Status.Token == "" {
		return MemberKey{}, fmt.Errorf("issue %s's key: the API server returned no token", name)
	}
	username := roles.MemberUsername(ns, name)
	raw, err := MemberKubeconfig(s.Kube.RESTConfig, ns, username, tr.Status.Token)
	if err != nil {
		return MemberKey{}, err
	}
	return MemberKey{Name: name, Username: username, Kubeconfig: raw, Expires: tr.Status.ExpirationTimestamp.Time}, nil
}

// RemoveMember takes name's key back: the binding and the ServiceAccount
// go, and with the account every token it was given stops working at once.
// Her helpers stay, owned by her.
func (s *Store) RemoveMember(ctx context.Context, name string) error {
	if err := roles.ValidExistingMemberName(name); err != nil {
		return err
	}
	ns, c := s.Kube.Namespace, s.Kube.Client
	meta := metav1.ObjectMeta{Namespace: ns, Name: roles.MemberPrefix + name}
	gone := 0
	// The account first: that is what kills the key.
	for _, o := range []client.Object{&corev1.ServiceAccount{ObjectMeta: meta}, &rbacv1.RoleBinding{ObjectMeta: meta}} {
		err := c.Delete(ctx, o)
		switch {
		case apierrors.IsNotFound(err):
			gone++
		case err != nil:
			return fmt.Errorf("take back %s's key: %w", name, err)
		}
	}
	if gone == 2 {
		return fmt.Errorf("no one named %s here", name)
	}
	return nil
}

// MemberKubeconfig writes a kubeconfig holding one cluster (server and CA
// as cfg has them), one user with token, and one current context
// <namespace>-<name> in namespace. username is the member's username (or
// her bare name).
func MemberKubeconfig(cfg *rest.Config, namespace, username, token string) ([]byte, error) {
	if cfg == nil || cfg.Host == "" {
		return nil, errors.New("no cluster address to put in the key")
	}
	name := username
	if n, ok := roles.MemberName(username); ok {
		name = n
	}
	ca := cfg.CAData
	if len(ca) == 0 && cfg.CAFile != "" {
		b, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, fmt.Errorf("read the cluster's CA: %w", err)
		}
		ca = b
	}
	ctxName := namespace + "-" + name
	kc := clientcmdapi.NewConfig()
	kc.Clusters[ctxName] = &clientcmdapi.Cluster{
		Server:                   cfg.Host,
		CertificateAuthorityData: ca,
		InsecureSkipTLSVerify:    cfg.Insecure,
		TLSServerName:            cfg.ServerName,
	}
	kc.AuthInfos[ctxName] = &clientcmdapi.AuthInfo{Token: token}
	kc.Contexts[ctxName] = &clientcmdapi.Context{Cluster: ctxName, AuthInfo: ctxName, Namespace: namespace}
	kc.CurrentContext = ctxName
	return clientcmd.Write(*kc)
}
