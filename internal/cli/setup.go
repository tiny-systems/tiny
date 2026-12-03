package cli

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/crypto/ssh"
	"golang.org/x/term"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/tiny-systems/tiny/internal/kube"
	"github.com/tiny-systems/tiny/internal/sessions"
	"github.com/tiny-systems/tiny/internal/workload"
)

// newSetupCmd is the wizard that replaces a page of kubectl incantations:
// pin the cluster, install the runtime, store the agent's token, mint a
// repo deploy key. Idempotent — it only offers what is missing.
func newSetupCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "setup",
		Short: "Interactive setup: cluster, runtime, agent token, repo key",
		RunE: func(cmd *cobra.Command, _ []string) error {
			var k *kube.Client
			var err error
			// Unflagged on a terminal, setup IS the journey: pick the
			// cluster (connectivity proven by listing its namespaces),
			// pick or create the namespace, optionally name the pair.
			if flagProfile == "" && flagContext == "" && stdinIsTTY() {
				ctxName, ns, name, perr := pickAndOfferProfile()
				if perr != nil {
					return perr
				}
				flagProfile = name // label the run, "" is fine
				k, err = kube.NewClient(kube.Options{Context: ctxName, Namespace: ns})
			} else {
				k, err = sessionKube()
			}
			if err != nil {
				return err
			}
			// Say WHERE before touching anything — setup writes secrets, and
			// "which cluster was that?" must never be a post-hoc question.
			fmt.Printf("  target: %s/%s  (change with --context / -n)\n", k.ContextName, k.Namespace)
			ctx, cancel := context.WithTimeout(cmd.Context(), 120*time.Second)
			defer cancel()

			if err := ensureRuntime(ctx, k); err != nil {
				return err
			}
			fmt.Println("  ✓ runtime present")

			if err := setupAgentToken(ctx, k); err != nil {
				return err
			}
			if err := setupCodexToken(ctx, k); err != nil {
				return err
			}
			if err := setupGeminiToken(ctx, k); err != nil {
				return err
			}
			return setupRepoKey(ctx, k)
		},
	}
}

// setupAgentToken makes sure the tiny-agent-env secret holds a credential
// the agent can start with.
func setupAgentToken(ctx context.Context, k *kube.Client) error {
	store := newStore(k)
	if f, err := store.FederationState(ctx); err == nil && f.On() {
		fmt.Println("  ✓ federation on: Claude sessions sign in without a stored credential (tiny federation)")
		return nil
	}
	if kind, err := store.GatewayState(ctx); err == nil && kind != "" {
		return setupGatewayToken(ctx, store)
	}
	existing := &corev1.Secret{}
	getErr := k.Client.Get(ctx, kube.Key(k.Namespace, workload.AgentEnvSecret), existing)
	secretExists := getErr == nil
	if secretExists && (len(existing.Data["CLAUDE_CODE_OAUTH_TOKEN"]) > 0 || len(existing.Data["ANTHROPIC_API_KEY"]) > 0) {
		// Present is not the same as working — an expired token satisfies
		// this check, so offer the swap.
		fmt.Print("  ✓ agent token present (tiny-agent-env) — replace it? [y/N] ")
		answer := readLine()
		if !confirmed(answer) {
			return nil
		}
	}
	if getErr != nil && !apierrors.IsNotFound(getErr) {
		return getErr
	}

	fmt.Println("\n  The agent needs a credential: a `claude setup-token` (Claude")
	fmt.Println("  subscription) or an Anthropic API key.")
	if _, lerr := exec.LookPath("claude"); lerr == nil {
		fmt.Print("  Run `claude setup-token` now? It prints a token to paste back here. [Y/n] ")
		if a := readLine(); a == "" || confirmed(a) {
			c := exec.Command("claude", "setup-token")
			c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
			_ = c.Run() // its output guides the human; our prompt follows either way
		}
	}
	fmt.Print("  Paste token (input hidden, empty to skip): ")
	token, err := readSecret()
	if err != nil {
		return err
	}
	if token == "" {
		fmt.Println("  – skipped; sessions will start but claude cannot authenticate")
		return nil
	}
	key := "CLAUDE_CODE_OAUTH_TOKEN"
	if strings.HasPrefix(token, "sk-ant-a") { // api keys, not oauth tokens
		key = "ANTHROPIC_API_KEY"
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: workload.AgentEnvSecret, Namespace: k.Namespace},
		StringData: map[string]string{key: token},
	}
	if secretExists { // the ReadPassword err above must not shadow this fact
		existing.StringData = map[string]string{key: token}
		if err := k.Client.Update(ctx, existing); err != nil {
			return fmt.Errorf("update tiny-agent-env: %w", err)
		}
	} else if err := k.Client.Create(ctx, secret); err != nil {
		return fmt.Errorf("create tiny-agent-env: %w", err)
	}
	fmt.Printf("  ✓ agent token stored (%s)\n", key)
	return nil
}

