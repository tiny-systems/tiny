package sessions

import (
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/kube"
)

func resizeStore(t *testing.T) (*Store, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, agentsv1.AddToScheme, appsv1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	se := session("root", "Running", time.Hour, time.Now())
	se.Namespace = "agents"
	one := int32(1)
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: "root-agent"},
		Spec: appsv1.DeploymentSpec{Replicas: &one, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: agentContainer}, {Name: "controller"}},
		}}},
	}
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "box"},
		Status: corev1.NodeStatus{Allocatable: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("8"),
			corev1.ResourceMemory: resource.MustParse("16Gi"),
		}},
	}
	fc := clientfake.NewClientBuilder().WithScheme(scheme).WithObjects(&se, dep, node).Build()
	return &Store{Kube: &kube.Client{Client: fc, Namespace: "agents"}}, fc
}

func TestResizeChangesTheSessionAndItsAgent(t *testing.T) {
	s, fc := resizeStore(t)
	if err := s.Resize(t.Context(), "root", "4", "8Gi"); err != nil {
		t.Fatal(err)
	}
	var se agentsv1.Session
	_ = fc.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "root"}, &se)
	if se.Spec.Resources == nil || se.Spec.Resources.CPU != "4" || se.Spec.Resources.Memory != "8Gi" {
		t.Fatalf("session resources = %+v", se.Spec.Resources)
	}
	var d appsv1.Deployment
	_ = fc.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "root-agent"}, &d)
	agent := d.Spec.Template.Spec.Containers[0].Resources
	if agent.Requests.Cpu().String() != "4" || agent.Limits.Memory().String() != "8Gi" {
		t.Fatalf("agent resources = %+v", agent)
	}
	if other := d.Spec.Template.Spec.Containers[1].Resources; len(other.Requests) != 0 {
		t.Fatalf("the controller container was resized too: %+v", other)
	}

	// Back to no size: nothing asked.
	if err := s.Resize(t.Context(), "root", "", ""); err != nil {
		t.Fatal(err)
	}
	_ = fc.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "root"}, &se)
	_ = fc.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "root-agent"}, &d)
	if se.Spec.Resources != nil || len(d.Spec.Template.Spec.Containers[0].Resources.Requests) != 0 {
		t.Fatalf("after clearing: session %+v, agent %+v", se.Spec.Resources, d.Spec.Template.Spec.Containers[0].Resources)
	}
}

func TestResizeRefusesMoreThanAnyMachineHas(t *testing.T) {
	s, fc := resizeStore(t)
	for _, c := range []struct{ cpu, mem, says string }{
		{"16", "", "biggest has 8"},
		{"", "32Gi", "biggest has 16.0 GB"},
		{"lots", "", "isn't a size"},
	} {
		err := s.Resize(t.Context(), "root", c.cpu, c.mem)
		if err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("Resize(%q, %q) = %v, want it to say %q", c.cpu, c.mem, err, c.says)
		}
	}
	var se agentsv1.Session
	_ = fc.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "root"}, &se)
	if se.Spec.Resources != nil {
		t.Fatalf("a refused resize changed the session: %+v", se.Spec.Resources)
	}
}

func TestRestartReplacesThePodAndResumes(t *testing.T) {
	s, fc := resizeStore(t)
	if err := s.Pause(t.Context(), "root"); err != nil {
		t.Fatal(err)
	}
	if err := s.Restart(t.Context(), "root"); err != nil {
		t.Fatal(err)
	}
	var d appsv1.Deployment
	_ = fc.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "root-agent"}, &d)
	if d.Spec.Template.Annotations[RestartedAtAnnotation] == "" {
		t.Fatal("the pod template wasn't changed, so no new pod")
	}
	if *d.Spec.Replicas != 1 {
		t.Fatalf("replicas = %d, want 1", *d.Spec.Replicas)
	}
	var se agentsv1.Session
	_ = fc.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "root"}, &se)
	if se.Annotations[PausedAnnotation] == trueWord {
		t.Fatal("still marked paused")
	}
}
