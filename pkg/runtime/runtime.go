/*
Package runtime installs tiny's session runtime from a Go program outside
this module, the way `tiny init` does: an installer that sets up a cluster
for its own users and should not make them install the tiny CLI first.

	err := runtime.Init(ctx, cfg, "tiny", runtime.Options{EgressProxy: true})

Init is safe to re-run: everything is server-side applied, so an upgrade is
the same call as an install.

# Permissions

Init writes cluster-scoped objects (the namespace, two CRDs and the
admission policy that confines idle sleep), so the caller needs
cluster-admin or close to it. The policy needs Kubernetes 1.30 or newer. Inside the namespace it writes a
ServiceAccount, the tiny-settings ConfigMap, the egress NetworkPolicy and
whatever add-ons the switchboard already has on.

# Members

The manifest also holds the tiny-member Role: what a member's key
(Store.AddMember, tiny member add) may do. It covers helpers, cards,
requests and channels, plus reads in the namespace. It grants no Secrets,
no writes to settings or the fence, no RBAC, and nothing outside the
namespace. Admission policies narrow it further: a member changes,
deletes and writes the status of her own helpers and requests only; a
helper she starts is hers, runs in the greenhouse's default runtime
class, confined, as the default user, and reaches MCP servers only at
hosts already on the allow-list. On someone else's helper she may only
add one message to the end of its inbox while it is open for
collaboration. A request she makes names each helper's real owner and
keeps its sides; on its thread she adds one message at a time, on her own
side, and the request moves only as that message moves it. Nobody, the owner
included, can change a helper's owner once it has one.

# Owner

The identity Init runs as is recorded as the greenhouse's owner in
tiny-settings, unless an owner is already recorded. Every helper with no
owner is given to the greenhouse's owner, and every unanswered card from
an owned helper that names nobody is addressed to that helper's owner.
A member's key (tiny-member-<name>) can't run Init.
*/
package runtime

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/tiny-systems/tiny/internal/kube"
	"github.com/tiny-systems/tiny/internal/runtimeinstall"
	"github.com/tiny-systems/tiny/internal/sessions"
	"github.com/tiny-systems/tiny/internal/settings"
	"github.com/tiny-systems/tiny/internal/workload"
)

// Options are switchboard settings Init makes sure of on top of tiny's
// defaults. Each one only ever turns something on.
type Options struct {
	// EgressProxy sends session traffic through tiny's in-namespace proxy,
	// which filters by hostname (and turns the egress fence on with it).
	EgressProxy bool
	// FenceWait holds each fenced session's agent until the fence blocks a
	// probe. Turn it on for k3s (kube-router), which programs a new pod's
	// policy a moment after the pod starts; on other CNIs it only delays.
	FenceWait bool
}

// Init installs or upgrades the session runtime in namespace, creating the
// namespace if needed. A new namespace gets tiny's defaults (egress fenced);
// a configured one keeps its settings, and the add-ons it has on are
// re-applied from this module's specs.
//
// Unlike `tiny init`, a namespace left without its egress policy is an
// error here: an installer that hands people a cluster must not hand them
// one whose sessions can reach anything.
func Init(ctx context.Context, cfg *rest.Config, namespace string, o Options) error {
	if namespace == "" {
		return fmt.Errorf("namespace is required")
	}
	if err := runtimeinstall.Apply(ctx, cfg, namespace); err != nil {
		return fmt.Errorf("install the session runtime: %w", err)
	}
	k, err := kube.NewClientFromConfig(cfg, namespace)
	if err != nil {
		return err
	}
	store := &sessions.Store{Kube: k}
	if err := store.EnsureNamespaceDefaults(ctx); err != nil {
		return fmt.Errorf("apply the namespace defaults: %w", err)
	}
	// The identity running Init owns the greenhouse (unless one is already
	// recorded); helpers and cards from before owners get it.
	if _, err := store.EnsureOwner(ctx); err != nil {
		return fmt.Errorf("record the greenhouse's owner: %w", err)
	}
	if err := recordHelperSidecar(ctx, k.Client, namespace); err != nil {
		return err
	}
	if o.EgressProxy {
		set, err := store.LoadSettings(ctx)
		if err != nil {
			return err
		}
		if !set.Egress || !set.EgressProxy {
			set.Egress, set.EgressProxy = true, true
			if err := store.SaveSettings(ctx, set); err != nil {
				return fmt.Errorf("turn the egress proxy on: %w", err)
			}
		}
	}
	if o.FenceWait {
		cm := &corev1.ConfigMap{}
		if err := k.Client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: settings.Name}, cm); err != nil {
			return fmt.Errorf("read %s: %w", settings.Name, err)
		}
		if cm.Data[fenceWaitKey] != on {
			if cm.Data == nil {
				cm.Data = map[string]string{}
			}
			cm.Data[fenceWaitKey] = on
			if err := k.Client.Update(ctx, cm); err != nil {
				return fmt.Errorf("turn the fence wait on: %w", err)
			}
		}
	}
	if err := store.ReapplyAddons(ctx); err != nil {
		return fmt.Errorf("re-apply add-ons: %w", err)
	}
	// A namespace configured with the fence off keeps its setting; Init
	// reports it rather than turning it on behind its owner's back.
	pol := &networkingv1.NetworkPolicy{}
	if err := k.Client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: egressPolicy}, pol); err != nil {
		return fmt.Errorf("egress policy %s in %s: %w (turn egress on in the tiny-settings ConfigMap)",
			egressPolicy, namespace, err)
	}
	return nil
}

// recordHelperSidecar writes the tiny-mcp image of this release into
// tiny-settings: helpers run it whoever starts them, and a member's
// helper may run no other.
func recordHelperSidecar(ctx context.Context, c client.Client, namespace string) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cm := &corev1.ConfigMap{}
		if err := c.Get(ctx, client.ObjectKey{Namespace: namespace, Name: settings.Name}, cm); err != nil {
			return fmt.Errorf("read %s: %w", settings.Name, err)
		}
		want := workload.DefaultSidecarImage()
		if cm.Data[settings.KeyHelperSidecar] == want {
			return nil
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[settings.KeyHelperSidecar] = want
		return c.Update(ctx, cm)
	})
}

// fenceWaitKey and on are the switchboard's fence-wait key and true value.
const (
	fenceWaitKey = "fenceWait"
	on           = "true"
)

// egressPolicy is the NetworkPolicy the egress add-on maintains.
const egressPolicy = "tiny-session-egress"
