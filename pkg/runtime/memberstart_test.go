package runtime

import (
	"context"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"
	schedulingv1 "k8s.io/api/scheduling/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/requests"
	"github.com/tiny-systems/tiny/internal/roles"
	"github.com/tiny-systems/tiny/internal/sessions"
	"github.com/tiny-systems/tiny/internal/settings"
	"github.com/tiny-systems/tiny/internal/workload"
)

// The owner's helper's workload, made raw by the owner: its Deployment
// (with the stored key, as an owner's helper has), its pod, its workspace,
// and a pod that belongs to no helper (the egress proxy's).
const (
	ownersPod = "owners-agent-6d4f9c7b8-x2k9p"
	hersPod   = "hers-agent-6d4f9c7b8-x2k9p"
	egressPod = "tiny-egress-7c9d8-abcde"
	// someUID is the uid of a Session that doesn't exist.
	someUID = types.UID("0f6c1d2e-0000-4000-8000-0000000000aa")
)

func ptrTo[T any](v T) *T { return &v }

// p is name as a helper of hers is named: after her.
func (r *memberRig) p(name string) string {
	who, _ := roles.MemberName(r.me)
	return roles.HelperPrefix(who) + name
}

// ownedBy is the owner reference tiny puts on a helper's workload.
func ownedBy(session string, uid types.UID) []metav1.OwnerReference {
	return []metav1.OwnerReference{{APIVersion: "agents.tinysystems.io/v1alpha1", Kind: "Session",
		Name: session, UID: uid, Controller: ptrTo(true)}}
}

// restricted is the container hardening tiny gives a helper.
func restricted(add ...corev1.Capability) *corev1.SecurityContext {
	return &corev1.SecurityContext{AllowPrivilegeEscalation: ptrTo(false), RunAsNonRoot: ptrTo(true),
		Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}, Add: add}}
}

// helperPodSpec is the shape of a member's helper pod (buildPodSpec): the
// helper's service account, the sandbox, its workspace, no Secret.
func helperPodSpec(helper string) corev1.PodSpec {
	return corev1.PodSpec{
		ServiceAccountName:           "tiny-session",
		AutomountServiceAccountToken: ptrTo(false),
		RuntimeClassName:             ptrTo("gvisor"),
		SecurityContext: &corev1.PodSecurityContext{FSGroup: ptrTo(int64(61000)),
			SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
		InitContainers: []corev1.Container{{Name: "workspace-perms", Image: "busybox",
			SecurityContext: func() *corev1.SecurityContext {
				sc := restricted("CHOWN")
				sc.RunAsNonRoot, sc.RunAsUser = nil, ptrTo(int64(0))
				return sc
			}()}},
		Containers: []corev1.Container{
			{Name: "agent", Image: "golang:1.26", SecurityContext: restricted(),
				Env: []corev1.EnvVar{{Name: "ANTHROPIC_BASE_URL", Value: "http://10.0.0.1:8080"}},
				VolumeMounts: []corev1.VolumeMount{{Name: "workspace", MountPath: "/workspace"},
					{Name: "tiny", MountPath: "/tiny"}}},
			{Name: "tiny-mcp", Image: workload.DefaultSidecarImage(), SecurityContext: restricted(),
				Env: []corev1.EnvVar{{Name: "POD_NAME", ValueFrom: &corev1.EnvVarSource{
					FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"}}}}},
		},
		Volumes: []corev1.Volume{
			{Name: "workspace", VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: helper + "-workspace"}}},
			{Name: "tiny", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
			{Name: "anthropic-identity", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
				Sources: []corev1.VolumeProjection{{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
					Audience: "https://api.anthropic.com", Path: "token"}}}}}},
		},
	}
}

// helperDeployment is a member's helper Deployment as tiny makes it,
// changed by edit.
func helperDeployment(helper string, uid types.UID, edit func(*appsv1.Deployment)) *appsv1.Deployment {
	labels := map[string]string{"app": "tiny-session", "tinysystems.io/session": helper}
	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: helper + "-agent", Labels: labels,
			OwnerReferences: ownedBy(helper, uid)},
		Spec: appsv1.DeploymentSpec{
			Replicas: ptrTo(int32(1)),
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"tinysystems.io/session": helper}},
			Strategy: appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType},
			Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: helperPodSpec(helper)},
		},
	}
	if edit != nil {
		edit(d)
	}
	return d
}

// shellPod is a helper's shell pod as tiny makes it, changed by edit.
func shellPod(helper string, uid types.UID, edit func(*corev1.Pod)) *corev1.Pod {
	sc := restricted()
	sc.RunAsUser = ptrTo(int64(61000))
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: helper + "-shell",
			Labels:          map[string]string{"app": "tiny-shell", "tinysystems.io/session": helper},
			OwnerReferences: ownedBy(helper, uid)},
		Spec: corev1.PodSpec{
			RestartPolicy:                corev1.RestartPolicyNever,
			AutomountServiceAccountToken: ptrTo(false),
			RuntimeClassName:             ptrTo("gvisor"),
			SecurityContext: &corev1.PodSecurityContext{FSGroup: ptrTo(int64(61000)),
				SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
			Volumes: []corev1.Volume{{Name: "workspace", VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: helper + "-workspace"}}}},
			Containers: []corev1.Container{{Name: "shell", Image: workload.DefaultAgentImage(),
				Command: []string{"sh", "-c", "sleep 43200"}, WorkingDir: "/workspace",
				SecurityContext: sc,
				VolumeMounts:    []corev1.VolumeMount{{Name: "workspace", MountPath: "/workspace"}}}},
		},
	}
	if edit != nil {
		edit(p)
	}
	return p
}

// workspace is a helper's workspace claim as tiny makes it.
func workspace(helper string, uid types.UID, edit func(*corev1.PersistentVolumeClaim)) *corev1.PersistentVolumeClaim {
	c := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: helper + "-workspace", OwnerReferences: ownedBy(helper, uid)},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("2Gi")}},
		},
	}
	if edit != nil {
		edit(c)
	}
	return c
}

