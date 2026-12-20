package workload

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/tiny-systems/tiny/internal/roles"
	"github.com/tiny-systems/tiny/internal/settings"
)

// A member's helper holds no secret at all: no envFrom, no Secret volume
// (deploy key, published env secret), only the gateway's placeholder. The
// same helper owned by anyone else is built as before.
func TestMemberPodHoldsNoSecrets(t *testing.T) {
	proxy := corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: egressService},
		Spec:       corev1.ServiceSpec{ClusterIP: "10.96.0.77"},
	}
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: settings.Name},
		Data: map[string]string{"egressProxy": "true", settings.KeyModelGateway: settings.GatewayOAuth}}
	published := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "pub",
		Labels: map[string]string{"tinysystems.io/for-session": "s1"}}}
	c := clientfake.NewClientBuilder().WithScheme(workspaceScheme(t)).WithObjects(&proxy, cm, published).Build()
	build := func(owner string) corev1.PodSpec {
		t.Helper()
		s := testSession("u1")
		s.Spec.Owner = owner
		s.Annotations = map[string]string{"tinysystems.io/env-secret": "pub"}
		spec, _, err := buildPodSpec(context.Background(), c, Images{Agent: "a", Sidecar: "s"}, s, true)
		if err != nil {
			t.Fatal(err)
		}
		return spec
	}

	member := build(roles.MemberUsername("bp", "y"))
	for _, ctr := range append(append([]corev1.Container{}, member.InitContainers...), member.Containers...) {
		if len(ctr.EnvFrom) > 0 {
			t.Errorf("container %s has envFrom %v", ctr.Name, ctr.EnvFrom)
		}
		for _, m := range ctr.VolumeMounts {
			if m.Name == repoKeysVolume || m.Name == envSecretVolume {
				t.Errorf("container %s mounts %s", ctr.Name, m.Name)
			}
		}
	}
	for _, v := range member.Volumes {
		if v.Secret != nil || v.Name == envSecretVolume {
			t.Errorf("member pod has secret volume %s", v.Name)
		}
	}
	if member.AutomountServiceAccountToken == nil || *member.AutomountServiceAccountToken {
		t.Errorf("member pod mounts the service account token: %v", member.AutomountServiceAccountToken)
	}
	if v, _ := envOf(member.Containers[0], envBaseURL); v != "http://10.96.0.77:8080" {
		t.Errorf("ANTHROPIC_BASE_URL = %q", v)
	}

	owner := build("system:admin")
	if owner.AutomountServiceAccountToken != nil {
		t.Errorf("owner's helper lost its token: %v", *owner.AutomountServiceAccountToken)
	}
	hasEnv := false
	for _, e := range owner.Containers[0].EnvFrom {
		if e.SecretRef != nil && e.SecretRef.Name == AgentEnvSecret {
			hasEnv = true
		}
	}
	if !hasEnv {
		t.Errorf("owner's helper lost %s: %v", AgentEnvSecret, owner.Containers[0].EnvFrom)
	}
	hasKeys, hasPub := false, false
	for _, v := range owner.Volumes {
		hasKeys = hasKeys || v.Name == repoKeysVolume
		hasPub = hasPub || v.Name == envSecretVolume
	}
	if !hasKeys || !hasPub {
		t.Errorf("owner's helper volumes: repo-keys %v, env-secret %v", hasKeys, hasPub)
	}
}
