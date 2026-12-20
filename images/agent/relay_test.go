package main

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// With the relay set (a helper whose token is in its sidecar only),
// tiny-notify calls the sidecar on the API's own paths and sends no
// token: it has none.
func TestKubeAPIUsesRelay(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if h := r.Header.Get("Authorization"); h != "" {
			t.Errorf("%s %s sent Authorization %q", r.Method, r.URL.Path, h)
		}
		paths = append(paths, r.Method+" "+r.URL.Path)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	t.Setenv("TINY_SESSION_NAME", "s-a")
	t.Setenv("TINY_KUBE_RELAY", srv.URL+"/kube")
	t.Setenv("TINY_NAMESPACE", "bp")
	t.Setenv("KUBERNETES_SERVICE_HOST", "")

	api, ok := newKubeAPI()
	if !ok {
		t.Fatal("no API with the relay set")
	}
	resp, err := api.do(http.MethodGet, api.sessionURL(), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if err := api.setAsleep(true); err != nil {
		t.Fatal(err)
	}
	if err := api.scaleToZero(); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"GET /kube/apis/agents.tinysystems.io/v1alpha1/namespaces/bp/sessions/s-a",
		"PATCH /kube/apis/agents.tinysystems.io/v1alpha1/namespaces/bp/sessions/s-a/status",
		"PATCH /kube/apis/apps/v1/namespaces/bp/deployments/s-a-agent/scale",
	}
	mu.Lock()
	defer mu.Unlock()
	if len(paths) != len(want) {
		t.Fatalf("calls %v, want %v", paths, want)
	}
	for i := range want {
		if paths[i] != want[i] {
			t.Errorf("call %d = %q, want %q", i, paths[i], want[i])
		}
	}
}

// Without the relay (a pod template from before it), tiny-notify reads
// the cluster's token as it always has; with none mounted it has no API.
func TestKubeAPIWithoutRelayNeedsAToken(t *testing.T) {
	t.Setenv("TINY_SESSION_NAME", "s-a")
	t.Setenv("TINY_KUBE_RELAY", "")
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	if _, ok := newKubeAPI(); ok {
		t.Fatal("an API without the relay and without a token")
	}
}
