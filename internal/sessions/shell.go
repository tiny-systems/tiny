package sessions

import (
	"context"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/workload"
)

// EnsureShellPod makes sure an inspection pod for the session's workspace
// exists and is running, and returns its name. The pod is a plain shell on
// the same volume — for poking at what a session did (or left behind) with
// the agent's own toolset, without waking the agent. Callers exec into it;
// DeleteShellPod cleans up.
func (s *Store) EnsureShellPod(ctx context.Context, session string) (string, error) {
	return s.ensureShellPod(ctx, session, 0)
}

func (s *Store) ensureShellPod(ctx context.Context, session string, attempt int) (string, error) {
	se := &agentsv1.Session{}
	if err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: session}, se); err != nil {
		return "", err
	}
	name := session + "-shell"
	// The fence holds shells too: with the allow-list on, a shell reaches
	// the outside through the proxy like its helper, or not at all.
	route, err := workload.CurrentEgress(ctx, s.Kube.Client, s.Kube.Namespace)
	if err != nil {
		return "", err
	}
	want := shellPodFor(se, route)
	pod := &corev1.Pod{}
	err = s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: name}, pod)
	switch {
	case apierrors.IsNotFound(err):
		pod = want.DeepCopy()
		if err := s.Kube.Client.Create(ctx, pod); err != nil {
			return "", fmt.Errorf("create shell pod: %w", err)
		}
	case err != nil:
		return "", err
	case !shellPodIsOurs(pod, want, se):
		// A pod under the shell's name that this helper didn't make, or
		// not the way tiny makes it (someone else's, or an earlier
		// release's): never opened. Take it away and make the real one.
		if attempt >= 1 {
			return "", fmt.Errorf("%s isn't this helper's shell: retry in a moment", name)
		}
		if err := s.removeShellPod(ctx, pod); err != nil {
			return "", fmt.Errorf("%s isn't this helper's shell, and it couldn't be taken away: %w", name, err)
		}
		return s.ensureShellPod(ctx, session, attempt+1)
	}
	uid := pod.UID

	// Wait until it can take an exec.
	for {
		if err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: name}, pod); err == nil {
			if pod.UID != uid || !shellPodIsOurs(pod, want, se) {
				return "", fmt.Errorf("%s was replaced while it started: retry in a moment", name)
			}
			switch pod.Status.Phase {
			case corev1.PodRunning:
				return name, nil
			case corev1.PodFailed, corev1.PodSucceeded:
				// A leftover finished shell pod: replace it.
				// One replacement attempt; a second corpse means something
				// is actually wrong and recursing forever would hide it.
				if attempt >= 1 {
					return "", fmt.Errorf("shell pod %s keeps dying (phase %s) — check the image and the workspace PVC", name, pod.Status.Phase)
				}
				if err := s.removeShellPod(ctx, pod); err != nil {
					return "", err
				}
				return s.ensureShellPod(ctx, session, attempt+1)
			}
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("timed out waiting for shell pod %s", name)
		case <-time.After(time.Second):
		}
	}
}

