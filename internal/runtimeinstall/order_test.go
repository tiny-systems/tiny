package runtimeinstall

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// The scale right is only safe beside the policy that narrows it, so the
// policy goes first: a cluster that refuses it never gets the bare right.
func TestPolicyBeforeRole(t *testing.T) {
	obj := func(kind string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{}
		u.SetKind(kind)
		return u
	}
	objs := []*unstructured.Unstructured{obj("ServiceAccount"), obj("Role"), obj("RoleBinding"),
		obj("ValidatingAdmissionPolicy"), obj("ValidatingAdmissionPolicyBinding")}
	sortForApply(objs)
	kinds := make([]string, 0, len(objs))
	for _, o := range objs {
		kinds = append(kinds, o.GetKind())
	}
	want := []string{"ValidatingAdmissionPolicy", "ValidatingAdmissionPolicyBinding", "ServiceAccount", "Role", "RoleBinding"}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("apply order %v, want %v", kinds, want)
		}
	}
}
