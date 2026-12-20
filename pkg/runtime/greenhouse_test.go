package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/tiny-systems/tiny/internal/kube"
	"github.com/tiny-systems/tiny/internal/sessions"
	"github.com/tiny-systems/tiny/internal/settings"
)

// greenhouse is a fresh API server with tiny installed in namespace bp,
// the way a person's greenhouse looks after tiny init: egress proxy on,
// the sign-in gateway on, and a stored key in tiny-agent-env.
type greenhouse struct {
	cfg   *rest.Config
	admin client.Client
	ns    string
}

func startGreenhouse(t *testing.T) *greenhouse {
	t.Helper()
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS not set; run via make test")
	}
	env := &envtest.Environment{}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Stop() })
	ctx := context.Background()
	if err := Init(ctx, cfg, "bp", Options{EgressProxy: true}); err != nil {
		t.Fatal(err)
	}
	k, err := kube.NewClientFromConfig(cfg, "bp")
	if err != nil {
		t.Fatal(err)
	}
	g := &greenhouse{cfg: cfg, admin: k.Client, ns: "bp"}
	// envtest runs no controller-manager, so nothing makes the default
	// ServiceAccount pods need.
	for _, o := range []client.Object{
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "default"}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "tiny-agent-env"},
			StringData: map[string]string{"EXAMPLE_KEY": "not-a-real-key"}},
	} {
		if err := g.admin.Create(ctx, o); err != nil && !apierrors.IsAlreadyExists(err) {
			t.Fatal(err)
		}
	}
	cm := &corev1.ConfigMap{}
	if err := g.admin.Get(ctx, client.ObjectKey{Namespace: "bp", Name: settings.Name}, cm); err != nil {
		t.Fatal(err)
	}
	cm.Data[settings.KeyModelGateway] = "oauth"
	if err := g.admin.Update(ctx, cm); err != nil {
		t.Fatal(err)
	}
	return g
}

// adminStore is the owner's store on the greenhouse.
func (g *greenhouse) adminStore(t *testing.T) *sessions.Store {
	t.Helper()
	k, err := kube.NewClientFromConfig(g.cfg, g.ns)
	if err != nil {
		t.Fatal(err)
	}
	return &sessions.Store{Kube: k}
}

// memberKey makes name a member's key as the owner would, writes it to a
// file and loads that file, as kubectl would.
func (g *greenhouse) memberKey(t *testing.T, name string) (path string, c client.Client, cs kubernetes.Interface) {
	t.Helper()
	key, err := g.adminStore(t).AddMember(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(t.TempDir(), name+".kubeconfig")
	if err := os.WriteFile(path, key.Kubeconfig, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := clientcmd.BuildConfigFromFlags("", path)
	if err != nil {
		t.Fatal(err)
	}
	k, err := kube.NewClientFromConfig(cfg, g.ns)
	if err != nil {
		t.Fatal(err)
	}
	cs, err = kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return path, k.Client, cs
}

// eventually retries try for up to 30 s until its error contains want:
// policies (and bindings) load a moment after they are written.
func eventually(t *testing.T, try func() error, want string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		err := try()
		if err != nil && strings.Contains(err.Error(), want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("got %v, want an error containing %q", err, want)
		}
		time.Sleep(300 * time.Millisecond)
	}
}