// removeShellPod deletes a shell pod and waits until it is gone.
func (s *Store) removeShellPod(ctx context.Context, pod *corev1.Pod) error {
	if err := s.Kube.Client.Delete(ctx, pod, client.Preconditions{UID: &pod.UID}); err != nil &&
		!apierrors.IsNotFound(err) {
		return err
	}
	for {
		err := s.Kube.Client.Get(ctx, client.ObjectKeyFromObject(pod), &corev1.Pod{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for %s to go: %w", pod.Name, ctx.Err())
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// shellPodFor is the shell pod tiny makes for a helper, on the
// namespace's internet route as it is now. tiny-member-workload and
// tiny-member-own hold a member's shell to this shape: keep them in step.
func shellPodFor(se *agentsv1.Session, route workload.EgressRoute) *corev1.Pod {
	session := se.Name
	image := se.Spec.Image
	if image == "" {
		// Match the runtime's default so the shell has the agent's tools.
		image = workload.DefaultAgentImage()
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      session + "-shell",
			Namespace: se.Namespace,
			Labels:    map[string]string{appLabelKey: "tiny-shell", workload.SessionLabel: session},
			// The session owns the shell pod: deleting the session sweeps it.
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: agentsv1.GroupVersion.String(),
				Kind:       kindSession,
				Name:       se.Name,
				UID:        se.UID,
				Controller: ptr(true),
			}},
		},
		Spec: corev1.PodSpec{
			RestartPolicy: corev1.RestartPolicyNever,
			// Whoever opens it gets a plain shell on the workspace, no
			// more: no service account token, the helper's own sandbox,
			// and the restricted container hardening.
			AutomountServiceAccountToken: ptr(false),
			RuntimeClassName:             runtimeClassOf(se),
			SecurityContext: &corev1.PodSecurityContext{
				FSGroup:        ptr(workload.AgentUID),
				SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			Volumes: []corev1.Volume{{
				Name: "workspace",
				VolumeSource: corev1.VolumeSource{
					PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: session + "-workspace"},
				},
			}},
			Containers: []corev1.Container{{
				Name:       ShellContainer,
				Image:      image,
				Command:    []string{"sh", "-c", "sleep 43200"}, // half a day, then it reaps itself
				WorkingDir: "/workspace",
				SecurityContext: &corev1.SecurityContext{
					RunAsUser:                ptr(workload.AgentUID),
					RunAsNonRoot:             ptr(true),
					AllowPrivilegeEscalation: ptr(false),
					Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
				},
				VolumeMounts: []corev1.VolumeMount{{Name: "workspace", MountPath: "/workspace"}},
			}},
		},
	}
	workload.ShellEgress(route, se.Namespace, &pod.Spec)
	return pod
}

// shellPodIsOurs reports whether a pod found under the shell's name is the
// one tiny makes for this helper: controlled by this very Session, not on
// its way out, and its whole spec what shellPodFor gives once the fields
// the API server, admission and the scheduler fill in are set aside.
// Anything else, known or not, means it isn't ours.
func shellPodIsOurs(got, want *corev1.Pod, se *agentsv1.Session) bool {
	owner := metav1.GetControllerOf(got)
	if owner == nil || owner.UID != se.UID || got.DeletionTimestamp != nil || len(got.OwnerReferences) != 1 {
		return false
	}
	for k := range got.Annotations {
		if strings.Contains(k, "apparmor") || strings.Contains(k, "seccomp") {
			return false
		}
	}
	return equality.Semantic.DeepEqual(got.Labels, want.Labels) &&
		equality.Semantic.DeepEqual(normalShellSpec(got.Spec), normalShellSpec(want.Spec))
}

// normalShellSpec sets aside what the cluster fills into a pod tiny didn't
// write: the API server's defaults, and what only says where and when the
// pod runs and how much it may use. Placement -- the node, the selector
// and tolerations a RuntimeClass schedules with (GKE Sandbox's gvisor
// does), affinity, spread, priority -- and the resources a LimitRange
// gives a container that names none. None of it runs anything or reaches
// anything, and a pod under this shell's name can only be made by whoever
// may start its helper (tiny-member-workload's prefix rule). What runs
// code or changes reach -- image, command, hooks, probes, volumes, the
// account, security context, host namespaces, shared processes, DNS --
// is still compared whole.
func normalShellSpec(in corev1.PodSpec) corev1.PodSpec {
	sp := *in.DeepCopy()
	sp.NodeName, sp.Overhead = "", nil
	sp.NodeSelector, sp.Tolerations, sp.Affinity = nil, nil, nil
	sp.TopologySpreadConstraints, sp.SchedulingGates = nil, nil
	sp.Priority, sp.PriorityClassName, sp.PreemptionPolicy = nil, "", nil
	sp.Resources = nil
	if sp.SchedulerName == corev1.DefaultSchedulerName {
		sp.SchedulerName = ""
	}
	if sp.DNSPolicy == corev1.DNSClusterFirst {
		sp.DNSPolicy = ""
	}
	if sp.TerminationGracePeriodSeconds != nil && *sp.TerminationGracePeriodSeconds == corev1.DefaultTerminationGracePeriodSeconds {
		sp.TerminationGracePeriodSeconds = nil
	}
	if sp.EnableServiceLinks != nil && *sp.EnableServiceLinks {
		sp.EnableServiceLinks = nil
	}
	if sp.ServiceAccountName == defaultServiceAccount {
		sp.ServiceAccountName = ""
	}
	if sp.DeprecatedServiceAccount == defaultServiceAccount {
		sp.DeprecatedServiceAccount = ""
	}
	for i := range sp.Containers {
		c := &sp.Containers[i]
		if c.TerminationMessagePath == corev1.TerminationMessagePathDefault {
			c.TerminationMessagePath = ""
		}
		if c.TerminationMessagePolicy == corev1.TerminationMessageReadFile {
			c.TerminationMessagePolicy = ""
		}
		// Which pull policy a tag gets is the API server's guess, and
		// changes nothing about what runs.
		c.ImagePullPolicy = ""
		// tiny sets no resources on the shell: what is there is a
		// LimitRange's default, a bound, not a behaviour.
		c.Resources, c.ResizePolicy = corev1.ResourceRequirements{}, nil
	}
	return sp
}

// DeleteShellPod removes the inspection pod, if any.
func (s *Store) DeleteShellPod(ctx context.Context, session string) error {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: s.Kube.Namespace, Name: session + "-shell"}}
	err := s.Kube.Client.Delete(ctx, pod)
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func ptr[T any](v T) *T { return &v }

// defaultServiceAccount is what the API server fills in for a pod that
// names no service account.
const defaultServiceAccount = "default"

// runtimeClassOf is the session's sandboxed runtime, nil for the node's own.
func runtimeClassOf(se *agentsv1.Session) *string {
	if se.Spec.RuntimeClassName == "" {
		return nil
	}
	return ptr(se.Spec.RuntimeClassName)
}
