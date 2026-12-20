/*
Package workload builds what a Session runs as — WITHOUT a standing
manager. A session is a Deployment (replicas=1): Kubernetes' own
controllers resurrect its pod after kills, evictions and node deaths,
which is the resume story with zero tiny processes running. The PVC and
Deployment are ownerRef'd to the Session CR, so deleting a session sweeps
everything by plain garbage collection.

Whoever CREATES a session materialises its workload with their own
credentials: the CLI on tiny new, the runner job on tiny deliver
--ensure. An idle namespace runs nothing at all.
*/
package workload

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strconv"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/roles"
	"github.com/tiny-systems/tiny/internal/settings"
)

const (
	defaultAgentRepo   = "ghcr.io/tiny-systems/agent"
	defaultSidecarRepo = "ghcr.io/tiny-systems/controller"
	defaultWebRepo     = "ghcr.io/tiny-systems/web"

	// AgentEnvSecret is the by-convention credentials secret every agent
	// container loads (agent tokens, store creds). Written by tiny setup.
	AgentEnvSecret = "tiny-agent-env"
	// RepoKeysSecret holds the deploy key tiny setup mints.
	RepoKeysSecret = "tiny-repo-keys"
	// AgentUID is the fixed non-root uid agent and shell pods run as.
	AgentUID int64 = 61000

	tinyVolume      = "tiny"
	workspaceVolume = "workspace"
	workspaceMount  = "/workspace"
	agentContainer  = "agent"
	appLabel        = "app"
	// HandoffAnnotation marks a session whose first workspace and
	// transcript arrive from a laptop after the pod starts; the entrypoint
	// waits for them instead of starting the agent fresh.
	HandoffAnnotation = "tinysystems.io/handoff"
	// SessionLabel marks a session's pods and questions — the one label
	// every selector in the system uses.
	SessionLabel = "tinysystems.io/session"
	// ChannelLabel on a Session names its home channel; none means a
	// direct helper.
	ChannelLabel = "tinysystems.io/channel"
)

// Images the workload runs; resolved from tiny-settings overrides
// (agentImage / sidecarImage keys) over the ghcr defaults.
type Images struct {
	Agent   string
	Sidecar string
	Web     string
}

// DefaultImageTag pins the ghcr default images to the CLI's own release.
// A released binary pulls the images built from the same tag; a dev build
// ("dev", commit stamps) follows main. Set once at startup from the CLI's
// version stamp.
var DefaultImageTag = "main"

const (
	tagLatest  = "latest"
	branchMain = "main"
)

// PullPolicyFor picks a pull policy from the tag's mutability.
//
// Kubernetes only defaults to Always for ":latest", so a moving tag like
// ":main" or ":dev-<sha>" is cached on the node and never refreshed: a
// runner installed once keeps running whatever binary it first pulled,
// however many releases later. Version tags are immutable and worth
// caching.
func PullPolicyFor(image string) corev1.PullPolicy {
	// The colon is a tag separator only when no slash follows it: a
	// registry with a port (10.43.0.5:5000/library/golang:1.26) must not
	// have its port read as a tag.
	tag := tagLatest // an image with no tag is :latest
	if i := strings.LastIndexByte(image, ':'); i >= 0 && !strings.Contains(image[i:], "/") {
		tag = image[i+1:]
	}
	switch {
	case tag == tagLatest, tag == branchMain, tag == "master", tag == "edge":
		return corev1.PullAlways
	case strings.HasPrefix(tag, "dev-"), strings.HasPrefix(tag, "pr-"):
		return corev1.PullAlways
	default:
		return corev1.PullIfNotPresent
	}
}

// SetDefaultImageTag adopts the CLI's version as the image tag when it is a
// release, with or without the leading v — the ldflags stamp is "0.8.0"
// while a git tag reads "v0.8.0". Either way we pin to the form the
// published image actually carries: docker's semver metadata tags it
// WITHOUT the v ("0.8.0"). Dev/dirty stamps keep :main.
func SetDefaultImageTag(version string) {
	v := strings.TrimPrefix(version, "v")
	if regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(v) {
		DefaultImageTag = v
	}
}

// InitImage is the session pod's init container: it prepares the
// workspace before the agent starts.
const InitImage = "busybox:1.36"

// DefaultAgentImage is the agent image a session gets when nothing
// overrides it.
func DefaultAgentImage() string { return defaultAgentRepo + ":" + DefaultImageTag }

// DefaultSidecarImage is the tiny-mcp sidecar's default image.
func DefaultSidecarImage() string { return defaultSidecarRepo + ":" + DefaultImageTag }

// DefaultWebImage is the read-only fleet page's default image.
func DefaultWebImage() string { return defaultWebRepo + ":" + DefaultImageTag }

// ResolveImages reads per-namespace overrides — the dev loop's home.
// A failed read keeps the defaults.
func ResolveImages(ctx context.Context, c client.Client, ns string) Images {
	img, _ := resolveImages(ctx, c, ns)
	return img
}

// resolveImages is ResolveImages that also reports a read failure other
// than NotFound (a missing ConfigMap just means no overrides).
func resolveImages(ctx context.Context, c client.Client, ns string) (Images, error) {
	img := Images{Agent: DefaultAgentImage(), Sidecar: DefaultSidecarImage(), Web: DefaultWebImage()}
	cm := &corev1.ConfigMap{}
	err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: settings.Name}, cm)
	if err != nil && !apierrors.IsNotFound(err) {
		return img, fmt.Errorf("read configmap %s/%s: %w", ns, settings.Name, err)
	}
	if err == nil {
		if v := cm.Data["agentImage"]; v != "" {
			img.Agent = v
		}
		// The release tiny init recorded, then a person's override.
		if v := cm.Data[settings.KeyHelperSidecar]; v != "" {
			img.Sidecar = v
		}
		if v := cm.Data["sidecarImage"]; v != "" {
			img.Sidecar = v
		}
		if v := cm.Data["webImage"]; v != "" {
			img.Web = v
		}
	}
	return img, nil
}

