package workload

import (
	"context"
	"fmt"
	"reflect"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/tiny-systems/tiny/internal/settings"
)

// EgressRoute is how a namespace's sessions reach the outside: through
// the egress proxy at ProxyIP, or (empty) directly.
type EgressRoute struct{ ProxyIP string }

// CurrentEgress reads the route a session built now would get. A failed
// read is returned, not taken as "no proxy": a pod rewritten without its
// proxy is cut off by the namespace's policy.
func CurrentEgress(ctx context.Context, c client.Client, ns string) (EgressRoute, error) {
	cfg, err := settings.Load(ctx, c, ns)
	if err != nil {
		return EgressRoute{}, fmt.Errorf("read configmap %s/%s: %w", ns, settings.Name, err)
	}
	if !cfg.EgressProxy {
		return EgressRoute{}, nil
	}
	ip, err := serviceIP(ctx, c, ns, egressService)
	if err != nil {
		return EgressRoute{}, err
	}
	return EgressRoute{ProxyIP: ip}, nil
}

// RefreshEgress points an existing session's pod template at the route
// its namespace uses now. A helper keeps the template it was created
// with, so one made before the allow-list was switched on has no proxy
// and is cut off by the fence (every model call fails with EAI_AGAIN);
// one made before it was switched off still asks a proxy that is gone.
// Only the proxy variables (on containers that carry them) and the pod's
// DNS change. Reports whether anything changed.
func RefreshEgress(route EgressRoute, ns string, pod *corev1.PodSpec) bool {
	proxyEnv := ""
	if route.ProxyIP != "" {
		proxyEnv = fmt.Sprintf("http://%s:%d", route.ProxyIP, 3128)
	}
	want := map[string]string{}
	for _, v := range proxyVars(proxyEnv, route.ProxyIP) {
		want[v.Name] = v.Value
	}
	changed := false
	fix := func(cs []corev1.Container) {
		for i := range cs {
			env := cs[i].Env
			if !hasEnv(env, envHTTPSProxy) {
				continue
			}
			for j := range env {
				if v, ok := want[env[j].Name]; ok && env[j].ValueFrom == nil && env[j].Value != v {
					env[j].Value, changed = v, true
				}
			}
		}
	}
	fix(pod.InitContainers)
	fix(pod.Containers)

	dns := corev1.PodSpec{DNSPolicy: corev1.DNSClusterFirst}
	proxyDNS(&dns, ns, route.ProxyIP)
	policy := pod.DNSPolicy
	if policy == "" {
		policy = corev1.DNSClusterFirst
	}
	if policy != dns.DNSPolicy || !reflect.DeepEqual(pod.DNSConfig, dns.DNSConfig) {
		pod.DNSPolicy, pod.DNSConfig, changed = dns.DNSPolicy, dns.DNSConfig, true
	}
	return changed
}

// envHTTPSProxy marks a container that talks to the outside.
const envHTTPSProxy = "HTTPS_PROXY"

func hasEnv(env []corev1.EnvVar, name string) bool {
	for _, v := range env {
		if v.Name == name {
			return true
		}
	}
	return false
}

// ShellEgress puts a shell pod on the route its namespace's helpers use:
// with the egress proxy on, the proxy is its only nameserver and the
// proxy variables carry its address. The fence holds shell pods as it
// holds helpers, so a shell made without this reaches nothing outside.
// With the proxy off it changes nothing.
func ShellEgress(route EgressRoute, ns string, pod *corev1.PodSpec) {
	if route.ProxyIP == "" {
		return
	}
	proxyDNS(pod, ns, route.ProxyIP)
	env := proxyVars(fmt.Sprintf("http://%s:%d", route.ProxyIP, 3128), route.ProxyIP)
	for i := range pod.Containers {
		pod.Containers[i].Env = append(pod.Containers[i].Env, env...)
	}
}
