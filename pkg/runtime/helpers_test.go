package runtime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/kube"
	"github.com/tiny-systems/tiny/internal/roles"
	"github.com/tiny-systems/tiny/internal/settings"
	"github.com/tiny-systems/tiny/internal/tools"
	"github.com/tiny-systems/tiny/internal/workload"
)

const cardsToOwner = "a helper's cards go to its own owner"

// TestHelperTokenKeepsToItsOwner: s-a's sidecar token (the session's
// service account, with the pod name its bound token carries) makes cards
// for s-a's owner only, writes s-a's status only, and through the relay
// reads only s-a's owner's helpers.
func TestHelperTokenKeepsToItsOwner(t *testing.T) {
	g := startGreenhouse(t)
	ctx := context.Background()
	yuliya := roles.MemberUsername("bp", "yuliya")
	for name, owner := range map[string]string{"s-a": "system:admin", "s-b": "system:admin", "s-c": yuliya} {
		if err := g.admin.Create(ctx, &agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "bp"},
			Spec: agentsv1.SessionSpec{Task: "t", Owner: owner}}); err != nil {
			t.Fatal(err)
		}
	}
	pod := helperPod(t, g, "s-a")
	card := func(session string, for_ ...string) *agentsv1.Question {
		return &agentsv1.Question{ObjectMeta: metav1.ObjectMeta{GenerateName: "q-", Namespace: "bp"},
			Spec: agentsv1.QuestionSpec{Text: "x", Session: agentsv1.SessionRef{Name: session, Kind: "Session"}, For: for_}}
	}
	eventually(t, func() error { return pod.Create(ctx, card("s-a", yuliya), client.DryRunAll) }, cardsToOwner)
	for what, q := range map[string]*agentsv1.Question{
		"a card for someone else":            card("s-a", yuliya),
		"a card for its owner and another":   card("s-a", "system:admin", yuliya),
		"a card for nobody in particular":    card("s-a"),
		"a card in another helper's name":    card("s-b", "system:admin"),
		"a card in another owner's helper's": card("s-c", yuliya),
	} {
		if err := pod.Create(ctx, q, client.DryRunAll); err == nil || !strings.Contains(err.Error(), cardsToOwner) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if err := pod.Create(ctx, card("s-a", "system:admin"), client.DryRunAll); err != nil {
		t.Errorf("a card for its own owner: %v", err)
	}
	// A pod whose Session is gone still speaks only for itself.
	gone := helperPod(t, g, "gone")
	if err := gone.Create(ctx, card("s-a", "system:admin"), client.DryRunAll); err == nil ||
		!strings.Contains(err.Error(), cardsToOwner) {
		t.Errorf("a card in a live helper's name from a gone helper's pod: %v", err)
	}
	if err := gone.Create(ctx, card("gone"), client.DryRunAll); err != nil {
		t.Errorf("a gone helper's card in its own name: %v", err)
	}
	// A helper with no owner yet addresses its cards to nobody.
	if err := g.admin.Create(ctx, &agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Name: "s-u", Namespace: "bp"},
		Spec: agentsv1.SessionSpec{Task: "t"}}); err != nil {
		t.Fatal(err)
	}
	unowned := helperPod(t, g, "s-u")
	eventually(t, func() error { return unowned.Create(ctx, card("s-u", yuliya), client.DryRunAll) }, cardsToOwner)
	if err := unowned.Create(ctx, card("s-u"), client.DryRunAll); err != nil {
		t.Errorf("an unowned helper's unaddressed card: %v", err)
	}
	// tiny init recorded the sidecar every helper here runs.
	cm := &corev1.ConfigMap{}
	if err := g.admin.Get(ctx, key(settings.Name), cm); err != nil {
		t.Fatal(err)
	}
	if got := cm.Data[settings.KeyHelperSidecar]; got != workload.DefaultSidecarImage() {
		t.Errorf("recorded sidecar %q, want %q", got, workload.DefaultSidecarImage())
	}

	// Its own status only.
	write := func(name string) error {
		se := &agentsv1.Session{}
		if err := pod.Get(ctx, key(name), se); err != nil {
			return err
		}
		se.Status.Title = "mine now"
		return pod.Status().Update(ctx, se)
	}
	for _, other := range []string{"s-b", "s-c"} {
		if err := write(other); err == nil || !strings.Contains(err.Error(), "only write its own status") {
			t.Errorf("write %s's status: %v", other, err)
		}
	}

	// The sidecar, on that token: its cards are addressed for it, and the
	// relay reads its owner's helpers only.
	t.Setenv("TINY_SESSION_NAME", "s-a")
	srv := &tools.Server{Client: pod, Namespace: "bp"}
	h := srv.Handler()
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet,
			"/kube/apis/agents.tinysystems.io/v1alpha1/namespaces/bp/sessions"+path, nil)
		req.RemoteAddr = "127.0.0.1:40000"
		h.ServeHTTP(w, req)
		return w
	}
	var list agentsv1.SessionList
	if w := get(""); w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &list) != nil {
		t.Fatalf("list through the relay: %d %s", w.Code, w.Body)
	}
	seen := map[string]bool{}
	for _, it := range list.Items {
		seen[it.Name] = true
	}
	if !seen["s-a"] || !seen["s-b"] || seen["s-c"] {
		t.Errorf("the relay lists %v, want s-a and s-b only", seen)
	}
	if w := get("/s-c"); w.Code != http.StatusForbidden {
		t.Errorf("another owner's helper through the relay: %d %s", w.Code, w.Body)
	}
	if _, err := tools.CardForTest(ctx, srv, "deploy?"); err != nil {
		t.Errorf("ask_human from s-a: %v", err)
	}
}