func workspaceName(s *agentsv1.Session) string { return s.Name + "-workspace" }

// DeploymentName is the session's workload name.
func DeploymentName(s *agentsv1.Session) string { return s.Name + "-agent" }

func ptr[T any](v T) *T { return &v }

// Ensure materialises PVC + Deployment for the session, both owned by it.
// A failed read of the settings ConfigMap or an add-on Service is
// tolerated: the pod is built without what that read would have added.
func Ensure(ctx context.Context, c client.Client, s *agentsv1.Session) error {
	return ensure(ctx, c, s, false, false)
}

// EnsureStrict is Ensure for callers outside the cluster operator's
// trusted path (pkg/session). A read of the settings ConfigMap or the
// egress/registry Service that fails for any reason other than NotFound
// (typically Forbidden) is returned instead of producing a pod without its
// proxy settings, which the namespace's NetworkPolicy would then cut off.
// NotFound still means the add-on is not installed and succeeds.
func EnsureStrict(ctx context.Context, c client.Client, s *agentsv1.Session) error {
	return ensure(ctx, c, s, true, false)
}

// EnsureNew is Ensure for a Session this caller has just created: its
// workspace and Deployment can't exist yet, so any that do were made by
// someone else (a member's key racing the greenhouse's own checks, which
// learn of a new Session a moment late) and are never used.
func EnsureNew(ctx context.Context, c client.Client, s *agentsv1.Session, strict bool) error {
	return ensure(ctx, c, s, strict, true)
}

// ErrNameTaken is a name asked for a new helper whose Deployment or
// workspace is already there: whoever's they are, a new helper of that
// name would find them and refuse, or take them away.
var ErrNameTaken = errors.New("is already in use here: pick another name, or retry once an earlier helper of that name is gone")

// NameTaken refuses, before a Session of that name is made, a name whose
// <name>-agent or <name>-workspace already exists. A generated name
// (empty here) can't be checked ahead and isn't. When a Session of that
// name already exists it says nothing: the create that follows gets the
// API's AlreadyExists, as callers have always been told.
func NameTaken(ctx context.Context, c client.Client, namespace, name string) error {
	if name == "" {
		return nil
	}
	err := c.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, &agentsv1.Session{})
	switch {
	case err == nil:
		return nil
	case !apierrors.IsNotFound(err):
		return err
	}
	for _, o := range []client.Object{
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name + "-agent"}},
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name + "-workspace"}},
	} {
		err := c.Get(ctx, client.ObjectKeyFromObject(o), o)
		switch {
		case err == nil:
			return fmt.Errorf("%s: %s %s %w", name, kindOf(o), o.GetName(), ErrNameTaken)
		case !apierrors.IsNotFound(err):
			return err
		}
	}
	return nil
}

// ErrNotThisHelpers is a workspace or Deployment under a helper's name
// that the helper didn't make.
var ErrNotThisHelpers = errors.New("isn't this helper's: retry in a moment or pick another name")

func ensure(ctx context.Context, c client.Client, s *agentsv1.Session, strict, fresh bool) error {
	// The Deployment first: a squatter's pod must never get to bind the
	// workspace this call is about to make.
	dep := &appsv1.Deployment{}
	err := c.Get(ctx, types.NamespacedName{Namespace: s.Namespace, Name: DeploymentName(s)}, dep)
	switch {
	case err == nil:
		// Found is ours only when this Session controls it: one made ahead
		// of the Session under its name (or left by an earlier one) is
		// never adopted, and on a fresh Session nothing is.
		if owner := metav1.GetControllerOf(dep); fresh || owner == nil || owner.UID != s.UID {
			if fresh {
				removeSquatter(ctx, c, s, dep)
			}
			return fmt.Errorf("%s %w", DeploymentName(s), ErrNotThisHelpers)
		}
	case !apierrors.IsNotFound(err):
		return err
	}
	if err := ensureWorkspace(ctx, c, s, fresh); err != nil {
		return fmt.Errorf("workspace: %w", err)
	}
	if err == nil {
		return nil
	}
	// Every way a session comes to exist (tiny new, pkg/session, an
	// action, kubectl) ends here, so the namespace sandbox is applied here
	// too: a Session created without a runtime gets the default in its pod.
	if err := ApplyDefaultRuntimeClass(ctx, c, s); err != nil {
		return err
	}
	if err := checkRuntimeClass(ctx, c, s); err != nil {
		return err
	}
	images, imgErr := resolveImages(ctx, c, s.Namespace)
	if strict && imgErr != nil {
		return imgErr
	}
	podSpec, labels, err := buildPodSpec(ctx, c, images, s, strict)
	if err != nil {
		return err
	}
	one := int32(1)
	dep = &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      DeploymentName(s),
			Namespace: s.Namespace,
			Labels:    labels,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &one,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{SessionLabel: s.Name}},
			// The workspace is RWO: replacement must not overlap the corpse.
			Strategy: appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec:       podSpec,
			},
		},
	}
	if err := controllerutil.SetControllerReference(s, dep, c.Scheme()); err != nil {
		return err
	}
	if err := createOrRefuse(ctx, c, s, dep, fresh); err != nil {
		return fmt.Errorf("create deployment: %w", err)
	}
	return nil
}