// setupGatewayToken stores or rotates the credential the model gateway
// attaches, straight into the proxy's Secret, so the token never passes
// through tiny-agent-env.
func setupGatewayToken(ctx context.Context, store *sessions.Store) error {
	fmt.Print("  ✓ gateway on: the Claude credential lives in the egress proxy — replace it? [y/N] ")
	if !confirmed(readLine()) {
		return nil
	}
	fmt.Print("  Paste a `claude setup-token` or an Anthropic API key (input hidden, empty to skip): ")
	token, err := readSecret()
	if err != nil || token == "" {
		return err
	}
	key := "CLAUDE_CODE_OAUTH_TOKEN"
	if strings.HasPrefix(token, "sk-ant-a") {
		key = "ANTHROPIC_API_KEY"
	}
	if err := store.StoreGatewayCredential(ctx, key, token); err != nil {
		return err
	}
	fmt.Printf("  ✓ gateway credential replaced (%s); the proxy picks it up within a minute\n", key)
	return nil
}

// setupCodexToken offers a codex credential for `tiny new --agent codex`:
// the ChatGPT login already on this machine (~/.codex/auth.json) when there
// is one, an OpenAI API key otherwise. Stored beside the claude keys in the
// same tiny-agent-env secret; skipping is fine — codex sessions just won't
// authenticate until it's set.
func setupCodexToken(ctx context.Context, k *kube.Client) error {
	existing := &corev1.Secret{}
	getErr := k.Client.Get(ctx, kube.Key(k.Namespace, workload.AgentEnvSecret), existing)
	secretExists := getErr == nil
	if getErr != nil && !apierrors.IsNotFound(getErr) {
		return getErr
	}
	if secretExists && (len(existing.Data["TINY_CODEX_AUTH_JSON"]) > 0 || len(existing.Data["OPENAI_API_KEY"]) > 0) {
		fmt.Print("  ✓ codex credential present (tiny-agent-env) — replace it? [y/N] ")
		answer := readLine()
		if !confirmed(answer) {
			return nil
		}
	}

	data := map[string]string{}
	home, _ := os.UserHomeDir()
	authPath := filepath.Join(home, ".codex", "auth.json")
	if raw, err := os.ReadFile(authPath); err == nil && len(raw) > 0 {
		fmt.Print("  Found a ChatGPT login for codex (~/.codex/auth.json) — store it for codex sessions? [Y/n] ")
		answer := readLine()
		if answer == "" || confirmed(answer) {
			data["TINY_CODEX_AUTH_JSON"] = string(raw)
		}
	}
	if len(data) == 0 {
		fmt.Println("\n  Codex sessions (`tiny new --agent codex`) need a credential: a ChatGPT")
		fmt.Println("  login or an OpenAI API key.")
		if _, lerr := exec.LookPath("codex"); lerr == nil {
			fmt.Print("  Run `codex login` now? A browser opens; the login is stored after. [y/N] ")
			if confirmed(readLine()) {
				c := exec.Command("codex", "login")
				c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
				if c.Run() == nil {
					if raw, rerr := os.ReadFile(authPath); rerr == nil && len(raw) > 0 {
						data["TINY_CODEX_AUTH_JSON"] = string(raw)
					}
				}
			}
		}
		if len(data) > 0 {
			fmt.Println("  ✓ ChatGPT login captured")
		}
	}
	if len(data) == 0 {
		fmt.Print("  Paste OpenAI API key (input hidden, empty to skip): ")
		key, err := readSecret()
		if err != nil {
			return err
		}
		if key == "" {
			fmt.Println("  – skipped; codex sessions won't authenticate until a credential is set")
			return nil
		}
		data["OPENAI_API_KEY"] = key
	}

	if secretExists {
		existing.StringData = data
		if err := k.Client.Update(ctx, existing); err != nil {
			return fmt.Errorf("update tiny-agent-env: %w", err)
		}
	} else if err := k.Client.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: workload.AgentEnvSecret, Namespace: k.Namespace},
		StringData: data,
	}); err != nil {
		return fmt.Errorf("create tiny-agent-env: %w", err)
	}
	for key := range data {
		fmt.Printf("  ✓ codex credential stored (%s)\n", key)
	}
	return nil
}

// The keys tiny-agent-env holds Gemini's sign-in under.
const (
	envGeminiOAuth = "TINY_GEMINI_OAUTH_JSON"
	envGeminiKey   = "GEMINI_API_KEY"
)