// helperPod is a client with the token a pod of helper name holds: the
// session's service account, with the pod name its bound token carries.
func helperPod(t *testing.T, g *greenhouse, name string) client.Client {
	t.Helper()
	cfg := rest.CopyConfig(g.cfg)
	cfg.Impersonate = rest.ImpersonationConfig{
		UserName: "system:serviceaccount:bp:tiny-session",
		Groups:   []string{"system:serviceaccounts", "system:serviceaccounts:bp", "system:authenticated"},
		Extra:    map[string][]string{"authentication.kubernetes.io/pod-name": {name + "-agent-6d4f9c7b8-x2k9p"}},
	}
	k, err := kube.NewClientFromConfig(cfg, "bp")
	if err != nil {
		t.Fatal(err)
	}
	return k.Client
}

// helperPodName is a pod of her helper "hers", as the ReplicaSet names it.
func (r *memberRig) helperPodName() string { return r.p("hers") + "-agent-6d4f9c7b8-x2k9p" }

// seedHerPod makes a pod of her helper with an agent and a sidecar, as
// the ReplicaSet would (with the owner's key: none of hers makes it).
func (r *memberRig) seedHerPod(t *testing.T) {
	t.Helper()
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: r.helperPodName()},
		Spec: corev1.PodSpec{ServiceAccountName: "tiny-session", Containers: []corev1.Container{
			{Name: "agent", Image: "busybox"}, {Name: "tiny-mcp", Image: "busybox"}}}}
	if err := r.admin.Create(context.Background(), p); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
}

// connectTo opens exec or attach into one container of a pod.
func connectTo(ctx context.Context, cs kubernetes.Interface, pod, sub, container string) error {
	req := cs.CoreV1().RESTClient().Post().Namespace("bp").Resource("pods").Name(pod).SubResource(sub).
		Param("container", container).Param("stdout", "true")
	if sub == "exec" {
		req = req.Param("command", "true")
	}
	return req.Do(ctx).Error()
}

// narrowX is createX on the template tiny builds now: the API token in the
// sidecar alone, the sidecar run as tiny runs it.
func narrowX(edit func(*appsv1.Deployment)) rowDo {
	return createX(func(d *appsv1.Deployment) {
		spec := &d.Spec.Template.Spec
		workload.NarrowToken(spec)
		for i := range spec.Containers {
			if spec.Containers[i].Name == "tiny-mcp" {
				c := &spec.Containers[i]
				c.Args = []string{"serve", "--addr=127.0.0.1:8080"}
				c.Env = append(c.Env, corev1.EnvVar{Name: "TINY_SESSION_NAME", Value: strings.TrimSuffix(d.Name, "-agent")},
					corev1.EnvVar{Name: "POD_NAMESPACE", ValueFrom: &corev1.EnvVarSource{
						FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.namespace"}}})
			}
		}
		if edit != nil {
			edit(d)
		}
	})
}

func sidecarOf(d *appsv1.Deployment) *corev1.Container {
	for i := range d.Spec.Template.Spec.Containers {
		if d.Spec.Template.Spec.Containers[i].Name == "tiny-mcp" {
			return &d.Spec.Template.Spec.Containers[i]
		}
	}
	return nil
}

var tokenMount = corev1.VolumeMount{Name: workload.APITokenVolume,
	MountPath: "/var/run/secrets/kubernetes.io/serviceaccount", ReadOnly: true}

// apiToken is a projected token for the API server, under name.
func apiToken(name string) corev1.Volume {
	return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
		Sources: []corev1.VolumeProjection{{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Path: "token"}}}}}}
}