// removeSquatter deletes what a just-made Session found under its name,
// exactly that object (its uid), so nothing foreign outlives the refusal
// -- but only a provable squatter: one made as part of a helper of this
// name (provableSquatter). Anything else under the name (the owner's own
// older Deployment or workspace, say) is left alone and only refused.
// Best effort: the refusal stands either way.
func removeSquatter(ctx context.Context, c client.Client, s *agentsv1.Session, o client.Object) {
	if !provableSquatter(o, s) {
		log.Printf("tiny: %s %s/%s is under new helper %s's name but isn't a helper's part: left alone",
			kindOf(o), o.GetNamespace(), o.GetName(), s.Name)
		return
	}
	uid := o.GetUID()
	if err := c.Delete(ctx, o, client.Preconditions{UID: &uid}); err != nil {
		return
	}
	owner := metav1.GetControllerOf(o)
	log.Printf("tiny: removed %s %s/%s (uid %s, made for Session %s uid %s) found under new helper %s's name",
		kindOf(o), o.GetNamespace(), o.GetName(), uid, owner.Name, owner.UID, s.Name)
}

// provableSquatter: o is controlled by a Session of this helper's name
// (so it was made as a part of one, by the greenhouse's rules only
// by whoever may start that helper), and, for a Deployment, its pods
// carry tiny's labels for that helper. A claim with no such owner -- a
// disk someone made or kept by hand -- is never one.
func provableSquatter(o client.Object, s *agentsv1.Session) bool {
	owner := metav1.GetControllerOf(o)
	if owner == nil || owner.Kind != "Session" || owner.Name != s.Name {
		return false
	}
	if gv, err := schema.ParseGroupVersion(owner.APIVersion); err != nil || gv.Group != agentsv1.GroupVersion.Group {
		return false
	}
	if dep, ok := o.(*appsv1.Deployment); ok {
		l := dep.Spec.Template.Labels
		return l[SessionLabel] == s.Name && l[appLabel] == sessionApp
	}
	return true
}

func kindOf(o client.Object) string {
	switch o.(type) {
	case *appsv1.Deployment:
		return "Deployment"
	case *corev1.PersistentVolumeClaim:
		return "PersistentVolumeClaim"
	default:
		return fmt.Sprintf("%T", o)
	}
}

// createOrRefuse creates o; when something took its name in the meantime
// (on a just-made Session, nothing may have), that is removed and refused.
func createOrRefuse(ctx context.Context, c client.Client, s *agentsv1.Session, o client.Object, fresh bool) error {
	err := c.Create(ctx, o)
	if !apierrors.IsAlreadyExists(err) || !fresh {
		return err
	}
	found, ok := o.DeepCopyObject().(client.Object)
	if ok && c.Get(ctx, client.ObjectKeyFromObject(o), found) == nil {
		removeSquatter(ctx, c, s, found)
	}
	return fmt.Errorf("%s %w", o.GetName(), ErrNotThisHelpers)
}

func ensureWorkspace(ctx context.Context, c client.Client, s *agentsv1.Session, fresh bool) error {
	pvc := &corev1.PersistentVolumeClaim{}
	err := c.Get(ctx, types.NamespacedName{Namespace: s.Namespace, Name: workspaceName(s)}, pvc)
	if err == nil {
		if fresh {
			removeSquatter(ctx, c, s, pvc)
			return fmt.Errorf("%s %w", workspaceName(s), ErrNotThisHelpers)
		}
		// Found is not the same as ours. A claim mid-deletion, or one still
		// owned by an earlier session of the same name, is about to be swept
		// by GC — adopt it and the pod parks Pending on a claim that never
		// comes back. Fail loud instead; a retry moments later starts clean.
		if pvc.DeletionTimestamp != nil {
			return fmt.Errorf("workspace %s from an earlier session is still being deleted — retry in a moment or pick another name", workspaceName(s))
		}
		if owner := metav1.GetControllerOf(pvc); owner == nil || owner.UID != s.UID {
			return fmt.Errorf("workspace %s still belongs to an earlier session with this name — retry in a moment or pick another name", workspaceName(s))
		}
		return nil
	}
	if !apierrors.IsNotFound(err) {
		return err
	}
	size := s.Spec.WorkspaceSize
	if size == "" {
		size = "2Gi"
	}
	qty, err := resource.ParseQuantity(size)
	if err != nil {
		return fmt.Errorf("workspaceSize %q: %w", size, err)
	}
	pvc = &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: workspaceName(s), Namespace: s.Namespace},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: qty},
			},
		},
	}
	if err := controllerutil.SetControllerReference(s, pvc, c.Scheme()); err != nil {
		return err
	}
	return createOrRefuse(ctx, c, s, pvc, fresh)
}