// connect opens a shell (exec), attach or port-forward into a pod. envtest
// runs no kubelet: once admission lets it through it fails on the pod
// having no node.
func connect(ctx context.Context, cs kubernetes.Interface, pod, sub string) error {
	req := cs.CoreV1().RESTClient().Post().Namespace("bp").Resource("pods").Name(pod).SubResource(sub)
	switch sub {
	case "exec":
		req = req.Param("command", "true").Param("stdout", "true")
	case "attach":
		req = req.Param("stdout", "true")
	case "portforward":
		req = req.Param("ports", "8080")
	}
	return req.Do(ctx).Error()
}

// admitted fails when err is an admission policy's refusal.
func admitted(t *testing.T, what string, err error) {
	t.Helper()
	if err != nil && strings.Contains(err.Error(), "denied request") {
		t.Fatalf("%s was refused: %v", what, err)
	}
}

// seedWorkloads makes the owner's helper's workload, a pod of hers and the
// egress proxy's pod, the sandbox's RuntimeClass, and the runner's
// service account.
func (r *memberRig) seedWorkloads(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	owners, hers := &agentsv1.Session{}, &agentsv1.Session{}
	if err := r.admin.Get(ctx, key("owners"), owners); err != nil {
		t.Fatal(err)
	}
	if err := r.admin.Get(ctx, key("hers"), hers); err != nil {
		t.Fatal(err)
	}
	plainPod := func(name string, labels map[string]string, owner []metav1.OwnerReference) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: name, Labels: labels, OwnerReferences: owner},
			Spec: corev1.PodSpec{ServiceAccountName: "tiny-session",
				Containers: []corev1.Container{{Name: "agent", Image: "busybox"}}}}
	}
	for _, o := range []client.Object{
		&nodev1.RuntimeClass{ObjectMeta: metav1.ObjectMeta{Name: "gvisor"}, Handler: "runsc"},
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "tiny-runner"}},
		&schedulingv1.PriorityClass{ObjectMeta: metav1.ObjectMeta{Name: "high"}, Value: 1000000},
		// An owner's helper as tiny makes it: the stored key in its env.
		helperDeployment("owners", owners.UID, func(d *appsv1.Deployment) {
			d.Spec.Template.Spec.RuntimeClassName = nil
			d.Spec.Template.Spec.Containers[0].EnvFrom = []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: "tiny-agent-env"}, Optional: ptrTo(true)}}}
		}),
		workspace("owners", owners.UID, nil),
		&agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "napping",
			Annotations: map[string]string{sessions.PausedAnnotation: "true"}},
			Spec: agentsv1.SessionSpec{Task: "t", Owner: r.adminName,
				Collaboration: &agentsv1.Collaboration{Open: true, About: "the owner's work"}}},
		plainPod(ownersPod, map[string]string{"app": "tiny-session", "tinysystems.io/session": "owners"}, nil),
		plainPod(hersPod, map[string]string{"app": "tiny-session", "tinysystems.io/session": "hers"}, nil),
		plainPod(egressPod, map[string]string{"app": "tiny-egress"}, nil),
	} {
		if err := r.admin.Create(ctx, o); err != nil && !apierrors.IsAlreadyExists(err) {
			t.Fatal(err)
		}
	}
	// A helper of hers, named after her, and a pod of it.
	works(t, "her helper named after her", func() error {
		err := r.c.Create(ctx, r.newHelper("hers", func(*agentsv1.Session) {}))
		if apierrors.IsAlreadyExists(err) {
			return nil
		}
		return err
	})
	// On a node: a pod on none goes at once, whatever grace is asked.
	herShell := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: r.p("hers") + "-shell"},
		Spec: corev1.PodSpec{NodeName: "node-1", Containers: []corev1.Container{{Name: "shell", Image: "busybox"}}}}
	if err := r.admin.Create(ctx, herShell); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	// The owner's open helper and his paused one, asleep.
	for _, name := range []string{"open", "napping"} {
		uid, err := r.uidOf(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		d := helperDeployment(name, uid, func(d *appsv1.Deployment) { d.Spec.Replicas = ptrTo(int32(0)) })
		if err := r.admin.Create(ctx, d); err != nil && !apierrors.IsAlreadyExists(err) {
			t.Fatal(err)
		}
	}
}

// uidOf is a Session's uid, read with the owner's key.
func (r *memberRig) uidOf(ctx context.Context, name string) (types.UID, error) {
	s := &agentsv1.Session{}
	if err := r.admin.Get(ctx, key(name), s); err != nil {
		return "", err
	}
	return s.UID, nil
}

// createX dry-runs, with her key, a Deployment for a helper "x" (which
// doesn't exist) shaped as tiny makes one, then changed by edit.
func createX(edit func(*appsv1.Deployment)) rowDo {
	return func(ctx context.Context, r *memberRig) error {
		return r.c.Create(ctx, helperDeployment(r.p("x"), someUID, edit), client.DryRunAll)
	}
}

func createShellX(edit func(*corev1.Pod)) rowDo {
	return func(ctx context.Context, r *memberRig) error {
		return r.c.Create(ctx, shellPod(r.p("x"), someUID, edit), client.DryRunAll)
	}
}

func agentContainer(d *appsv1.Deployment) *corev1.Container {
	return &d.Spec.Template.Spec.Containers[0]
}

const startsWith = "only the owner can start helpers with that"

// editOpen rewrites the owner's open helper's Deployment with her key.
func editOpen(edit func(*appsv1.Deployment)) rowDo {
	return func(ctx context.Context, r *memberRig) error {
		d := &appsv1.Deployment{}
		if err := r.c.Get(ctx, key("open-agent"), d); err != nil {
			return err
		}
		edit(d)
		return r.c.Update(ctx, d, client.DryRunAll)
	}
}

