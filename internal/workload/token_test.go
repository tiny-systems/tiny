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

// tokenVolumes are the names of a pod's volumes that project a token
// for the API server (no audience: the API's own).
func tokenVolumes(spec corev1.PodSpec) map[string]bool {
	out := map[string]bool{}
	for _, v := range spec.Volumes {
		if v.Projected == nil {
			continue
		}
		for _, s := range v.Projected.Sources {
			if s.ServiceAccountToken != nil && s.ServiceAccountToken.Audience == "" {
				out[v.Name] = true
			}
		}
	}
	return out
}

func containerNamed(spec corev1.PodSpec, name string) *corev1.Container {
	for i := range spec.Containers {
		if spec.Containers[i].Name == name {
			return &spec.Containers[i]
		}
	}
	return nil
}

// checkNarrowed: the cluster mounts no token; tiny-mcp alone mounts the
// API token, read only, where client-go looks for it; no other container
// mounts it, and the agent reaches the API through the sidecar's relay.
func checkNarrowed(t *testing.T, who string, spec corev1.PodSpec) {
	t.Helper()
	if spec.AutomountServiceAccountToken == nil || *spec.AutomountServiceAccountToken {
		t.Errorf("%s: the cluster mounts the service account token (%v)", who, spec.AutomountServiceAccountToken)
	}
	tokens := tokenVolumes(spec)
	if len(tokens) != 1 || !tokens[APITokenVolume] {
		t.Fatalf("%s: API token volumes %v, want only %s", who, tokens, APITokenVolume)
	}
	checkTokenVolume(t, who, spec)
	checkTokenMounts(t, who, spec, tokens)
	agent := containerNamed(spec, agentContainer)
	if v, _ := envOf(*agent, KubeRelayEnv); v != KubeRelayURL {
		t.Errorf("%s: %s = %q", who, KubeRelayEnv, v)
	}
	ns := false
	for _, e := range agent.Env {
		ns = ns || (e.Name == "TINY_NAMESPACE" && e.ValueFrom != nil && e.ValueFrom.FieldRef != nil &&
			e.ValueFrom.FieldRef.FieldPath == "metadata.namespace")
	}
	if !ns {
		t.Errorf("%s: the agent isn't told its namespace", who)
	}
}