// setupGeminiToken offers a credential for `tiny new --agent gemini`: a
// Gemini API key, which Google's free tier and paid plans both use. Free
// Google-account sign-in for Gemini CLI ended in June 2026; a Google login
// saved on this machine (~/.gemini/oauth_creds.json) is still offered for
// Code Assist Standard and Enterprise accounts. With the egress proxy on,
// the key goes behind the model gateway, out of every pod. Skipping is fine.
func setupGeminiToken(ctx context.Context, k *kube.Client) error {
	store := &sessions.Store{Kube: k}
	existing := &corev1.Secret{}
	getErr := k.Client.Get(ctx, kube.Key(k.Namespace, workload.AgentEnvSecret), existing)
	secretExists := getErr == nil
	if getErr != nil && !apierrors.IsNotFound(getErr) {
		return getErr
	}
	inGateway, err := store.GeminiKeyInGateway(ctx)
	if err != nil {
		return err
	}
	if inGateway || secretExists && (len(existing.Data[envGeminiOAuth]) > 0 || len(existing.Data[envGeminiKey]) > 0) {
		where := "tiny-agent-env"
		if inGateway {
			where = "the model gateway"
		}
		fmt.Printf("  ✓ gemini credential present (%s) — replace it? [y/N] ", where)
		if !confirmed(readLine()) {
			return nil
		}
	}
	fmt.Println("\n  Gemini sessions (`tiny new --agent gemini`) need a Gemini API key:")
	fmt.Println("  create one at https://aistudio.google.com/apikey (a free tier, then billed per use).")
	fmt.Print("  Paste Gemini API key (input hidden, empty to skip): ")
	v, err := readSecret()
	if err != nil {
		return err
	}
	if v != "" {
		behind, err := store.StoreGeminiKey(ctx, v)
		if err != nil {
			return fmt.Errorf("store gemini key: %w", err)
		}
		if behind {
			fmt.Println("  ✓ gemini key stored in the model gateway: sessions hold only a placeholder")
		} else {
			fmt.Println("  ✓ gemini key stored (tiny-agent-env); with the allow-list on (tiny egress) it moves out of sessions")
		}
		return nil
	}
	home, _ := os.UserHomeDir()
	raw, rerr := os.ReadFile(filepath.Join(home, ".gemini", "oauth_creds.json"))
	if rerr != nil || len(raw) == 0 {
		fmt.Println("  – skipped; gemini sessions won't authenticate until a key is set")
		return nil
	}
	fmt.Print("  Found a Google login for gemini (~/.gemini/oauth_creds.json). It works only for\n" +
		"  Code Assist Standard or Enterprise accounts — store it anyway? [y/N] ")
	if !confirmed(readLine()) {
		fmt.Println("  – skipped; gemini sessions won't authenticate until a key is set")
		return nil
	}
	if err := store.RemoveGeminiKey(ctx); err != nil {
		return err
	}
	if !secretExists {
		existing = &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: workload.AgentEnvSecret, Namespace: k.Namespace}}
	} else if err := k.Client.Get(ctx, kube.Key(k.Namespace, workload.AgentEnvSecret), existing); err != nil {
		return err
	}
	if existing.Data == nil {
		existing.Data = map[string][]byte{}
	}
	delete(existing.Data, envGeminiKey)
	existing.Data[envGeminiOAuth] = raw
	if secretExists {
		err = k.Client.Update(ctx, existing)
	} else {
		err = k.Client.Create(ctx, existing)
	}
	if err != nil {
		return fmt.Errorf("store gemini credential in tiny-agent-env: %w", err)
	}
	fmt.Printf("  ✓ gemini credential stored (%s)\n", envGeminiOAuth)
	return nil
}