func buildPodSpec(ctx context.Context, c client.Client, images Images, s *agentsv1.Session, strict bool) (corev1.PodSpec, map[string]string, error) {
	agentImage := s.Spec.Image
	if agentImage == "" {
		agentImage = images.Agent
	}
	// The namespace cache, when on, gets between the USER's toolchain image
	// and Docker Hub. Only spec.image is rewritten: the operator's own
	// agent/sidecar/init images were chosen with their registries and pull
	// policies in mind (a local :dev image sent through the cache would ask
	// Docker Hub for a repository that exists on one laptop).
	initImage := InitImage
	registryEnv := ""
	proxyEnv := ""
	proxyIP := ""
	cfg, cfgErr := settings.Load(ctx, c, s.Namespace)
	if strict && cfgErr != nil {
		return corev1.PodSpec{}, nil, fmt.Errorf("read configmap %s/%s: %w", s.Namespace, settings.Name, cfgErr)
	}
	if cfgErr == nil && cfg.EgressProxy {
		// An ADDRESS, not a name: with the proxy resolving on the session's
		// behalf, the session itself needs no DNS for anything outside.
		ip, err := serviceIP(ctx, c, s.Namespace, egressService)
		if strict && err != nil {
			return corev1.PodSpec{}, nil, err
		}
		if proxyIP = ip; proxyIP != "" {
			proxyEnv = fmt.Sprintf("http://%s:%d", proxyIP, 3128)
		}
	}
	if cfgErr == nil && cfg.Zot {
		ip, err := serviceIP(ctx, c, s.Namespace, "tiny-zot")
		if strict && err != nil {
			return corev1.PodSpec{}, nil, err
		}
		if ip != "" {
			// Agents learn the namespace registry's address from env — it
			// is a push target too (built images), not just a cache.
			registryEnv = fmt.Sprintf("%s:%d", ip, 5000)
			if s.Spec.Image != "" {
				agentImage = rewriteThroughCache(agentImage, ip)
			}
		}
	}

	workspace := corev1.VolumeMount{Name: workspaceVolume, MountPath: workspaceMount}
	tinyHome := corev1.VolumeMount{Name: tinyVolume, MountPath: "/tiny"}
	command := s.Spec.Agent == commandAgent
	// A member's helper holds no secret at all: its model credential stays
	// in the gateway (or is never stored, under federation), and it gets no
	// deploy key, no store credentials and no published env secret.
	member := roles.IsMember(s.Spec.Owner)
	envSecret := ""
	if !command && !member {
		// A command session runs no model, so no model credentials either:
		// it gets no secrets at all.
		envSecret = verifiedEnvSecret(ctx, c, s)
	}

	resources := AgentResources(s.Spec.Resources)
	labels := map[string]string{
		SessionLabel: s.Name,
		appLabel:     sessionApp,
	}
	podSpec := corev1.PodSpec{
		// The workspace survives; pods and containers are disposable. A
		// Deployment demands Always: an exited agent container restarts
		// in place and the entrypoint RESUMES from the workspace; dead
		// pods are replaced by Kubernetes itself — no tiny process
		// involved.
		RestartPolicy: corev1.RestartPolicyAlways,
		// Placement is the session's to choose: a dedicated pool keeps
		// heavy sessions away from everything else on the cluster.
		NodeSelector: s.Spec.NodeSelector,
		Tolerations:  s.Spec.Tolerations,
		// A sandboxed runtime (gVisor, Kata) when the session asks for one.
		RuntimeClassName: runtimeClass(s),
		// The session's identity: may create Questions, nothing else.
		ServiceAccountName: "tiny-session",
		// The agent runs unprivileged (uid 61000); fsGroup makes the
		// freshly-provisioned workspace volume writable for it.
		SecurityContext: &corev1.PodSecurityContext{
			FSGroup:        ptr(AgentUID),
			SeccompProfile: seccomp(s),
		},
		// hostPath-backed provisioners (minikube, kind) ignore fsGroup, so
		// ownership is set explicitly, once, by a root init container.
		// fsGroup above still covers CSI volumes that do it properly.
		InitContainers: []corev1.Container{
			{
				Name:    "workspace-perms",
				Image:   initImage,
				Command: []string{"sh", "-c", fmt.Sprintf("chown %d:%d %s", AgentUID, AgentUID, workspaceMount)},
				// Root, for one chown: that is the single capability it keeps.
				SecurityContext: confine(&corev1.SecurityContext{RunAsUser: ptr(int64(0))}, s, "CHOWN"),
				VolumeMounts:    []corev1.VolumeMount{{Name: workspaceVolume, MountPath: workspaceMount}},
			},
			// The agent travels as a payload, not an image: claude, a
			// static tmux and the entrypoint are copied into /tiny, and
			// the session container — ANY glibc image — runs from there.
			// That is what lets spec.image be golang, maven, your
			// project's dev image, with nothing baked in.
			{
				Name:            "inject-agent",
				Image:           images.Agent,
				ImagePullPolicy: PullPolicyFor(images.Agent),
				Command:         []string{"sh", "-c", injectScript(s)},
				SecurityContext: confine(&corev1.SecurityContext{}, s),
				VolumeMounts:    []corev1.VolumeMount{tinyHome},
			},
		},
		Volumes: []corev1.Volume{
			{
				Name: workspaceVolume,
				VolumeSource: corev1.VolumeSource{
					PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: workspaceName(s)},
				},
			},
			{
				Name:         tinyVolume,
				VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
			},
			// Repo deploy key by convention (see below), and — when a
			// session has a published env secret — that secret as a
			// REFRESHING file volume: the token relay's delivery path.
			{
				Name: repoKeysVolume,
				VolumeSource: corev1.VolumeSource{
					Secret: &corev1.SecretVolumeSource{
						SecretName: RepoKeysSecret,
						Optional:   ptr(true),
					},
				},
			},
		},
		Containers: []corev1.Container{
			{
				Name:            agentContainer,
				Image:           agentImage,
				ImagePullPolicy: PullPolicyFor(agentImage),
				Command:         []string{"/tiny/entrypoint.sh"},
				Args:            s.Spec.Command,
				WorkingDir:      workspaceMount,
				Resources:       resources,
				// Explicit uid: a custom image may default to root, and
				// claude's bypass mode is not for root. spec.user
				// overrides for images wired to their own uid (buildah).
				SecurityContext: confine(&corev1.SecurityContext{
					RunAsUser:    ptr(agentUID(s)),
					RunAsNonRoot: ptr(true),
				}, s),
				// Credentials by convention: the tiny-agent-env Secret
				// (ANTHROPIC_API_KEY and friends) lands in the agent's env,
				// plus — for spawner-born sessions — the trigger's own
				// secret, verified against the spawner. All optional: a
				// cluster without them still schedules, and the agent
				// reports a missing key as a question instead of
				// crashlooping.
				EnvFrom: sessionEnvFrom(envSecret, command),
				Env: append([]corev1.EnvVar{
					{Name: "TINY_TASK", Value: s.Spec.Task},
					{Name: "TINY_REPO", Value: s.Spec.Repo},
					{Name: "TINY_AGENT", Value: s.Spec.Agent},
					{Name: "TINY_HANDOFF", Value: s.Annotations[HandoffAnnotation]},
					{Name: "TINY_MODEL", Value: s.Spec.Model},
					{Name: "TINY_HEADLESS", Value: strconv.FormatBool(s.Spec.Headless)},
					{Name: "TINY_SESSION_NAME", Value: s.Name},
					{Name: "TINY_REGISTRY", Value: registryEnv},
				}, append(append(proxyVars(proxyEnv, proxyIP), mcpEnv(s.Spec.MCPServers)...), otherAgentsBlanked(s, command)...)...),
				VolumeMounts: agentMounts(workspace, tinyHome, envSecret),
			},
			{
				Name:            sidecarContainer,
				Image:           images.Sidecar,
				ImagePullPolicy: PullPolicyFor(images.Sidecar),
				Args:            []string{"serve", "--addr=127.0.0.1:8080"},
				SecurityContext: confine(&corev1.SecurityContext{RunAsNonRoot: ptr(true)}, s),
				Env: []corev1.EnvVar{
					{Name: "TINY_SESSION_NAME", Value: s.Name},
					{Name: "POD_NAME", ValueFrom: &corev1.EnvVarSource{
						FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"},
					}},
					{Name: "POD_NAMESPACE", ValueFrom: &corev1.EnvVarSource{
						FieldRef: &corev1.ObjectFieldSelector{FieldPath: fieldNamespace},
					}},
				},
			},
		},
	}
	if envSecret != "" {
		// The refreshing file external couriers deliver tokens through.
		podSpec.Volumes = append(podSpec.Volumes, corev1.Volume{
			Name: envSecretVolume,
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{SecretName: envSecret},
			},
		})
	}
	if member {
		podSpec.Containers[0].EnvFrom = nil
		dropRepoKeys(&podSpec)
	}
	if command {
		// The command is untrusted and runs unattended: it gets no deploy
		// key, no service account token, and no tiny-mcp sidecar (that
		// serves an agent, and a command session has none).
		podSpec.AutomountServiceAccountToken = ptr(false)
		podSpec.Containers = podSpec.Containers[:1]
		dropRepoKeys(&podSpec)
	}
	// The API token goes to the sidecar alone, whoever's helper it is: a
	// token in the agent container could read every helper's Session.
	NarrowToken(&podSpec)
	if err := sessionModelAuth(&podSpec, s, command, cfg, cfgErr, proxyIP); err != nil && strict {
		return corev1.PodSpec{}, nil, err
	}
	if cfgErr == nil && cfg.Egress && cfg.FenceWait {
		// Last, so nothing of the session runs before the fence holds.
		podSpec.InitContainers = append(podSpec.InitContainers, fenceWait(images.Agent, s))
	}
	proxyDNS(&podSpec, s.Namespace, proxyIP)
	return podSpec, labels, nil
}

