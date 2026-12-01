package sessions

import (
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/kube"
)

// Changing a running session's MCP servers rewrites its spec and the
// agent's env, leaving other env alone; a URL server gets a fixed sign-in
// port.
func TestSetMCPServers(t *testing.T) {
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, appsv1.AddToScheme, agentsv1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	se := &agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: "s"}}
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: "s-agent"},
		Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Name: agentContainer, Env: []corev1.EnvVar{{Name: "KEEP", Value: "1"}, {Name: "TINY_MCP_CONFIG", Value: "old"}},
		}}}}}}
	fc := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(se, dep).Build()
	s := &Store{Kube: &kube.Client{Client: fc, Namespace: "agents"}}
	list := []agentsv1.MCPServer{{Name: "higgsfield", URL: "https://mcp.example.com/mcp"}}
	if err := s.SetMCPServers(t.Context(), "s", list); err != nil {
		t.Fatal(err)
	}
	got, _ := s.session(t.Context(), "s")
	if len(got.Spec.MCPServers) != 1 {
		t.Fatalf("spec = %+v", got.Spec.MCPServers)
	}
	var d appsv1.Deployment
	_ = fc.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "s-agent"}, &d)
	env := map[string]string{}
	n := 0
	for _, e := range d.Spec.Template.Spec.Containers[0].Env {
		env[e.Name] = e.Value
		if e.Name == "TINY_MCP_CONFIG" {
			n++
		}
	}
	if env["KEEP"] != "1" || n != 1 || !strings.Contains(env["TINY_MCP_CONFIG"], `"callbackPort":47101`) ||
		!strings.Contains(env["TINY_MCP_CONFIG"], "mcp.example.com") {
		t.Fatalf("env = %v", env)
	}
}