// The agent container holds no API token, an owner's helper or a
// member's: only the sidecar does. Under federation the agent still
// mounts its Anthropic identity token, which is no key to the cluster.
func TestAgentContainerHasNoToken(t *testing.T) {
	for _, owner := range []string{"system:admin", roles.MemberUsername("bp", "y"), ""} {
		spec, err := buildWith(t, "claude", nil)
		if owner != "" {
			s := testSession("u1")
			s.Spec.Owner = owner
			spec, err = buildFor(t, s, nil)
		}
		if err != nil {
			t.Fatal(err)
		}
		checkNarrowed(t, "owner "+owner, spec)
	}

	fed, err := buildWith(t, "claude", map[string]string{
		settings.KeyFederationRule: "fdrl_1", settings.KeyFederationOrganization: "org-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	checkNarrowed(t, "federation", fed)
	agent := containerNamed(fed, agentContainer)
	found := false
	for _, m := range agent.VolumeMounts {
		found = found || (m.Name == federationVolume && m.MountPath == federationTokenDir)
	}
	if !found {
		t.Error("federation: the agent lost its Anthropic identity token")
	}

	// A command session has no sidecar, and no token anywhere.
	cmd, err := buildWith(t, commandAgent, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tokenVolumes(cmd)) != 0 || containerNamed(cmd, sidecarContainer) != nil {
		t.Errorf("a command session got a token: %+v", cmd.Volumes)
	}
}

// NarrowToken turns a template built before it (the cluster's token in
// every container) into the narrowed shape, once.
func TestNarrowTokenIsIdempotent(t *testing.T) {
	spec, err := buildWith(t, "claude", nil)
	if err != nil {
		t.Fatal(err)
	}
	// As an older tiny built it.
	old := spec.DeepCopy()
	old.AutomountServiceAccountToken = nil
	old.Volumes = dropVolume(old.Volumes, APITokenVolume)
	for i := range old.Containers {
		c := &old.Containers[i]
		c.VolumeMounts = dropMount(c.VolumeMounts, APITokenVolume)
		c.Env = dropEnv(c.Env, KubeRelayEnv, "TINY_NAMESPACE")
	}
	if !NarrowToken(old) {
		t.Fatal("an old template must be narrowed")
	}
	checkNarrowed(t, "narrowed", *old)
	if NarrowToken(old) {
		t.Error("narrowing twice changed it again")
	}
	if NarrowToken(&spec) {
		t.Error("a template built narrowed changed")
	}
	// The command shape has no sidecar to give it to.
	cmd, _ := buildWith(t, commandAgent, nil)
	if NarrowToken(&cmd) {
		t.Error("a command session's pod changed")
	}
}

func dropVolume(vs []corev1.Volume, name string) []corev1.Volume {
	out := vs[:0]
	for _, v := range vs {
		if v.Name != name {
			out = append(out, v)
		}
	}
	return out
}

func dropMount(ms []corev1.VolumeMount, name string) []corev1.VolumeMount {
	var out []corev1.VolumeMount
	for _, m := range ms {
		if m.Name != name {
			out = append(out, m)
		}
	}
	return out
}

func dropEnv(es []corev1.EnvVar, names ...string) []corev1.EnvVar {
	var out []corev1.EnvVar
	for _, e := range es {
		drop := false
		for _, n := range names {
			drop = drop || e.Name == n
		}
		if !drop {
			out = append(out, e)
		}
	}
	return out
}

// checkTokenVolume: the token, CA and namespace, as the cluster's own.
func checkTokenVolume(t *testing.T, who string, spec corev1.PodSpec) {
	t.Helper()
	for _, v := range spec.Volumes {
		if v.Name != APITokenVolume {
			continue
		}
		var tok *corev1.ServiceAccountTokenProjection
		hasCA, hasNS := false, false
		for _, s := range v.Projected.Sources {
			switch {
			case s.ServiceAccountToken != nil:
				tok = s.ServiceAccountToken
			case s.ConfigMap != nil:
				hasCA = s.ConfigMap.Name == "kube-root-ca.crt" && len(s.ConfigMap.Items) == 1 && s.ConfigMap.Items[0].Path == "ca.crt"
			case s.DownwardAPI != nil:
				hasNS = len(s.DownwardAPI.Items) == 1 && s.DownwardAPI.Items[0].Path == "namespace"
			}
		}
		if tok == nil || tok.Path != "token" || tok.ExpirationSeconds == nil || *tok.ExpirationSeconds != 3607 || !hasCA || !hasNS {
			t.Errorf("%s: token volume %+v", who, v.Projected)
		}
	}
}

// checkTokenMounts: tiny-mcp alone mounts the API token, read only.
func checkTokenMounts(t *testing.T, who string, spec corev1.PodSpec, tokens map[string]bool) {
	t.Helper()
	for _, c := range append(append([]corev1.Container{}, spec.InitContainers...), spec.Containers...) {
		mounts := false
		for _, m := range c.VolumeMounts {
			if tokens[m.Name] || m.MountPath == serviceAccountDir {
				mounts = true
				if c.Name == sidecarContainer && (!m.ReadOnly || m.MountPath != serviceAccountDir || m.Name != APITokenVolume) {
					t.Errorf("%s: tiny-mcp mounts %+v", who, m)
				}
			}
		}
		if mounts != (c.Name == sidecarContainer) {
			t.Errorf("%s: container %s mounts the API token: %v", who, c.Name, mounts)
		}
	}
}

// Every client builds helpers with the sidecar tiny init recorded; a
// person's own override still wins.
func TestHelpersRunTheRecordedSidecar(t *testing.T) {
	for _, tc := range []struct {
		data map[string]string
		want string
	}{
		{nil, DefaultSidecarImage()},
		{map[string]string{settings.KeyHelperSidecar: "ghcr.io/tiny-systems/controller:0.2.1"}, "ghcr.io/tiny-systems/controller:0.2.1"},
		{map[string]string{settings.KeyHelperSidecar: "ghcr.io/tiny-systems/controller:0.2.1",
			"sidecarImage": "registry.local/controller:dev"}, "registry.local/controller:dev"},
	} {
		c := clientfake.NewClientBuilder().WithScheme(workspaceScheme(t)).WithObjects(
			&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: settings.Name}, Data: tc.data}).Build()
		if got := ResolveImages(context.Background(), c, "ns").Sidecar; got != tc.want {
			t.Errorf("%v: sidecar %q, want %q", tc.data, got, tc.want)
		}
	}
}