// dropRepoKeys takes the deploy key's volume and its mount out of a pod.
func dropRepoKeys(pod *corev1.PodSpec) {
	pod.Containers[0].VolumeMounts = slices.DeleteFunc(pod.Containers[0].VolumeMounts,
		func(m corev1.VolumeMount) bool { return m.Name == repoKeysVolume })
	pod.Volumes = slices.DeleteFunc(pod.Volumes, func(v corev1.Volume) bool { return v.Name == repoKeysVolume })
}

// repoKeysVolume carries the repo deploy key (RepoKeysSecret) into agent pods.
const repoKeysVolume = "repo-keys"

// envSecretVolume carries a session's published env secret, as a file.
const envSecretVolume = "env-secret"

// ModelCredentialSecret holds the namespace's Claude credential when the
// model gateway is on. Only the egress proxy mounts it; no session pod
// references it, which is the point.
const ModelCredentialSecret = "tiny-model-credential"

// commandAgent is the session agent that runs spec.command with no model.
const commandAgent = "command"

// agentMounts adds the refreshing token file when a session has a
// published env secret: env vars freeze at container start, secret VOLUMES
// keep syncing — the token relay only works through the file.
func agentMounts(workspace, tinyHome corev1.VolumeMount, envSecret string) []corev1.VolumeMount {
	m := []corev1.VolumeMount{workspace, tinyHome,
		{Name: repoKeysVolume, MountPath: "/tiny-keys", ReadOnly: true}}
	if envSecret != "" {
		m = append(m, corev1.VolumeMount{Name: envSecretVolume, MountPath: "/tiny-env", ReadOnly: true})
	}
	return m
}

// verifiedEnvSecret returns the annotation-named secret ONLY when that
// secret is itself labeled for this exact session — publishing a secret
// requires Secret-create rights, so the annotation can never smuggle a
// pre-existing namespace secret into a pod's env.
func verifiedEnvSecret(ctx context.Context, c client.Client, s *agentsv1.Session) string {
	extra := s.Annotations["tinysystems.io/env-secret"]
	if extra == "" {
		return ""
	}
	sec := &corev1.Secret{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: s.Namespace, Name: extra}, sec); err != nil {
		return ""
	}
	if sec.Labels["tinysystems.io/for-session"] != s.Name {
		return ""
	}
	return extra
}

// sessionEnvFrom assembles the agent container's secret env: the agent
// token and store credentials by convention (both optional), and any
// secret a spawner pinned via annotation.
func sessionEnvFrom(extra string, command bool) []corev1.EnvFromSource {
	if command {
		return nil
	}
	out := []corev1.EnvFromSource{
		{SecretRef: &corev1.SecretEnvSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: AgentEnvSecret},
			Optional:             ptr(true),
		}},
		{SecretRef: &corev1.SecretEnvSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: "tiny-minio-creds"},
			Optional:             ptr(true),
		}},
	}
	if extra != "" {
		out = append(out, corev1.EnvFromSource{SecretRef: &corev1.SecretEnvSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: extra},
			Optional:             ptr(true),
		}})
	}
	return out
}

// agentUID is AgentUID unless the session claims an image-native uid.
// clusterDomain is what a session searches under when the egress proxy
// is its only resolver. Kubernetes' default, and the proxy forwards
// whatever its own resolv.conf lists — a cluster that renamed the domain
// needs the allow-list off, and the fleet row shows the names failing.
const clusterDomain = "cluster.local"