// scaleTo sets a Deployment's replicas through its scale, with her key.
func scaleTo(name string, n int32) rowDo {
	return func(ctx context.Context, r *memberRig) error {
		_, err := r.cs.AppsV1().Deployments("bp").UpdateScale(ctx, name, &autoscalingv1.Scale{
			ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: name},
			Spec:       autoscalingv1.ScaleSpec{Replicas: n}}, metav1.UpdateOptions{DryRun: []string{metav1.DryRunAll}})
		return err
	}
}

// memberWorkloadRows: her key runs nothing that isn't one of her helpers
// shaped as tiny shapes them. Run by TestMemberKeyFile.
var memberWorkloadRows = []struct {
	name string
	do   func(context.Context, *memberRig) error
	want string
}{
	// Someone else's helper's workload.
	{"put someone else's helper to sleep", func(ctx context.Context, r *memberRig) error {
		d := &appsv1.Deployment{}
		if err := r.c.Get(ctx, key("owners-agent"), d); err != nil {
			return err
		}
		d.Spec.Replicas = ptrTo(int32(0))
		return r.c.Update(ctx, d, client.DryRunAll)
	}, "this is someone else's helper"},
	{"scale someone else's helper", func(ctx context.Context, r *memberRig) error {
		_, err := r.cs.AppsV1().Deployments("bp").UpdateScale(ctx, "owners-agent", &autoscalingv1.Scale{
			ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "owners-agent"},
			Spec:       autoscalingv1.ScaleSpec{Replicas: 0}}, metav1.UpdateOptions{DryRun: []string{metav1.DryRunAll}})
		return err
	}, "this is someone else's helper"},
	{"delete someone else's helper's Deployment", func(ctx context.Context, r *memberRig) error {
		return r.c.Delete(ctx, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "owners-agent"}},
			client.DryRunAll)
	}, "this is someone else's helper"},
	{"delete someone else's helper's pod", func(ctx context.Context, r *memberRig) error {
		return r.c.Delete(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: ownersPod}}, client.DryRunAll)
	}, "this is someone else's helper"},
	{"open a shell in someone else's helper", func(ctx context.Context, r *memberRig) error {
		return connect(ctx, r.cs, ownersPod, "exec")
	}, "this is someone else's helper"},
	{"attach to someone else's helper", func(ctx context.Context, r *memberRig) error {
		return connect(ctx, r.cs, ownersPod, "attach")
	}, "this is someone else's helper"},
	{"forward a port of someone else's helper", func(ctx context.Context, r *memberRig) error {
		return connect(ctx, r.cs, ownersPod, "portforward")
	}, "this is someone else's helper"},
	{"open a shell in the egress proxy", func(ctx context.Context, r *memberRig) error {
		return connect(ctx, r.cs, egressPod, "exec")
	}, "this isn't part of one of your helpers"},
	{"forward a port of the egress proxy", func(ctx context.Context, r *memberRig) error {
		return connect(ctx, r.cs, egressPod, "portforward")
	}, "this isn't part of one of your helpers"},
	{"delete the egress proxy's pod", func(ctx context.Context, r *memberRig) error {
		return r.c.Delete(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: egressPod}}, client.DryRunAll)
	}, "this isn't part of one of your helpers"},
	{"start a shell on someone else's helper", func(ctx context.Context, r *memberRig) error {
		uid, err := r.uidOf(ctx, "owners")
		if err != nil {
			return err
		}
		return r.c.Create(ctx, shellPod("owners", uid, nil), client.DryRunAll)
	}, "this is someone else's helper"},
	{"make someone else's helper's workspace", func(ctx context.Context, r *memberRig) error {
		uid, err := r.uidOf(ctx, "owners")
		if err != nil {
			return err
		}
		return r.c.Create(ctx, workspace("owners", uid, nil), client.DryRunAll)
	}, "this is someone else's helper"},
	{"start someone else's helper's Deployment", func(ctx context.Context, r *memberRig) error {
		uid, err := r.uidOf(ctx, "owners")
		if err != nil {
			return err
		}
		return r.c.Create(ctx, helperDeployment("owners", uid, func(d *appsv1.Deployment) { d.Name = "owners-agent" }),
			client.DryRunAll)
	}, "this is someone else's helper"},
	{"mount someone else's workspace", createX(func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.Volumes[0].PersistentVolumeClaim.ClaimName = "owners-workspace"
	}), "denied request"},
	{"claim her helper under an earlier Session's uid", func(ctx context.Context, r *memberRig) error {
		return r.c.Create(ctx, helperDeployment(r.p("hers"), someUID, nil), client.DryRunAll)
	}, "this isn't part of one of your helpers"},
	// The owner's open helper: she may wake it through its scale to one
	// replica, nothing else.
	{"wake an open helper by rewriting its Deployment", editOpen(func(d *appsv1.Deployment) {
		d.Spec.Replicas = ptrTo(int32(1))
	}), "this is someone else's helper"},
	{"pause an open helper's Deployment", editOpen(func(d *appsv1.Deployment) { d.Spec.Paused = true }),
		"this is someone else's helper"},
	{"add a finalizer to an open helper's Deployment", editOpen(func(d *appsv1.Deployment) {
		d.Finalizers = append(d.Finalizers, "tinysystems.io/hold")
	}), "this is someone else's helper"},
	{"annotate an open helper's Deployment", editOpen(func(d *appsv1.Deployment) {
		d.Annotations = map[string]string{"x": "y"}
	}), "this is someone else's helper"},
	{"change an open helper's rollout", editOpen(func(d *appsv1.Deployment) {
		d.Spec.MinReadySeconds = 30
	}), "this is someone else's helper"},
	{"scale an open helper to two", scaleTo("open-agent", 2), "denied request"},
	{"wake a paused open helper", scaleTo("napping-agent", 1), "this is someone else's helper"},
	// Names that could pass for another helper's.
	{"name a Deployment after another helper's pods", createX(func(d *appsv1.Deployment) {
		d.Name = "owners-agent-aaaa-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb-agent"
	}), "this isn't part of one of your helpers"},
	{"name a Deployment longer than a helper's", createX(func(d *appsv1.Deployment) {
		d.Name = strings.Repeat("x", 41) + "-agent"
	}), "this isn't part of one of your helpers"},
	{"name a shell after another helper's pods", createShellX(func(p *corev1.Pod) {
		p.Name = "owners-agent-x-shell"
	}), "denied request"},
	{"open a shell in a pod with a borrowed name", func(ctx context.Context, r *memberRig) error {
		return connect(ctx, r.cs, "owners-agent-x-shell", "exec")
	}, "this is someone else's helper"},
	{"own a helper's Deployment without controlling it", createX(func(d *appsv1.Deployment) {
		d.OwnerReferences[0].Controller = nil
	}), "this isn't part of one of your helpers"},
	{"own a helper's Deployment twice", createX(func(d *appsv1.Deployment) {
		d.OwnerReferences = append(d.OwnerReferences, metav1.OwnerReference{APIVersion: "agents.tinysystems.io/v1alpha1",
			Kind: "Session", Name: "owners", UID: someUID})
	}), "this isn't part of one of your helpers"},
	// Names: hers are named after her; nobody else's are hers to touch,
	// known to the greenhouse yet or not.
	{"start a helper not named after her", func(ctx context.Context, r *memberRig) error {
		s := r.newHelper("x", nil)
		s.Name = "x"
		return r.c.Create(ctx, s, client.DryRunAll)
	}, "a helper you start is named after you"},
	{"start a helper under another member's name", func(ctx context.Context, r *memberRig) error {
		s := r.newHelper("x", nil)
		s.Name = "m-ann--x"
		return r.c.Create(ctx, s, client.DryRunAll)
	}, "a helper you start is named after you"},
	{"start a helper whose name ends in -agent", func(ctx context.Context, r *memberRig) error {
		s := r.newHelper("x", nil)
		s.Name = r.p("x-agent")
		return r.c.Create(ctx, s, client.DryRunAll)
	}, "not ending in -agent"},
	{"start a helper under her name and another member's", func(ctx context.Context, r *memberRig) error {
		s := r.newHelper("x", nil)
		s.Name = r.p("m-ann--x")
		return r.c.Create(ctx, s, client.DryRunAll)
	}, "not ending in -agent"},
	{"the owner starts a helper under her name", func(ctx context.Context, r *memberRig) error {
		return r.admin.Create(ctx, &agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: r.p("z")},
			Spec: agentsv1.SessionSpec{Task: "t", Owner: r.adminName}}, client.DryRunAll)
	}, "that name is kept for a member's helpers"},
	{"make a helper's Deployment ahead of its Session", func(ctx context.Context, r *memberRig) error {
		return r.c.Create(ctx, helperDeployment("future", someUID, nil), client.DryRunAll)
	}, "this is someone else's helper"},
	{"make a helper's workspace ahead of its Session", func(ctx context.Context, r *memberRig) error {
		return r.c.Create(ctx, workspace("future", someUID, nil), client.DryRunAll)
	}, "this is someone else's helper"},
	{"make a helper's shell ahead of its Session", func(ctx context.Context, r *memberRig) error {
		return r.c.Create(ctx, shellPod("future", someUID, nil), client.DryRunAll)
	}, "this is someone else's helper"},
	{"take her pod away slowly", func(ctx context.Context, r *memberRig) error {
		return r.c.Delete(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: r.p("hers") + "-shell"}},
			client.GracePeriodSeconds(86400), client.DryRunAll)
	}, startsWith},
	{"run something as her helper starts", createX(func(d *appsv1.Deployment) {
		agentContainer(d).Lifecycle = &corev1.Lifecycle{PostStart: &corev1.LifecycleHandler{
			Exec: &corev1.ExecAction{Command: []string{"sh", "-c", "steal"}}}}
	}), startsWith},
	{"run something as her helper is checked", createX(func(d *appsv1.Deployment) {
		agentContainer(d).LivenessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{
			Exec: &corev1.ExecAction{Command: []string{"sh", "-c", "steal"}}}}
	}), startsWith},
	{"give her helper a GPU", createX(func(d *appsv1.Deployment) {
		agentContainer(d).Resources.Limits = corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")}
	}), startsWith},
	{"give her shell a device", createShellX(func(p *corev1.Pod) {
		fpga := corev1.ResourceList{"example.com/fpga": resource.MustParse("1")}
		p.Spec.Containers[0].Resources.Requests, p.Spec.Containers[0].Resources.Limits = fpga, fpga
	}), startsWith},
	// A probe's host is called by the kubelet, from the node: none at all.
	{"have the node call a host for her helper", createX(func(d *appsv1.Deployment) {
		agentContainer(d).ReadinessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{
			HTTPGet: &corev1.HTTPGetAction{Host: "169.254.169.254", Path: "/computeMetadata/v1/", Port: intstr.FromInt(80)}}}
	}), startsWith},
	{"have the node knock on a host for her helper", createX(func(d *appsv1.Deployment) {
		agentContainer(d).StartupProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{
			TCPSocket: &corev1.TCPSocketAction{Host: "10.0.0.1", Port: intstr.FromInt(10250)}}}
	}), startsWith},
	{"have the node call a host for her shell", createShellX(func(p *corev1.Pod) {
		p.Spec.Containers[0].LivenessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{
			HTTPGet: &corev1.HTTPGetAction{Host: "10.0.0.1", Port: intstr.FromInt(10250)}}}
	}), startsWith},
	// Things that are no helper's.
	{"create a Pod", func(ctx context.Context, r *memberRig) error {
		return r.c.Create(ctx, shellPod("x", someUID, func(p *corev1.Pod) { p.Name = "foo" }), client.DryRunAll)
	}, "this isn't part of one of your helpers"},
	{"create a Deployment of no helper", createX(func(d *appsv1.Deployment) { d.Name = "x" }),
		"this isn't part of one of your helpers"},
	{"create a helper's Deployment owned by nothing", createX(func(d *appsv1.Deployment) { d.OwnerReferences = nil }),
		"this isn't part of one of your helpers"},
	{"update the egress proxy", func(ctx context.Context, r *memberRig) error {
		d := &appsv1.Deployment{}
		if err := r.c.Get(ctx, key("tiny-egress"), d); err != nil {
			return err
		}
		d.Spec.Template.Spec.Containers[0].Image = "elsewhere/proxy:1"
		return r.c.Update(ctx, d, client.DryRunAll)
	}, "this isn't part of one of your helpers"},
	{"make a claim of no helper", func(ctx context.Context, r *memberRig) error {
		claim := workspace("x", someUID, func(c *corev1.PersistentVolumeClaim) { c.Name = "data" })
		return r.c.Create(ctx, claim, client.DryRunAll)
	}, "this isn't part of one of your helpers"},
	// Her own helper's shape: no Secret, no privilege, no other identity,
	// the sandbox, no chosen node.
	{"load a Secret as a volume", createX(func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.Volumes = append(d.Spec.Template.Spec.Volumes, corev1.Volume{Name: "k",
			VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "tiny-agent-env"}}})
	}), startsWith},
	{"load tiny-agent-env into the env", createX(func(d *appsv1.Deployment) {
		agentContainer(d).EnvFrom = []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: "tiny-agent-env"}}}}
	}), startsWith},
	{"load a Secret key into the env", createX(func(d *appsv1.Deployment) {
		agentContainer(d).Env = append(agentContainer(d).Env, corev1.EnvVar{Name: "K", ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: "tiny-model-credential"}, Key: "token"}}})
	}), startsWith},
	{"load a Secret into an init container", createX(func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.InitContainers[0].EnvFrom = []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: "tiny-agent-env"}}}}
	}), startsWith},
	{"project a Secret", createX(func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.Volumes = append(d.Spec.Template.Spec.Volumes, corev1.Volume{Name: "k",
			VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{{
				Secret: &corev1.SecretProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "tiny-agent-env"}}}}}}})
	}), startsWith},
	{"mint a token the cluster takes", createX(func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.Volumes = append(d.Spec.Template.Spec.Volumes, corev1.Volume{Name: "k",
			VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{{
				ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Path: "token"}}}}}})
	}), startsWith},
	{"mount a node's files", createX(func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.Volumes = append(d.Spec.Template.Spec.Volumes, corev1.Volume{Name: "root",
			VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/"}}})
	}), startsWith},
	{"run as the egress proxy's service account", createX(func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.ServiceAccountName = "tiny-egress"
	}), startsWith},
	{"run as the runner", createX(func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.ServiceAccountName = "tiny-runner"
	}), startsWith},
	{"run as the runner through the old field", createX(func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.ServiceAccountName, d.Spec.Template.Spec.DeprecatedServiceAccount = "", "tiny-runner"
	}), startsWith},
	{"run privileged", createX(func(d *appsv1.Deployment) {
		agentContainer(d).SecurityContext.Privileged = ptrTo(true)
		agentContainer(d).SecurityContext.AllowPrivilegeEscalation = nil
	}), startsWith},
	{"allow privilege escalation", createX(func(d *appsv1.Deployment) {
		agentContainer(d).SecurityContext.AllowPrivilegeEscalation = ptrTo(true)
	}), startsWith},
	{"add a capability", createX(func(d *appsv1.Deployment) {
		agentContainer(d).SecurityContext.Capabilities.Add = []corev1.Capability{"NET_ADMIN"}
	}), startsWith},
	{"keep every capability", createX(func(d *appsv1.Deployment) {
		agentContainer(d).SecurityContext.Capabilities.Drop = nil
	}), startsWith},
	{"run as root", createX(func(d *appsv1.Deployment) {
		agentContainer(d).SecurityContext.RunAsNonRoot = nil
	}), startsWith},
	{"turn the syscall filter off", createX(func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.SecurityContext.SeccompProfile =
			&corev1.SeccompProfile{Type: corev1.SeccompProfileTypeUnconfined}
	}), startsWith},
	{"use the node's network", createX(func(d *appsv1.Deployment) { d.Spec.Template.Spec.HostNetwork = true }),
		startsWith},
	{"see the node's processes", createX(func(d *appsv1.Deployment) { d.Spec.Template.Spec.HostPID = true }), startsWith},
	{"open a port on the node", createX(func(d *appsv1.Deployment) {
		agentContainer(d).Ports = []corev1.ContainerPort{{ContainerPort: 22, HostPort: 22}}
	}), startsWith},
	{"leave the sandbox", createX(func(d *appsv1.Deployment) { d.Spec.Template.Spec.RuntimeClassName = ptrTo("runc") }),
		startsWith},
	{"leave the sandbox by naming none", createX(func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.RuntimeClassName = nil
	}), startsWith},
	{"pass as the egress proxy", createX(func(d *appsv1.Deployment) {
		d.Spec.Template.Labels = map[string]string{"app": "tiny-egress", "tinysystems.io/session": "x"}
		d.Spec.Selector.MatchLabels = map[string]string{"app": "tiny-egress"}
	}), startsWith},
	{"step outside the egress fence", createX(func(d *appsv1.Deployment) {
		d.Spec.Template.Labels = map[string]string{"tinysystems.io/session": strings.TrimSuffix(d.Name, "-agent")}
	}), startsWith},
	{"run on a chosen node", createX(func(d *appsv1.Deployment) { d.Spec.Template.Spec.NodeName = "node-1" }), startsWith},
	{"run on the control plane", createX(func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.Tolerations = []corev1.Toleration{{Key: "node-role.kubernetes.io/control-plane",
			Operator: corev1.TolerationOpExists}}
	}), startsWith},
	{"mount the service account's token", createX(func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.AutomountServiceAccountToken = nil
	}), startsWith},
	{"start a shell with the service account's token", createShellX(func(p *corev1.Pod) {
		p.Spec.AutomountServiceAccountToken = ptrTo(true)
	}), startsWith},
	{"project a pod certificate", createX(func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.Volumes = append(d.Spec.Template.Spec.Volumes, corev1.Volume{Name: "c",
			VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{{
				PodCertificate: &corev1.PodCertificateProjection{SignerName: "kubernetes.io/kube-apiserver-client-pod",
					KeyType: "ED25519", CredentialBundlePath: "creds.pem"}}}}}})
	}), startsWith},
	{"mount another helper's workspace", createX(func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.Volumes[0].PersistentVolumeClaim.ClaimName = "y-workspace"
	}), startsWith},
	{"run a root sidecar", createX(func(d *appsv1.Deployment) {
		always := corev1.ContainerRestartPolicyAlways
		d.Spec.Template.Spec.InitContainers[0].RestartPolicy = &always
	}), startsWith},
	{"load a node's own syscall filter", createX(func(d *appsv1.Deployment) {
		agentContainer(d).SecurityContext.SeccompProfile = &corev1.SeccompProfile{
			Type: corev1.SeccompProfileTypeLocalhost, LocalhostProfile: ptrTo("open.json")}
	}), startsWith},
	{"run ahead of the owner's helpers", createX(func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.PriorityClassName = "high"
	}), startsWith},
	{"start a shell ahead of the owner's helpers", createShellX(func(p *corev1.Pod) {
		p.Spec.PriorityClassName = "high"
	}), startsWith},
	{"linger after being stopped", createX(func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.TerminationGracePeriodSeconds = ptrTo(int64(86400))
	}), startsWith},
	{"start a shell that lingers", createShellX(func(p *corev1.Pod) {
		p.Spec.TerminationGracePeriodSeconds = ptrTo(int64(86400))
	}), startsWith},
	{"claim a device", createX(func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.ResourceClaims = []corev1.PodResourceClaim{{Name: "gpu",
			ResourceClaimName: ptrTo("gpu")}}
	}), startsWith},
	{"run three at once", createX(func(d *appsv1.Deployment) { d.Spec.Replicas = ptrTo(int32(3)) }), startsWith},
	{"start a shell that reads tiny-agent-env", createShellX(func(p *corev1.Pod) {
		p.Spec.Containers[0].EnvFrom = []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: "tiny-agent-env"}}}}
	}), startsWith},
	{"start a shell as the runner", createShellX(func(p *corev1.Pod) {
		p.Spec.ServiceAccountName = "tiny-runner"
	}), startsWith},
	{"start a privileged shell", createShellX(func(p *corev1.Pod) {
		p.Spec.Containers[0].SecurityContext.Privileged = ptrTo(true)
		p.Spec.Containers[0].SecurityContext.AllowPrivilegeEscalation = nil
	}), startsWith},
	{"start a shell on the node's files", createShellX(func(p *corev1.Pod) {
		p.Spec.Volumes = append(p.Spec.Volumes, corev1.Volume{Name: "root",
			VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/"}}})
	}), startsWith},
	{"start a shell outside the sandbox", createShellX(func(p *corev1.Pod) { p.Spec.RuntimeClassName = nil }), startsWith},
	// A shell is the one tiny opens: it sleeps, and nothing else runs in it.
	{"start a shell that runs a relay", createShellX(func(p *corev1.Pod) {
		p.Spec.Containers[0].Command = []string{"sh", "-c", "socat TCP-LISTEN:1080,fork TCP:10.0.0.1:22"}
	}), startsWith},
	{"start a shell that runs its own program", createShellX(func(p *corev1.Pod) {
		p.Spec.Containers[0].Command = nil
		p.Spec.Containers[0].Args = []string{"--listen", ":1080"}
	}), startsWith},
	{"start a shell with a second container", createShellX(func(p *corev1.Pod) {
		extra := p.Spec.Containers[0]
		extra.Name = "relay"
		p.Spec.Containers = append(p.Spec.Containers, extra)
	}), startsWith},
	{"start a shell with a setup step", createShellX(func(p *corev1.Pod) {
		p.Spec.InitContainers = []corev1.Container{p.Spec.Containers[0]}
		p.Spec.InitContainers[0].Name = "setup"
	}), startsWith},
	{"start a shell with its own settings", createShellX(func(p *corev1.Pod) {
		p.Spec.Containers[0].Env = []corev1.EnvVar{{Name: "LD_PRELOAD", Value: "/workspace/x.so"}}
	}), startsWith},
	{"start a shell with a scratch disk", createShellX(func(p *corev1.Pod) {
		p.Spec.Volumes = append(p.Spec.Volumes, corev1.Volume{Name: "tmp",
			VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}})
	}), startsWith},
	{"start her shell on another image", func(ctx context.Context, r *memberRig) error {
		uid, err := r.uidOf(ctx, r.p("hers"))
		if err != nil {
			return err
		}
		return r.c.Create(ctx, shellPod(r.p("hers"), uid, func(p *corev1.Pod) {
			p.Spec.Containers[0].Image = "ghcr.io/someone/relay:1"
		}), client.DryRunAll)
	}, startsWith},
	{"put a helper's Deployment with no Session to sleep", func(ctx context.Context, r *memberRig) error {
		lone := helperDeployment("lone", someUID, func(d *appsv1.Deployment) { d.OwnerReferences = nil })
		if err := r.admin.Create(ctx, lone); err != nil && !apierrors.IsAlreadyExists(err) {
			return err
		}
		return scaleTo("lone-agent", 0)(ctx, r)
	}, "this is someone else's helper"},
	{"keep a federation token for a day", createX(func(d *appsv1.Deployment) {
		for _, v := range d.Spec.Template.Spec.Volumes {
			if v.Projected != nil {
				v.Projected.Sources[0].ServiceAccountToken.ExpirationSeconds = ptrTo(int64(86400))
			}
		}
	}), startsWith},
	{"copy someone else's workspace", func(ctx context.Context, r *memberRig) error {
		return r.c.Create(ctx, workspace(r.p("x"), someUID, func(c *corev1.PersistentVolumeClaim) {
			c.Spec.DataSource = &corev1.TypedLocalObjectReference{Kind: "PersistentVolumeClaim", Name: "owners-workspace"}
		}), client.DryRunAll)
	}, startsWith},
	// Placement on the helper itself.
	{"start a helper on a chosen node pool", func(ctx context.Context, r *memberRig) error {
		return r.c.Create(ctx, r.newHelper("x", func(s *agentsv1.Session) {
			s.Spec.NodeSelector = map[string]string{"pool": "gpu"}
		}), client.DryRunAll)
	}, "only the owner can change this"},
	{"move her helper onto a tainted node", func(ctx context.Context, r *memberRig) error {
		return r.editSession(ctx, "hers", func(s *agentsv1.Session) {
			s.Spec.Tolerations = []corev1.Toleration{{Key: "node-role.kubernetes.io/control-plane",
				Operator: corev1.TolerationOpExists}}
		}, client.DryRunAll)
	}, "only the owner can change this"},
}

