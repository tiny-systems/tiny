package fleet

import (
	"context"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/kube"
	"github.com/tiny-systems/tiny/internal/runtimeinstall"
	"github.com/tiny-systems/tiny/internal/settings"
)

// Found is a namespace of a cluster that tiny is installed in: a
// greenhouse, perhaps a teammate's.
type Found struct {
	Namespace string `json:"namespace"`
	// Version is the tiny release that installed it, "" when it predates
	// release stamps.
	Version string `json:"version,omitempty"`
	// Helpers counts its sessions, -1 when they can't be listed.
	Helpers int `json:"helpers"`
}

// Discover finds the greenhouses in a kubeconfig context's cluster: the
// namespaces stamped by a tiny install, and those holding tiny's
// switchboard (installs from before stamps). It needs the right to list
// namespaces; without it the error says so.
func Discover(ctx context.Context, kubeContext string) ([]Found, error) {
	k, err := kube.NewClient(kube.Options{Context: kubeContext, Namespace: "default"})
	if err != nil {
		return nil, err
	}
	return discover(ctx, k.Client)
}

// DiscoverWith is Discover over a client the caller built, for one routed
// differently from the kubeconfig (the desktop app's built-in Tailscale).
func DiscoverWith(ctx context.Context, c client.Client) ([]Found, error) {
	return discover(ctx, c)
}

func discover(ctx context.Context, c client.Client) ([]Found, error) {
	nss := &corev1.NamespaceList{}
	if err := c.List(ctx, nss); err != nil {
		if apierrors.IsForbidden(err) {
			return nil, fmt.Errorf("you can't list this cluster's namespaces, so its greenhouses " +
				"can't be found; ask an admin for the namespace name")
		}
		return nil, err
	}
	found := map[string]*Found{}
	for _, ns := range nss.Items {
		if v, ok := ns.Annotations[runtimeinstall.StampVersionKey]; ok {
			found[ns.Name] = &Found{Namespace: ns.Name, Version: v}
		} else if _, ok := ns.Annotations[runtimeinstall.StampHashKey]; ok {
			found[ns.Name] = &Found{Namespace: ns.Name}
		}
	}
	// Installs from before stamps: the switchboard ConfigMap marks them.
	// Best effort; a person may read namespaces but not every ConfigMap.
	cms := &corev1.ConfigMapList{}
	if c.List(ctx, cms) == nil {
		for _, cm := range cms.Items {
			if cm.Name == settings.Name && found[cm.Namespace] == nil {
				found[cm.Namespace] = &Found{Namespace: cm.Namespace}
			}
		}
	}
	counted := map[string]int{}
	sessions := &agentsv1.SessionList{}
	canCount := c.List(ctx, sessions) == nil
	for _, s := range sessions.Items {
		counted[s.Namespace]++
	}
	out := make([]Found, 0, len(found))
	for _, f := range found {
		f.Helpers = -1
		if canCount {
			f.Helpers = counted[f.Namespace]
		}
		out = append(out, *f)
	}
	slices.SortFunc(out, func(a, b Found) int {
		if a.Namespace < b.Namespace {
			return -1
		}
		if a.Namespace > b.Namespace {
			return 1
		}
		return 0
	})
	return out, nil
}