// egressService is the proxy add-on's Service: HTTPS_PROXY, the session
// resolver, and a NO_PROXY entry all point at it.
const egressService = "tiny-egress"

// proxyDNS makes the proxy the session's only nameserver. It answers
// names inside the cluster and refuses the rest, so no query — not even
// one the cluster resolver would have forwarded upstream — can carry
// data out. External hosts are resolved by the proxy, on CONNECT.
func proxyDNS(spec *corev1.PodSpec, ns, proxyIP string) {
	if proxyIP == "" {
		return
	}
	spec.DNSPolicy = corev1.DNSNone
	spec.DNSConfig = &corev1.PodDNSConfig{
		Nameservers: []string{proxyIP},
		Searches:    []string{ns + ".svc." + clusterDomain, "svc." + clusterDomain, clusterDomain},
		Options:     []corev1.PodDNSConfigOption{{Name: "ndots", Value: ptr("5")}},
	}
}

// confine is the "restricted" Pod Security Standard, per container: no
// capability beyond what is named, no privilege escalation, and (at pod
// level, see seccomp) the runtime's default syscall filter. It is what
// stands between "an attacker owns the agent's uid" and "an attacker
// owns the node". spec.unconfined lifts it for images whose tooling
// needs user namespaces or setuid helpers — rootless buildah.
func confine(sc *corev1.SecurityContext, s *agentsv1.Session, keep ...corev1.Capability) *corev1.SecurityContext {
	if s.Spec.Unconfined {
		return sc
	}
	sc.AllowPrivilegeEscalation = ptr(false)
	sc.Capabilities = &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}, Add: keep}
	return sc
}

func seccomp(s *agentsv1.Session) *corev1.SeccompProfile {
	if s.Spec.Unconfined {
		return nil
	}
	return &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}
}

func runtimeClass(s *agentsv1.Session) *string {
	if s.Spec.RuntimeClassName == "" {
		return nil
	}
	return ptr(s.Spec.RuntimeClassName)
}

// checkRuntimeClass refuses a session that names a RuntimeClass the
// cluster doesn't have. Without it the Deployment is created, the pod is
// rejected at admission, and the only trace is an event on a ReplicaSet
// nobody looks at. A caller who may not read RuntimeClasses (they're
// cluster-scoped, and namespace-only users often can't) gets the benefit
// of the doubt in both modes: the pod reports it if the name is wrong.
func checkRuntimeClass(ctx context.Context, c client.Client, s *agentsv1.Session) error {
	name := s.Spec.RuntimeClassName
	if name == "" {
		return nil
	}
	ok, err := RuntimeClassExists(ctx, c, name)
	switch {
	case err != nil:
		return fmt.Errorf("runtime class %q: %w", name, err)
	case !ok:
		return fmt.Errorf("runtime class %q does not exist on this cluster: install it first (gVisor: runsc; Kata: kata-containers), drop --runtime-class, or turn the default sandbox off (tiny sandbox off)", name)
	}
	return nil
}

func agentUID(s *agentsv1.Session) int64 {
	if s.Spec.User != nil && *s.Spec.User > 0 {
		return *s.Spec.User
	}
	return AgentUID
}

// zotIP finds the cache Service's ClusterIP — the address node runtimes can
// actually reach (they cannot resolve cluster DNS).
// A missing Service gives "" and no error; any other read failure gives ""
// and the error, for callers that need to fail loud.
func serviceIP(ctx context.Context, c client.Client, ns, name string) (string, error) {
	svc := &corev1.Service{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, svc); err != nil {
		if apierrors.IsNotFound(err) {
			return "", nil
		}
		return "", fmt.Errorf("read service %s/%s: %w", ns, name, err)
	}
	return svc.Spec.ClusterIP, nil
}

// noProxyList keeps cluster-local traffic direct. Sending the artifact
// store or another session's exposed port through the proxy would mean
// allow-listing internal names in order to talk to ourselves.
//
// The bare service names are load-bearing. NO_PROXY matches a host
// exactly or as a domain suffix, so ".svc" covers expose_port's
// "<svc>.<ns>.svc:<port>" but NOT the artifact store, which agents are
// handed as "http://tiny-minio:9000". Without the exact name that
// request goes to the proxy and is refused, and the store breaks the
// moment the allow-list is switched on.
//
// The CIDRs are for Go-based tooling, which understands them in
// NO_PROXY. curl does not, which is the other reason the names are here.
// proxyVars points a container at the egress proxy. Both spellings:
// tooling is inconsistent about case, and NO_PROXY keeps in-namespace
// traffic (the artifact store, another session's exposed port) off the
// proxy. Empty values when there is no proxy, so the names stay set.
func proxyVars(proxyEnv, proxyIP string) []corev1.EnvVar {
	noProxy := noProxyList(proxyEnv, proxyIP)
	return []corev1.EnvVar{
		{Name: envHTTPSProxy, Value: proxyEnv},
		{Name: "https_proxy", Value: proxyEnv},
		{Name: "HTTP_PROXY", Value: proxyEnv},
		{Name: "http_proxy", Value: proxyEnv},
		{Name: "NO_PROXY", Value: noProxy},
		{Name: "no_proxy", Value: noProxy},
	}
}

func noProxyList(proxyEnv, proxyIP string) string {
	if proxyEnv == "" {
		return ""
	}
	// The proxy's own address, whatever range the cluster's services use:
	// the model gateway lives on it and must be reached directly.
	return strings.Join([]string{
		proxyIP,
		"localhost", "127.0.0.1",
		"tiny-minio", "tiny-zot", egressService,
		".svc", ".svc.cluster.local", ".cluster.local",
		"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16",
	}, ",")
}

