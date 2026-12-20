package sessions

import (
	"context"
	"errors"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/roles"
	"github.com/tiny-systems/tiny/internal/settings"
	"github.com/tiny-systems/tiny/internal/workload"
)

// What a member hears when her helper can't start without a secret in it.
var (
	ErrNeedsGateway   = errors.New("The owner needs to turn on the sign-in gateway before you can start helpers here.")          //nolint:staticcheck // UI copy, shown as is
	ErrCodexOwnerOnly = errors.New("Codex helpers keep their sign-in inside the helper, so only the owner can start them here.") //nolint:staticcheck // UI copy, shown as is
	// ErrOwnerOnly refuses a setting only the greenhouse's owner may choose.
	ErrOwnerOnly = errors.New("only the owner can change this")
)

// memberCanStart says whether a member's helper of this agent can run
// holding no secret: its model credential must stay outside it, in the
// gateway or (Claude) never stored at all under federation. The gateway
// runs in the egress proxy, so with the proxy off it counts as off: her
// helper would start with no way to sign in. Codex keeps its sign-in in
// the helper, so it can't. Command helpers run no model.
func memberCanStart(cfg settings.Settings, agent string) error {
	switch agent {
	case "", workload.AgentClaude:
		if cfg.Federation.On() || (cfg.ModelGateway != "" && cfg.EgressProxy) {
			return nil
		}
		return ErrNeedsGateway
	case workload.AgentGemini:
		if cfg.GeminiGateway && cfg.EgressProxy {
			return nil
		}
		return ErrNeedsGateway
	case workload.AgentCodex:
		return ErrCodexOwnerOnly
	default:
		return nil
	}
}

// callerIsMember reports whether this client acts with a member's key. A
// client that can't tell who it is is treated as not one: the greenhouse's
// own rules still refuse what a member may not do.
func (s *Store) callerIsMember(ctx context.Context) (string, bool) {
	id, err := s.Me(ctx)
	if err != nil || !roles.IsMember(id.Username) {
		return "", false
	}
	return id.Username, true
}

// checkMemberCreate refuses, before anything is written, a helper a
// member can't start: one that would need a secret in it, or a setting
// only the owner chooses.
func (s *Store) checkMemberCreate(ctx context.Context, me string, o CreateOpts, se *agentsv1.Session) error {
	cfg, err := settings.Load(ctx, s.Kube.Client, s.Kube.Namespace)
	if err != nil {
		return err
	}
	if err := memberCanStart(cfg, se.Spec.Agent); err != nil {
		return err
	}
	runtime := o.RuntimeClass
	if runtime == workload.NoRuntimeClass {
		runtime = ""
	}
	switch {
	case o.User > 0, o.Unconfined:
		return ErrOwnerOnly
	case o.RuntimeClass != "" && runtime != cfg.RuntimeClass:
		return ErrOwnerOnly
	case o.Owner != "" && o.Owner != me:
		return ErrOwnerOnly
	}
	return nil
}

// reshapesOnWake reports whether waking this helper may also move its pod
// onto the current images and internet route. A member waking someone
// else's helper (a request delivered to it) may only bring it back as it
// was: the greenhouse lets her change its replica count and nothing else.
func (s *Store) reshapesOnWake(ctx context.Context, name string) (bool, error) {
	me, member := s.callerIsMember(ctx)
	if !member {
		return true, nil
	}
	se, err := s.session(ctx, name)
	if err != nil {
		return false, err
	}
	return se.Spec.Owner == me, nil
}