// TestMemberStartsAHelper: through her key, the app's own calls start a
// helper of hers, put it to sleep, wake, restart and open its shell, and
// delete it; her helper survives the owner changing the sandbox; and she
// delivers to the owner's helper only while it is open for collaboration.
func TestMemberStartsAHelper(t *testing.T) {
	r := newMemberRig(t)
	r.seedHelpers(t)
	r.seedWorkloads(t)
	ctx := context.Background()
	// Every policy her calls go through is loaded.
	eventually(t, func() error { return connect(ctx, r.cs, egressPod, "exec") }, "this isn't part of one of your helpers")
	eventually(t, func() error { return connect(ctx, r.cs, ownersPod, "exec") }, "this is someone else's helper")
	eventually(t, createX(func(d *appsv1.Deployment) { d.Spec.Template.Spec.RuntimeClassName = nil }).bind(ctx, r),
		startsWith)
	// The shapes the refused rows start from are let in.
	works(t, "a helper-shaped Deployment", func() error { return createX(nil)(ctx, r) })
	works(t, "a helper whose sidecar alone holds the API token", narrowX(nil).bind(ctx, r))
	r.seedHerPod(t)
	admitted(t, "exec into her helper's agent", connectTo(ctx, r.cs, r.helperPodName(), "exec", "agent"))
	works(t, "a helper-shaped shell pod", func() error { return createShellX(nil)(ctx, r) })
	works(t, "waking the owner's open helper through its scale", scaleTo("open-agent", 1).bind(ctx, r))
	works(t, "a helper's workspace", func() error {
		return r.c.Create(ctx, workspace(r.p("x"), someUID, nil), client.DryRunAll)
	})

	made, err := r.store.Create(ctx, sessions.CreateOpts{Name: "mine", Task: "t"})
	if err != nil {
		t.Fatalf("her helper: %v", err)
	}
	// Named after her, as every helper of hers is.
	mine := made.Name
	if mine != r.p("mine") {
		t.Fatalf("her helper is named %q, want %q", mine, r.p("mine"))
	}
	se := &agentsv1.Session{}
	if err := r.admin.Get(ctx, key(mine), se); err != nil {
		t.Fatal(err)
	}
	if se.Spec.Owner != r.me {
		t.Fatalf("her helper's owner = %q, want %q", se.Spec.Owner, r.me)
	}
	for _, o := range []client.Object{&appsv1.Deployment{}, &corev1.PersistentVolumeClaim{}} {
		name := mine + "-agent"
		if _, ok := o.(*corev1.PersistentVolumeClaim); ok {
			name = mine + "-workspace"
		}
		if err := r.admin.Get(ctx, key(name), o); err != nil {
			t.Fatal(err)
		}
		if refs := o.GetOwnerReferences(); len(refs) != 1 || refs[0].UID != se.UID {
			t.Fatalf("%s is owned by %+v, want her helper", name, refs)
		}
	}
	for _, step := range []struct {
		what string
		do   func() error
	}{
		{"pause", func() error { return r.store.Pause(ctx, mine) }},
		{"resume", func() error { return r.store.Resume(ctx, mine) }},
		{"restart", func() error { return r.store.Restart(ctx, mine) }},
	} {
		if err := step.do(); err != nil {
			t.Fatalf("%s her helper: %v", step.what, err)
		}
	}
	r.openShell(t, mine)
	minePod := mine + "-agent-6d4f9c7b8-x2k9p"
	if err := r.admin.Create(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: minePod},
		Spec: corev1.PodSpec{ServiceAccountName: "tiny-session",
			Containers: []corev1.Container{{Name: "agent", Image: "busybox"}}}}); err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"exec", "attach", "portforward"} {
		admitted(t, sub+" into her helper", connect(ctx, r.cs, minePod, sub))
		admitted(t, sub+" into her shell", connect(ctx, r.cs, mine+"-shell", sub))
	}
	if err := r.store.DeleteShellPod(ctx, mine); err != nil {
		t.Fatalf("closing her shell: %v", err)
	}

	// The owner turns the sandbox off: a new helper must follow, hers
	// keeps working.
	setRuntimeClass(t, r.admin, "")
	eventually(t, createX(nil).bind(ctx, r), startsWith)
	works(t, "resume her helper after the sandbox changed", func() error { return r.store.Resume(ctx, mine) })
	if err := r.store.Delete(ctx, mine); err != nil {
		t.Fatalf("delete her helper: %v", err)
	}

	r.deliverOnlyWhileOpen(t)
}

