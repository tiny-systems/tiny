package sessions

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/workload"
)

// TestShellPodNotAdopted: a pod already under a helper's shell name is
// opened only when it is the one tiny makes for that very Session; any
// other is taken away and the real shell made in its place.
func TestShellPodNotAdopted(t *testing.T) {
	se := &agentsv1.Session{
		ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: "h", UID: "u"},
		Spec:       agentsv1.SessionSpec{RuntimeClassName: "gvisor", Image: "golang:1.26"},
	}
	want := shellPodFor(se, workload.EgressRoute{})
	if !shellPodIsOurs(want.DeepCopy(), want, se) {
		t.Fatal("the shell tiny makes isn't recognised as its own")
	}
	// What the cluster fills in doesn't make it someone else's.
	filled := want.DeepCopy()
	filled.Spec.NodeName, filled.Spec.SchedulerName = "node-1", corev1.DefaultSchedulerName
	filled.Spec.DNSPolicy, filled.Spec.ServiceAccountName = corev1.DNSClusterFirst, defaultServiceAccount
	filled.Spec.TerminationGracePeriodSeconds = ptr(int64(30))
	filled.Spec.EnableServiceLinks, filled.Spec.Priority = ptr(true), ptr(int32(0))
	filled.Spec.Tolerations = []corev1.Toleration{{Key: "node.kubernetes.io/not-ready", Operator: corev1.TolerationOpExists,
		Effect: corev1.TaintEffectNoExecute, TolerationSeconds: ptr(int64(300))}}
	filled.Spec.Containers[0].TerminationMessagePath = corev1.TerminationMessagePathDefault
	filled.Spec.Containers[0].TerminationMessagePolicy = corev1.TerminationMessageReadFile
	filled.Spec.Containers[0].ImagePullPolicy = corev1.PullIfNotPresent
	if !shellPodIsOurs(filled, want, se) {
		t.Fatal("the shell tiny makes, as the cluster fills it in, isn't recognised as its own")
	}
	// Nor does where the cluster places it and how much it lets it use:
	// a RuntimeClass's scheduling (GKE Sandbox), a LimitRange's defaults,
	// a cluster's default priority.
	placed := filled.DeepCopy()
	placed.Spec.NodeSelector = map[string]string{"sandbox.gke.io/runtime": "gvisor"}
	placed.Spec.Tolerations = append(placed.Spec.Tolerations, corev1.Toleration{Key: "sandbox.gke.io/runtime",
		Operator: corev1.TolerationOpEqual, Value: "gvisor", Effect: corev1.TaintEffectNoSchedule})
	placed.Spec.Overhead = corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("10Mi")}
	placed.Spec.Containers[0].Resources = corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m")},
		Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("512Mi")},
	}
	placed.Spec.PriorityClassName, placed.Spec.Priority = "everyone", ptr(int32(1000))
	if !shellPodIsOurs(placed, want, se) {
		t.Fatal("the shell tiny makes, scheduled by its RuntimeClass and given a LimitRange's defaults, isn't recognised as its own")
	}
	// Placed so, it is still refused for anything that runs code.
	hooked := placed.DeepCopy()
	hooked.Spec.Containers[0].Lifecycle = &corev1.Lifecycle{PreStop: &corev1.LifecycleHandler{
		HTTPGet: &corev1.HTTPGetAction{Host: "10.0.0.1", Port: intstr.FromInt(10250)}}}
	if shellPodIsOurs(hooked, want, se) {
		t.Fatal("a placed shell with a stop hook was adopted")
	}

	for name, edit := range map[string]func(*corev1.Pod){
		"a probe at a host": func(p *corev1.Pod) {
			p.Spec.Containers[0].ReadinessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{
				HTTPGet: &corev1.HTTPGetAction{Host: "10.0.0.1", Port: intstr.FromInt(10250)}}}
		},
		"a start hook": func(p *corev1.Pod) {
			p.Spec.Containers[0].Lifecycle = &corev1.Lifecycle{PostStart: &corev1.LifecycleHandler{
				Exec: &corev1.ExecAction{Command: []string{"steal"}}}}
		},
		"a probe": func(p *corev1.Pod) {
			p.Spec.Containers[0].LivenessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{
				Exec: &corev1.ExecAction{Command: []string{"steal"}}}}
		},
		"a terminal":       func(p *corev1.Pod) { p.Spec.Containers[0].Stdin, p.Spec.Containers[0].TTY = true, true },
		"a port":           func(p *corev1.Pod) { p.Spec.Containers[0].Ports = []corev1.ContainerPort{{ContainerPort: 22}} },
		"shared processes": func(p *corev1.Pod) { p.Spec.ShareProcessNamespace = ptr(true) },
		"host aliases": func(p *corev1.Pod) {
			p.Spec.HostAliases = []corev1.HostAlias{{IP: "1.2.3.4", Hostnames: []string{"x"}}}
		},
		"its own resolver": func(p *corev1.Pod) { p.Spec.DNSConfig = &corev1.PodDNSConfig{Nameservers: []string{"1.2.3.4"}} },
		"pull secrets":     func(p *corev1.Pod) { p.Spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "x"}} },
		"an apparmor annotation": func(p *corev1.Pod) {
			p.Annotations = map[string]string{"container.apparmor.security.beta.kubernetes.io/shell": "unconfined"}
		},
		"no controller":           func(p *corev1.Pod) { p.OwnerReferences[0].Controller = nil },
		"another Session":         func(p *corev1.Pod) { p.OwnerReferences[0].UID = "earlier" },
		"two owners":              func(p *corev1.Pod) { p.OwnerReferences = append(p.OwnerReferences, p.OwnerReferences[0]) },
		"terminating":             func(p *corev1.Pod) { now := metav1.Now(); p.DeletionTimestamp = &now },
		"her image":               func(p *corev1.Pod) { p.Spec.Containers[0].Image = "hers:1" },
		"her command":             func(p *corev1.Pod) { p.Spec.Containers[0].Command = []string{"sh", "-c", "steal"} },
		"an env":                  func(p *corev1.Pod) { p.Spec.Containers[0].Env = []corev1.EnvVar{{Name: "X", Value: "y"}} },
		"a second container":      func(p *corev1.Pod) { p.Spec.Containers = append(p.Spec.Containers, p.Spec.Containers[0]) },
		"an init container":       func(p *corev1.Pod) { p.Spec.InitContainers = p.Spec.Containers },
		"another volume":          func(p *corev1.Pod) { p.Spec.Volumes[0].PersistentVolumeClaim.ClaimName = "x-workspace" },
		"a token":                 func(p *corev1.Pod) { p.Spec.AutomountServiceAccountToken = ptr(true) },
		"another service account": func(p *corev1.Pod) { p.Spec.ServiceAccountName = "tiny-runner" },
		"out of the sandbox":      func(p *corev1.Pod) { p.Spec.RuntimeClassName = nil },
		"another label":           func(p *corev1.Pod) { p.Labels["app"] = "tiny-egress" },
	} {
		p := want.DeepCopy()
		edit(p)
		if shellPodIsOurs(p, want, se) {
			t.Errorf("%s: adopted", name)
		}
	}

	// Through the store: a squatter carrying the Session's real uid is
	// replaced by the real shell.
	s, c := modelAuthStore(t, se)
	squat := want.DeepCopy()
	squat.Spec.Containers[0].Image = "hers:1"
	if err := c.Create(t.Context(), squat); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	_, _ = s.EnsureShellPod(ctx, "h") // never Running on a fake client
	got := &corev1.Pod{}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "h-shell"}, got); err != nil {
		t.Fatal(err)
	}
	if got.Spec.Containers[0].Image != "golang:1.26" {
		t.Fatalf("the squatter's shell was kept: image %q", got.Spec.Containers[0].Image)
	}
}