// memberTokenRows: the API token tiny gives a helper's sidecar reaches no
// other container, no shell and no program of hers. Run by
// TestMemberKeyFile; the shape they start from is let in by
// TestMemberStartsAHelper.
var memberTokenRows = []struct {
	name string
	do   func(context.Context, *memberRig) error
	want string
}{
	{"give her agent the API token", narrowX(func(d *appsv1.Deployment) {
		agentContainer(d).VolumeMounts = append(agentContainer(d).VolumeMounts, tokenMount)
	}), startsWith},
	{"give an init container the API token", narrowX(func(d *appsv1.Deployment) {
		ic := &d.Spec.Template.Spec.InitContainers[0]
		ic.VolumeMounts = append(ic.VolumeMounts, tokenMount)
	}), startsWith},
	{"mount the API token under another name", narrowX(func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.Volumes = append(d.Spec.Template.Spec.Volumes, apiToken("spare"))
		agentContainer(d).VolumeMounts = append(agentContainer(d).VolumeMounts,
			corev1.VolumeMount{Name: "spare", MountPath: "/spare"})
	}), startsWith},
	{"give her shell the API token", createShellX(func(p *corev1.Pod) {
		p.Spec.ServiceAccountName = "tiny-session"
		p.Spec.Volumes = append(p.Spec.Volumes, apiToken(workload.APITokenVolume))
		p.Spec.Containers[0].VolumeMounts = append(p.Spec.Containers[0].VolumeMounts, tokenMount)
	}), startsWith},
	{"run her own program with the sidecar's token", narrowX(func(d *appsv1.Deployment) {
		sidecarOf(d).Image = "busybox"
	}), startsWith},
	{"run an older sidecar", narrowX(func(d *appsv1.Deployment) {
		sidecarOf(d).Image = "ghcr.io/tiny-systems/controller:0.1.0"
	}), startsWith},
	{"run another program of the sidecar's image", narrowX(func(d *appsv1.Deployment) {
		sidecarOf(d).Command = []string{"/tiny-cli"}
	}), startsWith},
	{"give the sidecar other work", narrowX(func(d *appsv1.Deployment) {
		sidecarOf(d).Args = []string{"serve", "--addr=0.0.0.0:8080"}
	}), startsWith},
	{"point the sidecar at another API server", narrowX(func(d *appsv1.Deployment) {
		sidecarOf(d).Env = append(sidecarOf(d).Env, corev1.EnvVar{Name: "KUBERNETES_SERVICE_HOST", Value: "10.0.0.9"})
	}), startsWith},
	{"have the sidecar speak for someone else's helper", narrowX(func(d *appsv1.Deployment) {
		for i, e := range sidecarOf(d).Env {
			if e.Name == "TINY_SESSION_NAME" {
				sidecarOf(d).Env[i].Value = "owners"
			}
		}
	}), startsWith},
	{"share a disk with the sidecar", narrowX(func(d *appsv1.Deployment) {
		sidecarOf(d).VolumeMounts = append(sidecarOf(d).VolumeMounts, corev1.VolumeMount{Name: "tiny", MountPath: "/tiny"})
	}), startsWith},
	{"look into the sidecar's processes", narrowX(func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.ShareProcessNamespace = ptrTo(true)
	}), startsWith},
	{"take the cluster's token back", narrowX(func(d *appsv1.Deployment) {
		d.Spec.Template.Spec.AutomountServiceAccountToken = nil
	}), startsWith},
	{"take her helper away and leave its pods running", func(ctx context.Context, r *memberRig) error {
		s := &agentsv1.Session{ObjectMeta: metav1.ObjectMeta{Namespace: "bp", Name: r.p("hers")}}
		return r.c.Delete(ctx, s, client.PropagationPolicy(metav1.DeletePropagationOrphan), client.DryRunAll)
	}, "a helper goes with everything it runs"},
	{"open a shell in her helper's sidecar", func(ctx context.Context, r *memberRig) error {
		return connectTo(ctx, r.cs, r.helperPodName(), "exec", "tiny-mcp")
	}, "only the owner can open that"},
	{"attach to her helper's sidecar", func(ctx context.Context, r *memberRig) error {
		return connectTo(ctx, r.cs, r.helperPodName(), "attach", "tiny-mcp")
	}, "only the owner can open that"},
}