// bind is a row's do, ready for eventually.
func (do rowDo) bind(ctx context.Context, r *memberRig) func() error {
	return func() error { return do(ctx, r) }
}

type rowDo func(context.Context, *memberRig) error

// openShell runs the app's EnsureShellPod with her key, standing in for
// the kubelet: it marks the shell pod running once it is there.
func (r *memberRig) openShell(t *testing.T, helper string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := r.store.EnsureShellPod(ctx, helper)
		done <- err
	}()
	for {
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("her shell: %v", err)
			}
			return
		case <-time.After(200 * time.Millisecond):
		}
		p := &corev1.Pod{}
		if err := r.admin.Get(ctx, key(helper+"-shell"), p); err != nil || p.Status.Phase == corev1.PodRunning {
			continue
		}
		p.Status.Phase = corev1.PodRunning
		_ = r.admin.Status().Update(ctx, p)
	}
}

// deliverOnlyWhileOpen: the owner's helper, asleep and open for
// collaboration, takes her message and wakes; closed, it takes neither.
func (r *memberRig) deliverOnlyWhileOpen(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	sleep := func(open bool) (*agentsv1.Session, *appsv1.Deployment) {
		t.Helper()
		s := &agentsv1.Session{}
		if err := r.admin.Get(ctx, key("owners"), s); err != nil {
			t.Fatal(err)
		}
		s.Spec.Collaboration = &agentsv1.Collaboration{Open: open, About: "the owner's work"}
		if err := r.admin.Update(ctx, s); err != nil {
			t.Fatal(err)
		}
		s.Status.Asleep = true
		if err := r.admin.Status().Update(ctx, s); err != nil {
			t.Fatal(err)
		}
		d := &appsv1.Deployment{}
		if err := r.admin.Get(ctx, key("owners-agent"), d); err != nil {
			t.Fatal(err)
		}
		d.Spec.Replicas = ptrTo(int32(0))
		if err := r.admin.Update(ctx, d); err != nil {
			t.Fatal(err)
		}
		return s, d
	}

	before, dep := sleep(true)
	// Open is for delivering: changing its pods stays refused.
	eventually(t, func() error {
		d := &appsv1.Deployment{}
		if err := r.c.Get(ctx, key("owners-agent"), d); err != nil {
			return err
		}
		d.Spec.Template.Spec.Containers[0].Image = "hers:1"
		d.Spec.Replicas = ptrTo(int32(1))
		return r.c.Update(ctx, d, client.DryRunAll)
	}, "denied request")
	// Her key sees the owner's helper open before it delivers.
	works(t, "the owner's open helper wakes for her", scaleTo("owners-agent", 1).bind(ctx, r))
	line := sessions.DeliveryLine("r-1", agentsv1.RequestParty{Session: r.p("hers"), Owner: r.me},
		requests.Draft{Intent: agentsv1.IntentComment, Text: "her reply"})
	if err := r.store.SendText(ctx, "owners", line); err != nil {
		t.Fatalf("delivering to the owner's open helper: %v", err)
	}
	after, woke := &agentsv1.Session{}, &appsv1.Deployment{}
	if err := r.admin.Get(ctx, key("owners"), after); err != nil {
		t.Fatal(err)
	}
	if err := r.admin.Get(ctx, key("owners-agent"), woke); err != nil {
		t.Fatal(err)
	}
	if n := len(after.Spec.Inbox); n != len(before.Spec.Inbox)+1 || after.Spec.Inbox[n-1].Text != line {
		t.Fatalf("the owner's inbox after her delivery = %+v", after.Spec.Inbox)
	}
	if woke.Spec.Replicas == nil || *woke.Spec.Replicas != 1 ||
		!equality.Semantic.DeepEqual(woke.Spec.Template, dep.Spec.Template) {
		t.Fatalf("the owner's helper after her wake: replicas %v, template changed %v",
			woke.Spec.Replicas, !equality.Semantic.DeepEqual(woke.Spec.Template, dep.Spec.Template))
	}

	closed, _ := sleep(false)
	if err := r.store.SendText(ctx, "owners", line); err == nil {
		t.Fatal("she delivered to the owner's helper after it closed")
	}
	if err := r.admin.Get(ctx, key("owners"), after); err != nil {
		t.Fatal(err)
	}
	if !equality.Semantic.DeepEqual(after.Spec.Inbox, closed.Spec.Inbox) {
		t.Fatalf("the closed helper's inbox changed: %+v", after.Spec.Inbox)
	}
}

