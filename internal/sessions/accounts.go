package sessions

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/tiny-systems/tiny/internal/egressproxy"
	"github.com/tiny-systems/tiny/internal/settings"
	"github.com/tiny-systems/tiny/internal/workload"
)

// Account is one Claude credential the model gateway can use. The main one
// is the credential `tiny setup` stored; more accounts take over, in label
// order, while the ones before them are at their usage limit. Values never
// leave the Secret.
type Account struct {
	Label string `json:"label"`
	Kind  string `json:"kind"` // settings.GatewayOAuth or settings.GatewayAPIKey
	Main  bool   `json:"main,omitempty"`
}

// ErrAccountsNeedGateway means extra accounts were asked for while the
// credential still sits in every helper's environment: only the gateway
// can switch accounts without restarting helpers.
var ErrAccountsNeedGateway = errors.New("more accounts need the model gateway: keep the key out of helpers first (tiny gateway on)")

var accountLabel = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// Accounts lists the gateway's Claude accounts, main first.
func (s *Store) Accounts(ctx context.Context) ([]Account, error) {
	data, err := s.secretData(ctx, workload.ModelCredentialSecret)
	if err != nil {
		return nil, err
	}
	return accountsIn(data), nil
}

func accountsIn(data map[string][]byte) []Account {
	var out []Account
	if name, _ := pickClaudeCredential(data); name != "" {
		out = append(out, Account{Label: egressproxy.MainAccount, Kind: kindOf(name), Main: true})
	}
	var extra []Account
	for k, v := range data {
		label, kind, ok := egressproxy.ParseAccountFile(k)
		if ok && strings.TrimSpace(string(v)) != "" {
			extra = append(extra, Account{Label: label, Kind: kindOf(kind)})
		}
	}
	slices.SortFunc(extra, func(a, b Account) int { return strings.Compare(a.Label, b.Label) })
	return append(out, extra...)
}

func kindOf(name string) string {
	if name == credAPIKey {
		return settings.GatewayAPIKey
	}
	return settings.GatewayOAuth
}

// AddAccount stores another Claude credential under label (lowercase
// letters, digits, dashes). It must be the same kind as the main one:
// helpers talk to the gateway as a subscription or an API client, and a
// request shaped for one fails with the other. An existing label is
// replaced, which is how a token is rotated.
func (s *Store) AddAccount(ctx context.Context, label, kind, value string) error {
	label = strings.ToLower(strings.TrimSpace(label))
	value = strings.TrimSpace(value)
	if !accountLabel.MatchString(label) || label == egressproxy.MainAccount {
		return fmt.Errorf("account name %q: use up to 32 lowercase letters, digits and dashes (not \"main\")", label)
	}
	if value == "" {
		return errors.New("the account's token or key is empty")
	}
	if kind != settings.GatewayOAuth && kind != settings.GatewayAPIKey {
		return fmt.Errorf("unknown account kind %q", kind)
	}
	if kind == settings.GatewayOAuth && strings.HasPrefix(value, "sk-ant-api") {
		return errors.New("that's an API key, and this garden's accounts are subscription tokens (claude setup-token)")
	}
	if kind == settings.GatewayAPIKey && strings.HasPrefix(value, "sk-ant-oat") {
		return errors.New("that's a subscription token, and this garden's accounts are API keys")
	}
	cfg, err := settings.Load(ctx, s.Kube.Client, s.Kube.Namespace)
	if err != nil {
		return err
	}
	if cfg.ModelGateway == "" {
		return ErrAccountsNeedGateway
	}
	if cfg.ModelGateway != kind {
		what := map[string]string{settings.GatewayOAuth: "a subscription token", settings.GatewayAPIKey: "an API key"}
		return fmt.Errorf("the main account is %s, so another account must be %s too", what[cfg.ModelGateway], what[cfg.ModelGateway])
	}
	suffix := egressproxy.AccountOAuth
	if kind == settings.GatewayAPIKey {
		suffix = egressproxy.AccountAPIKey
	}
	// One label holds one credential: drop the other kind's file.
	if err := s.removeSecretKeys(ctx, workload.ModelCredentialSecret,
		egressproxy.AccountPrefix+label+egressproxy.AccountOAuth, egressproxy.AccountPrefix+label+egressproxy.AccountAPIKey); err != nil {
		return err
	}
	return s.writeSecret(ctx, workload.ModelCredentialSecret, map[string]string{egressproxy.AccountPrefix + label + suffix: value}, false)
}

// RemoveAccount deletes an extra account. The main one is replaced with
// `tiny setup`, not removed.
func (s *Store) RemoveAccount(ctx context.Context, label string) error {
	if label == egressproxy.MainAccount {
		return errors.New("the main account can't be removed: replace it instead")
	}
	return s.removeSecretKeys(ctx, workload.ModelCredentialSecret,
		egressproxy.AccountPrefix+label+egressproxy.AccountOAuth, egressproxy.AccountPrefix+label+egressproxy.AccountAPIKey)
}

// extraAccounts is the account.* part of the gateway Secret, kept when the
// main credential is replaced.
func extraAccounts(data map[string][]byte) map[string]string {
	out := map[string]string{}
	for k, v := range data {
		if _, _, ok := egressproxy.ParseAccountFile(k); ok {
			out[k] = string(v)
		}
	}
	return out
}