// setupRepoKey mints a dedicated ed25519 deploy key, stores the private half
// where sessions can use it, and hands the public half to the human — the
// one step only they can do. Personal ~/.ssh keys are never read.
func setupRepoKey(ctx context.Context, k *kube.Client) error {
	existing := &corev1.Secret{}
	getErr := k.Client.Get(ctx, kube.Key(k.Namespace, workload.RepoKeysSecret), existing)
	keyExists := getErr == nil
	if keyExists {
		fmt.Println("  ✓ repo key present (tiny-repo-keys)")
		if pub, ok := existing.Data["id_ed25519.pub"]; ok {
			fmt.Printf("    public key: %s", string(pub))
		}
		fmt.Print("    Rotate it? The old key stops working everywhere it was added. [y/N] ")
		answer := readLine()
		if !confirmed(answer) {
			return nil
		}
	} else {
		if !apierrors.IsNotFound(getErr) {
			return getErr
		}
		fmt.Print("\n  Optional: a deploy key, minted for this cluster, so sessions can reach\n" +
			"  PRIVATE repos over SSH — dependencies, submodules, a second repo a task\n" +
			"  needs. You do NOT need it for the repo a session works on: that arrives\n" +
			"  over HTTPS if public, and finished work leaves through the outbox, which\n" +
			"  a courier pushes with its own token.\n\n" +
			"  Taking it puts a long-lived write credential inside the agent's pod.\n" +
			"  Create one? [y/N] ")
		answer := readLine()
		if !confirmed(answer) {
			fmt.Println("  – skipped; public repos clone over HTTPS and the outbox still pushes")
			return nil
		}
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	privPEM, err := ssh.MarshalPrivateKey(priv, "tiny-sessions")
	if err != nil {
		return err
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return err
	}
	pubLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))) + " tiny-sessions\n"

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: workload.RepoKeysSecret, Namespace: k.Namespace},
		StringData: map[string]string{
			"id_ed25519":     string(pem.EncodeToMemory(privPEM)),
			"id_ed25519.pub": pubLine,
			"known_hosts":    githubKnownHosts(),
		},
	}
	if keyExists {
		existing.StringData = secret.StringData
		if err := k.Client.Update(ctx, existing); err != nil {
			return fmt.Errorf("rotate tiny-repo-keys: %w", err)
		}
	} else if err := k.Client.Create(ctx, secret); err != nil {
		return fmt.Errorf("create tiny-repo-keys: %w", err)
	}
	fmt.Println("  ✓ deploy key minted and stored (tiny-repo-keys)")
	fmt.Println("\n  Give the PUBLIC half access to the PRIVATE repos sessions must reach")
	fmt.Println("  (read-only is enough to clone; write is only for pushing directly):")
	fmt.Println("    per repo:   https://github.com/<owner>/<repo>/settings/keys")
	fmt.Println("    everything: https://github.com/settings/ssh/new")
	fmt.Printf("\n  %s\n", strings.TrimSpace(pubLine))
	return nil
}

// githubKnownHosts pins github.com's published host keys — baked in so setup
// works offline and nothing trusts first use.
// Source: https://docs.github.com/en/authentication/keychains-and-github (see
// "GitHub's SSH key fingerprints"); keys as published 2024.
func githubKnownHosts() string {
	return `github.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl
github.com ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBEmKSENjQEezOmxkZMy7opKgwFB9nkt5YRrYMjNuG5N87uRgg6CLrbo5wAdT/y6v0mKV0U2w0WZ2YB/++Tpockg=
github.com ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABgQCj7ndNxQowgcQnjshcLrqPEiiphnt+VTTvDP6mHBL9j1aNUkY4Ue1gvwnGLVlOhGeYrnZaMgRK6+PKCUXaDbC7qtbW8gIkhL7aGCsOr/C56SJMy/BCZfxd1nWzAOxSDPgVsmerOBYfNqltV9/hWCqBywINIR+5dIg6JTJ72pcEpEjcYgXkE2YEFXV1JHnsKgbLWNlhScqb2UmyRkQyytRLtL+38TGxkxCflmO+5Z8CSSNY7GidjMIZ7Q4zMjA2n1nGrlTDkzwDCsw+wqFPGQA179cnfGWOWRVruj16z6XyvxvjJwbz0wQZ75XK5tKSb7FNyeIEs4TT4jk+S4dhPeAUC5y+bDYirYgM4GC7uEnztnZyaVWQ7B381AK4Qdrwt51ZqExKbQpTUNn+EjqoTwvqNj4kqx5QUCI0ThS/YkOxJCXmPUWZbhjpCg56i+2aB6CmK2JGhn57K5mj0MNdBXA4/WnwH6XoPWJzK5Nyu2zB3nAZp+S5hpQs+p1vN1/wsjk=
`
}

// readSecret reads a hidden line but echoes a mask per byte — pasting a
// long token with zero feedback reads as a frozen terminal (it isn't),
// so the dots prove the keystrokes are landing.
func readSecret() (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		raw, err := term.ReadPassword(fd)
		return strings.TrimSpace(string(raw)), err
	}
	oldState, err := term.MakeRaw(fd)
	if err != nil {
		raw, rerr := term.ReadPassword(fd)
		return strings.TrimSpace(string(raw)), rerr
	}
	defer func() { _ = term.Restore(fd, oldState); fmt.Println() }()
	var buf []byte
	b := make([]byte, 1)
	for {
		n, rerr := os.Stdin.Read(b)
		if n == 0 || rerr != nil {
			return strings.TrimSpace(string(buf)), rerr
		}
		switch b[0] {
		case '\r', '\n':
			return strings.TrimSpace(string(buf)), nil
		case 3: // ctrl-c
			return "", fmt.Errorf("cancelled")
		case 127, 8: // backspace
			if len(buf) > 0 {
				buf = buf[:len(buf)-1]
				fmt.Print("\b \b")
			}
		default:
			buf = append(buf, b[0])
			fmt.Print("•")
		}
	}
}