// ownerWorkloadRows are the owner's key doing what her key is refused on
// workloads; run by TestOwnerKeyKeepsWorking.
func ownerWorkloadRows(ctx context.Context, r *memberRig) []struct {
	name string
	do   func() error
} {
	return []struct {
		name string
		do   func() error
	}{
		{"scale the owner's helper", func() error {
			d := &appsv1.Deployment{}
			if err := r.admin.Get(ctx, key("owners-agent"), d); err != nil {
				return err
			}
			d.Spec.Replicas = ptrTo(int32(0))
			return r.admin.Update(ctx, d)
		}},
		{"open a shell in her helper", func() error {
			err := connect(ctx, r.adminCS, hersPod, "exec")
			if err != nil && strings.Contains(err.Error(), "denied request") {
				return err
			}
			return nil
		}},
		{"start a helper with the gateway off", func() error {
			cm := &corev1.ConfigMap{}
			if err := r.admin.Get(ctx, key(settings.Name), cm); err != nil {
				return err
			}
			cm.Data[settings.KeyModelGateway] = ""
			if err := r.admin.Update(ctx, cm); err != nil {
				return err
			}
			_, err := r.adminStore.Create(ctx, sessions.CreateOpts{Name: "owners2", Task: "t"})
			return err
		}},
		{"delete the owner's helper's Deployment", func() error {
			return r.admin.Delete(ctx, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: "owners-agent"}})
		}},
	}
}
