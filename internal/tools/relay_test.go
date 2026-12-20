package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	tinyv1 "github.com/tiny-systems/tiny/api/v1alpha1"
)

const relayNS = "agents"

// relayServer is the sidecar of session "me" (owner m), with a peer of the
// same owner and "other" of another (y), each with its Deployment.
func relayServer(t *testing.T) (*Server, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{tinyv1.AddToScheme, appsv1.AddToScheme, corev1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	objs := make([]client.Object, 0, 8)
	// Pods of "me" at a loopback and a pod address, labelled as it: what a
	// standalone serve would go by.
	for name, ip := range map[string]string{"me-agent-6d4f9c7b8-aaaaa": "127.0.0.1", "me-agent-6d4f9c7b8-bbbbb": "10.42.0.7"} {
		objs = append(objs, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: relayNS,
			Labels: map[string]string{SessionLabel: "me"}}, Status: corev1.PodStatus{PodIP: ip}})
	}
	for name, owner := range map[string]string{"me": "m", "peer": "m", "other": "y"} {
		objs = append(objs,
			&tinyv1.Session{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: relayNS},
				Spec: tinyv1.SessionSpec{Task: "t", Owner: owner}},
			&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: name + "-agent", Namespace: relayNS},
				Spec: appsv1.DeploymentSpec{Replicas: new(int32(1))}})
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).
		WithStatusSubresource(&tinyv1.Session{}).Build()
	t.Setenv("TINY_SESSION_NAME", "me")
	return &Server{Client: c, Namespace: relayNS}, c
}

const sessionsPath = "/kube/apis/agents.tinysystems.io/v1alpha1/namespaces/" + relayNS + "/sessions"

func relayDo(t *testing.T, s *Server, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:40000"
	if body != "" {
		req.Header.Set("Content-Type", "application/merge-patch+json")
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	return w
}

func forbidden(t *testing.T, what string, w *httptest.ResponseRecorder) {
	t.Helper()
	if w.Code != http.StatusForbidden {
		t.Errorf("%s: %d %s, want 403", what, w.Code, w.Body)
		return
	}
	var st metav1.Status
	if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil || st.Kind != "Status" || st.Code != http.StatusForbidden {
		t.Errorf("%s: body %s isn't a Status", what, w.Body)
	}
}

// The agent's calls, through the sidecar: it reads its own owner's
// helpers only, writes its own status and puts only itself to sleep.
func TestRelayKeepsToItsOwner(t *testing.T) {
	s, c := relayServer(t)

	w := relayDo(t, s, http.MethodGet, sessionsPath, "")
	var list tinyv1.SessionList
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &list) != nil {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	names := map[string]bool{}
	for _, it := range list.Items {
		names[it.Name] = true
	}
	if len(names) != 2 || !names["me"] || !names["peer"] {
		t.Errorf("list = %v, want me and peer", names)
	}

	for _, n := range []string{"me", "peer"} {
		if w := relayDo(t, s, http.MethodGet, sessionsPath+"/"+n, ""); w.Code != http.StatusOK ||
			!strings.Contains(w.Body.String(), `"name":"`+n+`"`) {
			t.Errorf("get %s: %d %s", n, w.Code, w.Body)
		}
	}
	forbidden(t, "get another owner's", relayDo(t, s, http.MethodGet, sessionsPath+"/other", ""))
	// A seat learns its run's lead is gone from a 404, as from the API.
	if w := relayDo(t, s, http.MethodGet, sessionsPath+"/ghost", ""); w.Code != http.StatusNotFound {
		t.Errorf("get one that isn't there: %d %s", w.Code, w.Body)
	}

	if w := relayDo(t, s, http.MethodPatch, sessionsPath+"/me/status", `{"status":{"asleep":true}}`); w.Code != http.StatusOK {
		t.Fatalf("patch my status: %d %s", w.Code, w.Body)
	}
	var me tinyv1.Session
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: relayNS, Name: "me"}, &me); err != nil || !me.Status.Asleep {
		t.Errorf("my status wasn't written: %+v %v", me.Status, err)
	}
	forbidden(t, "patch a peer's status", relayDo(t, s, http.MethodPatch, sessionsPath+"/peer/status", `{"status":{"asleep":true}}`))
	forbidden(t, "patch my spec", relayDo(t, s, http.MethodPatch, sessionsPath+"/me", `{"spec":{"owner":"y"}}`))
	forbidden(t, "put my status", relayDo(t, s, http.MethodPut, sessionsPath+"/me/status", `{}`))

	for _, path := range []string{sessionsPath + "/me", sessionsPath + "/peer", sessionsPath, "/kube/api/v1/namespaces/agents/pods/x"} {
		forbidden(t, "delete "+path, relayDo(t, s, http.MethodDelete, path, ""))
	}
	forbidden(t, "read secrets", relayDo(t, s, http.MethodGet, "/kube/api/v1/namespaces/agents/secrets", ""))
	forbidden(t, "another namespace", relayDo(t, s, http.MethodGet,
		"/kube/apis/agents.tinysystems.io/v1alpha1/namespaces/kube-system/sessions", ""))
	if w := relayDo(t, s, http.MethodGet, sessionsPath+"/me/../other", ""); w.Code/100 == 2 || strings.Contains(w.Body.String(), `"owner"`) {
		t.Errorf("a dotted path: %d %s", w.Code, w.Body)
	}

	scale := "/kube/apis/apps/v1/namespaces/" + relayNS + "/deployments/"
	forbidden(t, "scale a peer", relayDo(t, s, http.MethodPatch, scale+"peer-agent/scale", `{"spec":{"replicas":0}}`))
	forbidden(t, "patch my Deployment", relayDo(t, s, http.MethodPatch, scale+"me-agent", `{"spec":{"replicas":0}}`))
	forbidden(t, "scale with more than replicas", relayDo(t, s, http.MethodPatch, scale+"me-agent/scale",
		`{"spec":{"replicas":0},"metadata":{"labels":{"a":"b"}}}`))
	if w := relayDo(t, s, http.MethodPatch, scale+"me-agent/scale", `{"spec":{"replicas":0}}`); w.Code != http.StatusOK {
		t.Fatalf("scale myself: %d %s", w.Code, w.Body)
	}
	var d appsv1.Deployment
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: relayNS, Name: "me-agent"}, &d); err != nil ||
		d.Spec.Replicas == nil || *d.Spec.Replicas != 0 {
		t.Errorf("I'm not asleep: %v %v", d.Spec.Replicas, err)
	}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: relayNS, Name: "peer-agent"}, &d); err != nil ||
		*d.Spec.Replicas != 1 {
		t.Errorf("the peer was scaled: %v %v", d.Spec.Replicas, err)
	}
}

