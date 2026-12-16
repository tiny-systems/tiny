package v1alpha1

import (
	"os"
	"path/filepath"
	"testing"

	"sigs.k8s.io/yaml"
)

// TestRequestCRDValidation reads the generated CRD: the caps on a
// request's title, its messages and the thread length live in the schema,
// so the API server enforces them for every client.
func TestRequestCRDValidation(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "config", "crd", "bases", "agents.tinysystems.io_requests.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var crd map[string]any
	if err := yaml.Unmarshal(raw, &crd); err != nil {
		t.Fatal(err)
	}
	version := dig(t, crd, "spec", "versions").([]any)[0].(map[string]any)
	root := dig(t, version, "schema", "openAPIV3Schema", "properties").(map[string]any)

	if got := dig(t, root, "spec", "properties", "title", "maxLength"); got != float64(200) {
		t.Errorf("spec.title maxLength = %v, want 200", got)
	}
	if got := dig(t, root, "spec", "properties", "title", "minLength"); got != float64(1) {
		t.Errorf("spec.title minLength = %v, want 1", got)
	}
	msgs := dig(t, root, "status", "properties", "messages")
	if got := dig(t, msgs, "maxItems"); got != float64(200) {
		t.Errorf("status.messages maxItems = %v, want 200", got)
	}
	if got := dig(t, msgs, "items", "properties", "text", "maxLength"); got != float64(4000) {
		t.Errorf("message text maxLength = %v, want 4000", got)
	}
	if _, ok := version["subresources"].(map[string]any)["status"]; !ok {
		t.Error("status subresource missing")
	}
}

func dig(t *testing.T, v any, path ...string) any {
	t.Helper()
	for _, p := range path {
		m, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("no map at %q", p)
		}
		if v, ok = m[p]; !ok {
			t.Fatalf("missing %q", p)
		}
	}
	return v
}
