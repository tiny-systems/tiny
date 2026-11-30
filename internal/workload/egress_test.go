package workload

// A helper made before the allow-list was switched on has no proxy and is
// cut off by the fence; one made before it was switched off asks a proxy
// that is gone. RefreshEgress moves either onto the route in force.

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
)

func TestRefreshEgress(t *testing.T) {
	bare := func() *corev1.PodSpec {
		return &corev1.PodSpec{Containers: []corev1.Container{
			{Name: "agent", Env: append(proxyVars("", ""), corev1.EnvVar{Name: "KEEP", Value: "me"})},
			{Name: "sidecar", Env: []corev1.EnvVar{{Name: "OTHER", Value: "x"}}},
		}}
	}
	env := func(p *corev1.PodSpec, name string) string {
		for _, v := range p.Containers[0].Env {
			if v.Name == name {
				return v.Value
			}
		}
		return "<missing>"
	}

	p := bare()
	if !RefreshEgress(EgressRoute{ProxyIP: "10.43.9.9"}, "agents", p) {
		t.Fatal("switching the proxy on changed nothing")
	}
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		if got := env(p, name); got != "http://10.43.9.9:3128" {
			t.Fatalf("%s = %q", name, got)
		}
	}
	if env(p, "NO_PROXY") == "" || env(p, "KEEP") != "me" {
		t.Fatalf("NO_PROXY = %q, KEEP = %q", env(p, "NO_PROXY"), env(p, "KEEP"))
	}
	if len(p.Containers[1].Env) != 1 {
		t.Fatalf("a container without proxy variables got them: %v", p.Containers[1].Env)
	}
	if p.DNSPolicy != corev1.DNSNone || p.DNSConfig == nil || p.DNSConfig.Nameservers[0] != "10.43.9.9" {
		t.Fatalf("DNS = %s %+v, want the proxy as resolver", p.DNSPolicy, p.DNSConfig)
	}
	if RefreshEgress(EgressRoute{ProxyIP: "10.43.9.9"}, "agents", p) {
		t.Fatal("a second refresh on the same route reported a change")
	}

	if !RefreshEgress(EgressRoute{}, "agents", p) {
		t.Fatal("switching the proxy off changed nothing")
	}
	if env(p, "HTTPS_PROXY") != "" || env(p, "NO_PROXY") != "" {
		t.Fatalf("proxy left behind: %q %q", env(p, "HTTPS_PROXY"), env(p, "NO_PROXY"))
	}
	if p.DNSPolicy != corev1.DNSClusterFirst || p.DNSConfig != nil {
		t.Fatalf("DNS = %s %+v, want the cluster's", p.DNSPolicy, p.DNSConfig)
	}

	if RefreshEgress(EgressRoute{}, "agents", bare()) {
		t.Fatal("a direct helper on a direct garden reported a change")
	}
}
