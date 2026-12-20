package runtime

import (
	"os"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// TestCollabInboxRuleCoversEverySpecField: a member may change only the
// inbox of someone else's open helper. The rule lists every other Session
// spec field by name, so a field added to the CRD must be added there too.
func TestCollabInboxRuleCoversEverySpecField(t *testing.T) {
	raw, err := os.ReadFile("../../config/crd/bases/agents.tinysystems.io_sessions.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var crd struct {
		Spec struct {
			Versions []struct {
				Schema struct {
					OpenAPIV3Schema struct {
						Properties map[string]struct {
							Properties map[string]any `json:"properties"`
						} `json:"properties"`
					} `json:"openAPIV3Schema"`
				} `json:"schema"`
			} `json:"versions"`
		} `json:"spec"`
	}
	if err := yaml.Unmarshal(raw, &crd); err != nil {
		t.Fatal(err)
	}
	install, err := os.ReadFile("../../config/install/install.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if len(crd.Spec.Versions) == 0 {
		t.Fatal("the Session CRD has no versions")
	}
	fields := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"].Properties
	if len(fields) < 10 {
		t.Fatalf("read only %d spec fields from the CRD", len(fields))
	}
	for f := range fields {
		if f == "inbox" {
			continue
		}
		if want := "object.spec.?" + f + " == oldObject.spec.?" + f; !strings.Contains(string(install), want) {
			t.Errorf("install.yaml lacks %q: a member could change %s on someone else's open helper", want, f)
		}
	}
}