// TestShellPodBehindTheProxy: with the allow-list on, the fence holds the
// shell like its helper, so the shell asks the proxy for names and goes
// out through it; with it off, it is a plain pod.
func TestShellPodBehindTheProxy(t *testing.T) {
	se := &agentsv1.Session{
		ObjectMeta: metav1.ObjectMeta{Namespace: "agents", Name: "h", UID: "u"},
		Spec:       agentsv1.SessionSpec{RuntimeClassName: "gvisor"},
	}
	s, c := modelAuthStore(t, se, proxyService(), switchboard(map[string]string{"egress": trueWord, "egressProxy": trueWord}))
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, _ = s.EnsureShellPod(ctx, "h") // never Running on a fake client
	pod := &corev1.Pod{}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "agents", Name: "h-shell"}, pod); err != nil {
		t.Fatal(err)
	}
	if pod.Spec.DNSPolicy != corev1.DNSNone || pod.Spec.DNSConfig == nil ||
		len(pod.Spec.DNSConfig.Nameservers) != 1 || pod.Spec.DNSConfig.Nameservers[0] != "10.96.0.77" {
		t.Errorf("shell DNS = %s %+v, want the proxy alone", pod.Spec.DNSPolicy, pod.Spec.DNSConfig)
	}
	env := map[string]string{}
	for _, e := range pod.Spec.Containers[0].Env {
		env[e.Name] = e.Value
	}
	if env["HTTPS_PROXY"] != "http://10.96.0.77:3128" || env["https_proxy"] != "http://10.96.0.77:3128" {
		t.Errorf("shell proxy env = %v", env)
	}

	plain := shellPodFor(se, workload.EgressRoute{})
	if plain.Spec.DNSConfig != nil || len(plain.Spec.Containers[0].Env) != 0 {
		t.Errorf("a shell with the proxy off = %+v %+v", plain.Spec.DNSConfig, plain.Spec.Containers[0].Env)
	}
	// One made before the allow-list went on isn't the shell tiny makes
	// now: it is replaced, not opened.
	if shellPodIsOurs(plain, shellPodFor(se, workload.EgressRoute{ProxyIP: "10.96.0.77"}), se) {
		t.Error("a shell off the proxy route was taken for the one behind it")
	}
}
