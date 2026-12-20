package workload

import (
	"slices"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
)

/* A helper's key to the cluster lives in its tiny-mcp sidecar only. The
   agent container runs the model and whatever it decides to run, so a
   token there could read every helper's Session, whoever's it is: RBAC
   can't filter reads by owner. The sidecar holds a projected token,
   relays the few calls tiny-notify makes (internal/tools relay), and
   answers for this Session's owner only. */

const (
	// KubeRelayEnv tells tiny-notify in the agent container where the
	// sidecar relays its calls to the API server.
	KubeRelayEnv = "TINY_KUBE_RELAY"
	// KubeRelayURL is the sidecar's relay: the API server's paths under
	// /kube on the sidecar's own port.
	KubeRelayURL = "http://127.0.0.1:8080/kube"
	// APITokenVolume is the sidecar's projected API token.
	APITokenVolume = "tiny-api-token"
	// SidecarContainer is the helper pod's tiny-mcp sidecar.
	SidecarContainer = "tiny-mcp"

	sidecarContainer = SidecarContainer
	// serviceAccountDir is where client-go looks for a pod's token, CA
	// and namespace.
	serviceAccountDir = "/var/run/secrets/kubernetes.io/serviceaccount"
	// apiTokenTTL is the token's life, as the cluster's own mount has it.
	apiTokenTTL  = 3607
	envNamespace = "TINY_NAMESPACE"
	// tokenFile is the token's file in a projected volume.
	tokenFile = "token"
	// fieldNamespace is the pod's namespace, for the downward API.
	fieldNamespace = "metadata.namespace"
	caFile         = "ca.crt"
)

// apiTokenVolume is the token the cluster would mount, as a volume of
// tiny's: token, CA and namespace.
func apiTokenVolume() corev1.Volume {
	return corev1.Volume{
		Name: APITokenVolume,
		VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
			DefaultMode: ptr(int32(0o644)),
			Sources: []corev1.VolumeProjection{
				{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
					Path: tokenFile, ExpirationSeconds: ptr(int64(apiTokenTTL))}},
				{ConfigMap: &corev1.ConfigMapProjection{
					LocalObjectReference: corev1.LocalObjectReference{Name: "kube-root-ca.crt"},
					Items:                []corev1.KeyToPath{{Key: caFile, Path: caFile}}}},
				{DownwardAPI: &corev1.DownwardAPIProjection{Items: []corev1.DownwardAPIVolumeFile{{
					Path: "namespace", FieldRef: &corev1.ObjectFieldSelector{APIVersion: "v1", FieldPath: fieldNamespace}}}}},
			},
		}},
	}
}

// NarrowToken gives a helper pod's API token to its tiny-mcp sidecar
// alone: the cluster mounts none, tiny-mcp mounts tiny's own read only
// where client-go looks, no other container mounts it, and the agent is
// told to reach the API through the sidecar's relay. A pod without a
// sidecar (a command session's) is left as it is. Idempotent; reports
// whether anything changed.
func NarrowToken(pod *corev1.PodSpec) bool {
	si := slices.IndexFunc(pod.Containers, func(c corev1.Container) bool { return c.Name == sidecarContainer })
	if si < 0 {
		return false
	}
	before := pod.DeepCopy()
	pod.AutomountServiceAccountToken = ptr(false)

	want := apiTokenVolume()
	if i := slices.IndexFunc(pod.Volumes, func(v corev1.Volume) bool { return v.Name == APITokenVolume }); i >= 0 {
		pod.Volumes[i] = want
	} else {
		pod.Volumes = append(pod.Volumes, want)
	}

	notToken := func(m corev1.VolumeMount) bool { return m.Name == APITokenVolume || m.MountPath == serviceAccountDir }
	unmount := func(c *corev1.Container) {
		if slices.ContainsFunc(c.VolumeMounts, notToken) {
			c.VolumeMounts = slices.DeleteFunc(c.VolumeMounts, notToken)
		}
	}
	for i := range pod.InitContainers {
		unmount(&pod.InitContainers[i])
	}
	for i := range pod.Containers {
		if i != si {
			unmount(&pod.Containers[i])
		}
	}
	sc := &pod.Containers[si]
	mount := corev1.VolumeMount{Name: APITokenVolume, MountPath: serviceAccountDir, ReadOnly: true}
	if len(sc.VolumeMounts) != 1 || sc.VolumeMounts[0] != mount {
		sc.VolumeMounts = append(slices.DeleteFunc(sc.VolumeMounts, notToken), mount)
	}

	if ai := slices.IndexFunc(pod.Containers, func(c corev1.Container) bool { return c.Name == agentContainer }); ai >= 0 {
		a := &pod.Containers[ai]
		a.Env = setEnv(a.Env, corev1.EnvVar{Name: KubeRelayEnv, Value: KubeRelayURL})
		a.Env = setEnv(a.Env, corev1.EnvVar{Name: envNamespace, ValueFrom: &corev1.EnvVarSource{
			FieldRef: &corev1.ObjectFieldSelector{APIVersion: "v1", FieldPath: fieldNamespace}}})
	}
	return !equality.Semantic.DeepEqual(before, pod)
}

// setEnv puts e in env, replacing one of its name.
func setEnv(env []corev1.EnvVar, e corev1.EnvVar) []corev1.EnvVar {
	if i := slices.IndexFunc(env, func(x corev1.EnvVar) bool { return x.Name == e.Name }); i >= 0 {
		env[i] = e
		return env
	}
	return append(env, e)
}