// rewriteThroughCache sends a bare-host image through the namespace cache:
// "golang:1.26" -> "<ip>:5000/library/golang:1.26". Images that already name
// a registry (ghcr.io/..., quay.io/...) pass untouched — the cache mirrors
// Docker Hub only, and Hub is where the rate limits live.
func rewriteThroughCache(image, ip string) string {
	if !strings.Contains(image, "/") {
		// Single-segment ("golang:1.26") cannot carry a registry host — the
		// colon is the TAG's. Hub canonical form is library/<name>.
		return fmt.Sprintf("%s:%d/library/%s", ip, 5000, image)
	}
	first, _, _ := strings.Cut(image, "/")
	if strings.ContainsAny(first, ".:") || first == "localhost" {
		return image // explicit registry: not ours to reroute
	}
	return fmt.Sprintf("%s:%d/%s", ip, 5000, image)
}

// Where the projected identity token for Workload Identity Federation is
// mounted, and the placeholders an agent holds behind the model gateway.
const (
	federationTokenDir = "/var/run/secrets/anthropic.com"
	federationVolume   = "anthropic-identity"
	federationTokenTTL = 3600
	placeholderOAuth   = "sk-ant-oat01-tiny-gateway-placeholder"
	placeholderAPIKey  = "sk-ant-api03-tiny-gateway-placeholder"
	envOAuthToken      = "CLAUDE_CODE_OAUTH_TOKEN"
	envAPIKey          = "ANTHROPIC_API_KEY"
	envAuthToken       = "ANTHROPIC_AUTH_TOKEN"
	envBaseURL         = "ANTHROPIC_BASE_URL"
	gatewayPort        = 8080 // addons.GatewayPort; addons imports this package
)

// sessionModelAuth applies modelAuth to Claude sessions whose namespace
// settings could be read; command and codex sessions are left alone.
func sessionModelAuth(pod *corev1.PodSpec, s *agentsv1.Session, command bool, cfg settings.Settings, cfgErr error, proxyIP string) error {
	if command || cfgErr != nil {
		return nil
	}
	if s.Spec.Agent == AgentGemini {
		return geminiGatewayAuth(pod, cfg, proxyIP)
	}
	if !runsClaude(s) {
		return nil
	}
	return modelAuth(pod, cfg, proxyIP)
}

// Behind the gateway a Gemini session holds this instead of the key, and
// sends its calls to the proxy, which attaches the real one.
const (
	placeholderGeminiKey = "tiny-gateway-placeholder"
	envGeminiKey         = "GEMINI_API_KEY"
	envGeminiBaseURL     = "GOOGLE_GEMINI_BASE_URL"
	envGeminiOAuth       = "TINY_GEMINI_OAUTH_JSON"
	geminiGatewayPath    = "/gemini" // egressproxy.GeminiPrefix
)

// geminiGatewayAuth points a Gemini session at the gateway when the
// namespace keeps its Gemini key there.
func geminiGatewayAuth(pod *corev1.PodSpec, cfg settings.Settings, proxyIP string) error {
	if !cfg.GeminiGateway {
		return nil
	}
	if !cfg.EgressProxy || proxyIP == "" {
		return fmt.Errorf("the Gemini key is kept in the egress proxy, which is off or has no address: turn the proxy on (tiny egress), or store the key again with tiny setup")
	}
	agent := &pod.Containers[0]
	env := slices.DeleteFunc(agent.Env, func(e corev1.EnvVar) bool {
		return e.Name == envGeminiKey || e.Name == envGeminiBaseURL || e.Name == envGeminiOAuth
	})
	agent.Env = append(env,
		corev1.EnvVar{Name: envGeminiOAuth, Value: ""},
		corev1.EnvVar{Name: envGeminiKey, Value: placeholderGeminiKey},
		corev1.EnvVar{Name: envGeminiBaseURL, Value: fmt.Sprintf("http://%s:%d%s", proxyIP, gatewayPort, geminiGatewayPath)})
	return nil
}

// agentCredentials are the names each agent signs in with, as tiny-agent-env
// holds them. The Secret reaches every session whole (envFrom), so a
// session's container blanks the names that belong to the other agents: a
// Claude session never holds the Google or ChatGPT login, and so on. The
// entrypoint unsets the blanks.
var agentCredentials = map[string][]string{
	AgentClaude: {envOAuthToken, envAPIKey, envAuthToken},
	AgentCodex:  {"TINY_CODEX_AUTH_JSON", "OPENAI_API_KEY"},
	AgentGemini: {"TINY_GEMINI_OAUTH_JSON", "GEMINI_API_KEY"},
}

// otherAgentsBlanked is the blank env that keeps the other agents'
// credentials out of this session's container. Command sessions get no
// credentials at all, so there is nothing to blank. Claude sessions keep
// the Claude names to modelAuth, which blanks them itself behind the
// gateway or federation.
func otherAgentsBlanked(s *agentsv1.Session, command bool) []corev1.EnvVar {
	if command {
		return nil
	}
	mine := s.Spec.Agent
	if mine == "" {
		mine = AgentClaude
	}
	var out []corev1.EnvVar
	for _, agent := range []string{AgentClaude, AgentCodex, AgentGemini} {
		if agent == mine {
			continue
		}
		for _, name := range agentCredentials[agent] {
			out = append(out, corev1.EnvVar{Name: name, Value: ""})
		}
	}
	return out
}

// injectScript copies the payload into /tiny: its children, not the dir,
// since the mountpoint's own metadata is not ours to set. node/ (Node and
// the Gemini CLI, a few hundred MB) goes only to gemini sessions, so the
// other agents start no slower for it.
func injectScript(s *agentsv1.Session) string {
	if s.Spec.Agent == AgentGemini {
		return "cp -a /opt/tiny/* /tiny/"
	}
	return `for f in /opt/tiny/*; do [ "$f" = /opt/tiny/node ] || cp -a "$f" /tiny/; done`
}

// Agent names (spec.agent; empty means claude).
const (
	AgentClaude = "claude"
	AgentCodex  = "codex"
	AgentGemini = "gemini"
)

