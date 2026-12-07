package runtimeinstall

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func namespaceWith(ann map[string]string) *unstructured.Unstructured {
	ns := &unstructured.Unstructured{}
	ns.SetAPIVersion("v1")
	ns.SetKind("Namespace")
	ns.SetName("agents")
	ns.SetAnnotations(ann)
	return ns
}

func TestManifestHashIsStable(t *testing.T) {
	a, b := ManifestHash(), ManifestHash()
	if a == "" || a != b {
		t.Fatalf("ManifestHash() = %q then %q, want the same non-empty value", a, b)
	}
}

// The stamp Apply leaves on the namespace is what Outdated compares
// against; a namespace stamped by this binary is current.
func TestReadStampFindsWhatApplyWrites(t *testing.T) {
	ns := namespaceWith(stampAnnotations("0.19.45"))
	s, ok := ReadStamp(context.Background(), fakeKube(ns))
	if !ok || s.Hash != ManifestHash() || s.Version != "0.19.45" {
		t.Fatalf("ReadStamp = %+v, %v; want this binary's hash and 0.19.45", s, ok)
	}
}

func TestReadStampUnknownWithoutNamespace(t *testing.T) {
	if _, ok := ReadStamp(context.Background(), fakeKube()); ok {
		t.Fatal("ReadStamp ok without a readable namespace; want unknown")
	}
}

func TestOutdated(t *testing.T) {
	cur := ManifestHash()
	for _, tc := range []struct {
		name  string
		stamp Stamp
		self  string
		want  bool
	}{
		{"never stamped: installed before stamps existed", Stamp{}, "0.19.45", true},
		{"same manifests", Stamp{Hash: cur, Version: "0.19.40"}, "0.19.45", false},
		{"older release", Stamp{Hash: "old", Version: "0.19.44"}, "0.19.45", true},
		{"newer release: never offer a downgrade", Stamp{Hash: "new", Version: "0.19.50"}, "0.19.45", false},
		{"v prefix on either side", Stamp{Hash: "old", Version: "v0.19.44"}, "v0.19.45", true},
		{"dev build: manifests differ", Stamp{Hash: "old", Version: "0.19.44"}, "", true},
		{"stamped by a dev build", Stamp{Hash: "old"}, "0.19.45", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := outdated(tc.stamp, tc.self); got != tc.want {
				t.Fatalf("outdated(%+v, %q) = %v, want %v", tc.stamp, tc.self, got, tc.want)
			}
		})
	}
}