// A helper with no owner (from before owners) sees only others with none.
func TestRelayEmptyOwnerMatchesOnlyEmpty(t *testing.T) {
	s, c := relayServer(t)
	for _, n := range []string{"me", "peer"} {
		se := &tinyv1.Session{}
		if err := c.Get(context.Background(), client.ObjectKey{Namespace: relayNS, Name: n}, se); err != nil {
			t.Fatal(err)
		}
		if n == "me" {
			se.Spec.Owner = ""
		}
		if err := c.Update(context.Background(), se); err != nil {
			t.Fatal(err)
		}
	}
	forbidden(t, "an owned helper", relayDo(t, s, http.MethodGet, sessionsPath+"/peer", ""))
	w := relayDo(t, s, http.MethodGet, sessionsPath, "")
	var list tinyv1.SessionList
	if json.Unmarshal(w.Body.Bytes(), &list) != nil || len(list.Items) != 1 || list.Items[0].Name != "me" {
		t.Errorf("list = %s", w.Body)
	}
}

// The relay serves a helper's own pod only: not a standalone serve (no
// session of its own, callers known by address), and not a caller from
// another address.
func TestRelayOnlyInItsOwnPod(t *testing.T) {
	s, _ := relayServer(t)
	req := httptest.NewRequest(http.MethodGet, sessionsPath+"/me", nil)
	req.RemoteAddr = "10.42.0.7:40000"
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	forbidden(t, "a caller from another pod", w)

	t.Setenv("TINY_SESSION_NAME", "")
	forbidden(t, "a standalone serve", relayDo(t, s, http.MethodGet, sessionsPath, ""))
	forbidden(t, "a standalone serve's scale", relayDo(t, s, http.MethodPatch,
		"/kube/apis/apps/v1/namespaces/"+relayNS+"/deployments/me-agent/scale", `{"spec":{"replicas":5}}`))
}

// A status write is a merge patch of at most 1 MiB.
func TestRelayStatusBody(t *testing.T) {
	s, _ := relayServer(t)
	req := httptest.NewRequest(http.MethodPatch, sessionsPath+"/me/status", strings.NewReader(`{"status":{}}`))
	req.RemoteAddr = "127.0.0.1:40000"
	req.Header.Set("Content-Type", "application/json-patch+json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	forbidden(t, "a JSON patch", w)

	big := `{"status":{"title":"` + strings.Repeat("x", relayBodyMax) + `"}}`
	if w := relayDo(t, s, http.MethodPatch, sessionsPath+"/me/status", big); w.Code != http.StatusBadRequest {
		t.Errorf("an oversized body: %d", w.Code)
	}
}
