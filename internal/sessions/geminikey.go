package sessions

import (
	"context"
	"errors"
	"strings"

	"github.com/tiny-systems/tiny/internal/egressproxy"
	"github.com/tiny-systems/tiny/internal/settings"
	"github.com/tiny-systems/tiny/internal/workload"
)

// Where tiny-agent-env keeps Gemini's sign-in, and the gateway its key.
const (
	geminiKey   = egressproxy.GeminiKeyFile // GEMINI_API_KEY in both Secrets
	geminiOAuth = "TINY_GEMINI_OAUTH_JSON"
)

// ErrNoGeminiKey means there is no Gemini API key to store or move.
var ErrNoGeminiKey = errors.New("no Gemini API key: create one in Google AI Studio (https://aistudio.google.com/apikey)")

// keepGeminiKey carries the Gemini key across a rewrite of the model
// credential Secret that is about Claude.
func keepGeminiKey(data map[string][]byte, keep map[string]string) map[string]string {
	if v := strings.TrimSpace(string(data[geminiKey])); v != "" {
		keep[geminiKey] = v
	}
	return keep
}

// StoreGeminiKey stores a Gemini API key for the namespace's Gemini
// sessions, replacing any Google login. With the egress proxy on, the key
// goes behind the model gateway, which only the proxy reads, and sessions
// hold a placeholder; without it, sessions read it from tiny-agent-env.
// It reports whether the key is behind the gateway.
func (s *Store) StoreGeminiKey(ctx context.Context, key string) (bool, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return false, ErrNoGeminiKey
	}
	cfg, err := settings.Load(ctx, s.Kube.Client, s.Kube.Namespace)
	if err != nil {
		return false, err
	}
	if !cfg.EgressProxy {
		if err := s.writeSecret(ctx, workload.AgentEnvSecret, map[string]string{geminiKey: key}, false); err != nil {
			return false, err
		}
		if err := s.removeSecretKeys(ctx, workload.AgentEnvSecret, geminiOAuth); err != nil {
			return false, err
		}
		if err := s.removeSecretKeys(ctx, workload.ModelCredentialSecret, geminiKey); err != nil {
			return false, err
		}
		return false, s.setSettingKeys(ctx, map[string]string{settings.KeyGeminiGateway: ""})
	}
	if err := s.writeSecret(ctx, workload.ModelCredentialSecret, map[string]string{geminiKey: key}, false); err != nil {
		return false, err
	}
	if err := s.removeSecretKeys(ctx, workload.AgentEnvSecret, geminiKey, geminiOAuth); err != nil {
		return false, err
	}
	return true, s.setSettingKeys(ctx, map[string]string{settings.KeyGeminiGateway: trueWord})
}

// keepGeminiKeyOut moves a Gemini key still in tiny-agent-env behind the
// gateway, when the namespace runs the egress proxy. Called before a
// Gemini session starts, so a key stored before the gateway knew Gemini
// stops reaching new pods without anyone having to store it again.
func (s *Store) keepGeminiKeyOut(ctx context.Context) error {
	cfg, err := settings.Load(ctx, s.Kube.Client, s.Kube.Namespace)
	if err != nil || !cfg.EgressProxy {
		return err
	}
	env, err := s.secretData(ctx, workload.AgentEnvSecret)
	if err != nil {
		return err
	}
	if key := strings.TrimSpace(string(env[geminiKey])); key != "" && len(env[geminiOAuth]) == 0 {
		_, err = s.StoreGeminiKey(ctx, key)
		return err
	}
	return nil
}

// GeminiKeyInGateway reports whether the namespace's Gemini key is behind
// the gateway.
func (s *Store) GeminiKeyInGateway(ctx context.Context) (bool, error) {
	cfg, err := settings.Load(ctx, s.Kube.Client, s.Kube.Namespace)
	if err != nil || !cfg.GeminiGateway || !cfg.EgressProxy {
		return false, err
	}
	data, err := s.secretData(ctx, workload.ModelCredentialSecret)
	return len(data[geminiKey]) > 0, err
}

// RemoveGeminiKey deletes the Gemini API key wherever it is stored.
func (s *Store) RemoveGeminiKey(ctx context.Context) error {
	if err := s.removeSecretKeys(ctx, workload.AgentEnvSecret, geminiKey); err != nil {
		return err
	}
	if err := s.removeSecretKeys(ctx, workload.ModelCredentialSecret, geminiKey); err != nil {
		return err
	}
	return s.setSettingKeys(ctx, map[string]string{settings.KeyGeminiGateway: ""})
}
