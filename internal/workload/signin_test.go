package workload

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/tiny-systems/tiny/internal/settings"
)

// A sign-in pod holds nothing worth stealing and never reads as a
// session, but sits behind the same fence as one.
func TestSignInPodIsBareAndFenced(t *testing.T) {
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: settings.Name},
		Data: map[string]string{"egress": "true", "egressProxy": "true"}}
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: egressService},
		Spec: corev1.ServiceSpec{ClusterIP: "10.0.0.9"}}
	c := clientfake.NewClientBuilder().WithScheme(workspaceScheme(t)).WithObjects(cm, svc).Build()
	pod, err := SignInPod(context.Background(), c, "ns", "tiny-signin-gemini-abc", AgentGemini)
	if err != nil {
		t.Fatal(err)
	}
	if pod.Labels[appLabel] != sessionApp || pod.Labels[SignInLabel] != AgentGemini || pod.Labels[SessionLabel] != "" {
		t.Fatalf("labels %v", pod.Labels)
	}
	sp := pod.Spec
	if sp.AutomountServiceAccountToken == nil || *sp.AutomountServiceAccountToken || len(sp.Volumes) != 0 || sp.ActiveDeadlineSeconds == nil {
		t.Fatalf("not bare: %+v", sp)
	}
	ctr := sp.Containers[0]
	if len(ctr.EnvFrom) != 0 || *ctr.SecurityContext.RunAsUser != AgentUID || *ctr.SecurityContext.AllowPrivilegeEscalation {
		t.Fatalf("container %+v", ctr)
	}
	if v, _ := envValue(ctr.Env, "HTTPS_PROXY"); v != "http://10.0.0.9:3128" {
		t.Fatalf("HTTPS_PROXY = %q", v)
	}
	if sp.DNSPolicy != corev1.DNSNone || sp.DNSConfig.Nameservers[0] != "10.0.0.9" {
		t.Fatalf("dns %v %v", sp.DNSPolicy, sp.DNSConfig)
	}
}

func TestSignInPodWithoutAProxy(t *testing.T) {
	c := clientfake.NewClientBuilder().WithScheme(workspaceScheme(t)).Build()
	pod, err := SignInPod(context.Background(), c, "ns", "p", AgentCodex)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := envValue(pod.Spec.Containers[0].Env, "HTTPS_PROXY"); ok || pod.Spec.DNSConfig != nil {
		t.Fatal("no proxy configured, so none set")
	}
}
