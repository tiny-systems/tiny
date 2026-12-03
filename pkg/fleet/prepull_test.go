package fleet

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/tiny-systems/tiny/internal/kube"
	"github.com/tiny-systems/tiny/internal/sessions"
	"github.com/tiny-systems/tiny/internal/workload"
)

func readyNode(name string, images ...string) *corev1.Node {
	n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name},
		Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}}
	for _, img := range images {
		n.Status.Images = append(n.Status.Images, corev1.ContainerImage{Names: []string{img}})
	}
	return n
}

// Only machines missing the release's images get a download job, one
// each, and asking again starts nothing new.
func TestPrepullFetchesWhatAMachineLacks(t *testing.T) {
	workload.DefaultImageTag = "0.19.40"
	t.Cleanup(func() { workload.DefaultImageTag = "main" })
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, batchv1.AddToScheme} {
		if err := add(s); err != nil {
			t.Fatal(err)
		}
	}
	agent := workload.DefaultAgentImage()
	kc := clientfake.NewClientBuilder().WithScheme(s).WithStatusSubresource(&batchv1.Job{}).WithObjects(
		readyNode("has-all", agent, "docker.io/library/busybox:1.36"),
		readyNode("old", "ghcr.io/tiny-systems/agent:0.19.39", "docker.io/library/busybox:1.36"),
		readyNode("empty"),
	).Build()
	c := &Client{Store: &sessions.Store{Kube: &kube.Client{Client: kc, Namespace: "agents"}}}

	got, err := c.Prepull(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	byNode := map[string]string{}
	for _, p := range got {
		byNode[p.Node] = strings.Join(p.Images, ",")
	}
	if len(byNode) != 2 || byNode["old"] != agent || byNode["empty"] != "busybox:1.36,"+agent {
		t.Fatalf("prepulling %v", byNode)
	}
	jobs := &batchv1.JobList{}
	if err := kc.List(t.Context(), jobs); err != nil || len(jobs.Items) != 2 {
		t.Fatalf("jobs %d %v", len(jobs.Items), err)
	}
	pod := jobs.Items[0].Spec.Template.Spec
	if pod.NodeName == "" || pod.RestartPolicy != corev1.RestartPolicyNever ||
		*pod.AutomountServiceAccountToken {
		t.Fatalf("pod %+v", pod)
	}
	if sc := pod.Containers[0].SecurityContext; !*sc.RunAsNonRoot || *sc.AllowPrivilegeEscalation {
		t.Fatalf("security %+v", sc)
	}
	if _, err := c.Prepull(t.Context()); err != nil {
		t.Fatalf("asking again: %v", err)
	}
	if err := kc.List(t.Context(), jobs); err != nil || len(jobs.Items) != 2 {
		t.Fatalf("asking again made jobs: %d", len(jobs.Items))
	}
	if running, _ := c.PrepullsRunning(t.Context()); len(running) != 2 {
		t.Fatalf("running %v", running)
	}

	// A finished job counts as done before the machine's list catches up.
	for i := range jobs.Items {
		j := &jobs.Items[i]
		j.Status.Succeeded = 1
		if err := kc.Status().Update(t.Context(), j); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := c.Prepull(t.Context()); len(got) != 0 {
		t.Fatalf("finished downloads still reported: %v", got)
	}
	if running, _ := c.PrepullsRunning(t.Context()); len(running) != 0 {
		t.Fatalf("finished downloads still running: %v", running)
	}

	// A :main image is fetched on every start anyway: nothing to do.
	workload.DefaultImageTag = "main"
	node := readyNode("n", "docker.io/library/busybox:1.36")
	kc2 := clientfake.NewClientBuilder().WithScheme(s).WithObjects(node).Build()
	c2 := &Client{Store: &sessions.Store{Kube: &kube.Client{Client: kc2, Namespace: "agents"}}}
	if got, _ := c2.Prepull(t.Context()); len(got) != 0 {
		t.Fatalf(":main prepulled %v", got)
	}
}

// The size is the layers of the image for the machine's architecture,
// fetched with the anonymous token the registry's challenge points at.
func TestImageSizeReadsTheRegistry(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token":
			if r.URL.Query().Get("scope") != "repository:tiny-systems/agent:pull" {
				http.Error(w, "scope", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"token": "t"})
		case r.Header.Get("Authorization") != "Bearer t":
			w.Header().Set("WWW-Authenticate",
				`Bearer realm="`+srv.URL+`/token",service="test",scope="repository:tiny-systems/agent:pull"`)
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/v2/tiny-systems/agent/manifests/1.0":
			_, _ = w.Write([]byte(`{"mediaType":"` + mediaOCIIndex + `","manifests":[
				{"digest":"sha256:arm","platform":{"os":"linux","architecture":"arm64"}},
				{"digest":"sha256:amd","platform":{"os":"linux","architecture":"amd64"}}]}`))
		case r.URL.Path == "/v2/tiny-systems/agent/manifests/sha256:amd":
			_, _ = w.Write([]byte(`{"config":{"size":1000},"layers":[{"size":600000000},{"size":12000000}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	reg := &registry{hc: srv.Client(), base: srv.URL, repo: "tiny-systems/agent"}
	n, err := reg.size(t.Context(), "1.0", "amd64")
	if err != nil || n != 612001000 {
		t.Fatalf("size %d %v", n, err)
	}
	if got := HumanSize(n); got != "612 MB" {
		t.Fatalf("human %q", got)
	}
	other := &registry{hc: srv.Client(), base: srv.URL, repo: "tiny-systems/agent"}
	if _, err := other.size(t.Context(), "1.0", "riscv64"); err == nil {
		t.Fatal("an architecture the image lacks gave a size")
	}
}

func TestImageRef(t *testing.T) {
	for img, want := range map[string]string{
		"ghcr.io/tiny-systems/agent:0.19.39": "ghcr.io tiny-systems/agent 0.19.39",
		"busybox:1.36":                       "registry-1.docker.io library/busybox 1.36",
		"localhost:5000/x":                   "localhost:5000 x latest",
		"ghcr.io/a/b@sha256:abc":             "ghcr.io a/b sha256:abc",
	} {
		h, r, ref := imageRef(img)
		if got := h + " " + r + " " + ref; got != want {
			t.Errorf("%s: %q, want %q", img, got, want)
		}
	}
}