// runsClaude reports whether the session's agent is Claude Code, the only
// agent the gateway and federation sign in.
func runsClaude(s *agentsv1.Session) bool { return s.Spec.Agent == "" || s.Spec.Agent == AgentClaude }

// modelAuth keeps the Claude credential out of the agent container when
// the namespace asks for it. Federation wins over the gateway: it stores
// nothing at all. In both modes the container's env blanks the stored
// credential names, so even a key still sitting in tiny-agent-env (env
// beats envFrom) never reaches the agent; the entrypoint unsets blanks.
func modelAuth(pod *corev1.PodSpec, cfg settings.Settings, proxyIP string) error {
	agent := &pod.Containers[0]
	switch {
	case cfg.Federation.On():
		f := cfg.Federation
		pod.Volumes = append(pod.Volumes, corev1.Volume{
			Name: federationVolume,
			VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
				Sources: []corev1.VolumeProjection{{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
					// Minted for Anthropic: the Kubernetes API refuses a
					// token with this audience, so it opens nothing here.
					Audience:          f.Audience,
					ExpirationSeconds: ptr(int64(federationTokenTTL)),
					Path:              tokenFile,
				}}},
			}},
		})
		agent.VolumeMounts = append(agent.VolumeMounts, corev1.VolumeMount{Name: federationVolume, MountPath: federationTokenDir, ReadOnly: true})
		env := []corev1.EnvVar{
			{Name: "ANTHROPIC_IDENTITY_TOKEN_FILE", Value: federationTokenDir + "/token"},
			{Name: "ANTHROPIC_FEDERATION_RULE_ID", Value: f.RuleID},
			{Name: "ANTHROPIC_ORGANIZATION_ID", Value: f.OrganizationID},
		}
		if f.ServiceAccountID != "" {
			env = append(env, corev1.EnvVar{Name: "ANTHROPIC_SERVICE_ACCOUNT_ID", Value: f.ServiceAccountID})
		}
		if f.WorkspaceID != "" {
			env = append(env, corev1.EnvVar{Name: "ANTHROPIC_WORKSPACE_ID", Value: f.WorkspaceID})
		}
		agent.Env = append(blankCredentials(agent.Env), env...)
	case cfg.ModelGateway != "":
		if !cfg.EgressProxy || proxyIP == "" {
			return fmt.Errorf("the model gateway runs in the egress proxy, which is off or has no address: turn the proxy on (tiny egress) or the gateway off (tiny gateway off)")
		}
		placeholder := corev1.EnvVar{Name: envOAuthToken, Value: placeholderOAuth}
		if cfg.ModelGateway == settings.GatewayAPIKey {
			placeholder = corev1.EnvVar{Name: envAPIKey, Value: placeholderAPIKey}
		}
		env := blankCredentials(agent.Env)
		env = slices.DeleteFunc(env, func(e corev1.EnvVar) bool { return e.Name == placeholder.Name })
		agent.Env = append(env, placeholder,
			corev1.EnvVar{Name: envBaseURL, Value: fmt.Sprintf("http://%s:%d", proxyIP, gatewayPort)})
	}
	return nil
}

// blankCredentials adds empty values for every Claude credential name, so
// the container env overrides whatever tiny-agent-env carries.
func blankCredentials(env []corev1.EnvVar) []corev1.EnvVar {
	for _, name := range []string{envOAuthToken, envAPIKey, envAuthToken} {
		env = append(env, corev1.EnvVar{Name: name, Value: ""})
	}
	return env
}

// RefreshImages moves a paused session's default images to the ones this
// client would give a new session, before it wakes. A helper keeps the
// pod template it was created with, so one made by an early or dev build
// sits on ":main" with PullAlways and downloads the whole agent image
// again on nearly every wake, since main moves with every commit. Only
// images from the default repos are touched, and only toward an
// immutable tag: a dev client (":main") never rewrites a pinned helper,
// and a custom image is left alone. Reports whether anything changed.
func RefreshImages(want Images, pod *corev1.PodSpec) bool {
	byRepo := map[string]string{defaultAgentRepo: want.Agent, defaultSidecarRepo: want.Sidecar, defaultWebRepo: want.Web}
	changed := false
	fix := func(cs []corev1.Container) {
		for i := range cs {
			c := &cs[i]
			target, ok := byRepo[imageRepo(c.Image)]
			if !ok || target == "" || target == c.Image || PullPolicyFor(target) != corev1.PullIfNotPresent {
				continue
			}
			c.Image, c.ImagePullPolicy, changed = target, corev1.PullIfNotPresent, true
		}
	}
	fix(pod.InitContainers)
	fix(pod.Containers)
	return changed
}

// imageRepo is an image reference without its tag or digest.
func imageRepo(image string) string {
	if i := strings.IndexByte(image, '@'); i >= 0 {
		image = image[:i]
	}
	if i := strings.LastIndexByte(image, ':'); i >= 0 && !strings.Contains(image[i:], "/") {
		image = image[:i]
	}
	return image
}

// AgentResources is the agent container's resources for a session's
// size: CPU and memory requested, and memory also the limit, so a runaway
// build OOMs its own session, not the node. Nil asks for nothing.
func AgentResources(res *agentsv1.SessionResources) corev1.ResourceRequirements {
	var out corev1.ResourceRequirements
	if res == nil {
		return out
	}
	out.Requests = corev1.ResourceList{}
	if res.CPU != "" {
		if q, err := resource.ParseQuantity(res.CPU); err == nil {
			out.Requests[corev1.ResourceCPU] = q
		}
	}
	if res.Memory != "" {
		if q, err := resource.ParseQuantity(res.Memory); err == nil {
			out.Requests[corev1.ResourceMemory] = q
			out.Limits = corev1.ResourceList{corev1.ResourceMemory: q}
		}
	}
	return out
}
