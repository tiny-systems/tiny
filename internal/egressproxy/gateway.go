package egressproxy

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Credential files the gateway reads from its directory, one per kind.
// The directory is a Secret mounted into the proxy pod only.
const (
	OAuthTokenFile = "CLAUDE_CODE_OAUTH_TOKEN"
	APIKeyFile     = "ANTHROPIC_API_KEY"
)

// More accounts sit beside the main credential as account.<label>.oauth or
// account.<label>.apikey. They are tried in label order once the main one
// hits its usage limit.
const (
	// MainAccount labels the original credential.
	MainAccount   = "main"
	AccountPrefix = "account."
	AccountOAuth  = ".oauth"
	AccountAPIKey = ".apikey"
)

// maxRetryBody is the largest request the gateway keeps in memory so it
// can send it again with another account: the Messages API's own request
// limit. Bigger requests go once. retryBudget caps what all requests in
// flight may hold together, so a session flooding the gateway can't run
// the proxy (which every session's traffic goes through) out of memory;
// past it, requests go once, without the fallback.
const (
	maxRetryBody = 32 << 20
	retryBudget  = 128 << 20
)

// Gateway is the model gateway: an HTTP endpoint inside the namespace that
// forwards Claude API calls upstream and attaches the real credential on
// the way. Agent pods are given its address as ANTHROPIC_BASE_URL and hold
// only a placeholder, so a compromised session has no key to take.
//
// With several accounts stored, a request that comes back 429 (usage limit
// reached) is sent again with the next account that isn't resting, and the
// limited one rests until the reset time Anthropic gives. The agent never
// sees the limit.
//
// It forwards /v1/ only. Anything else Claude Code sends to its base URL
// is refused rather than relayed with the namespace's credential.
type Gateway struct {
	upstream *url.URL
	credDir  string
	proxy    *httputil.ReverseProxy
	base     http.RoundTripper
	now      func() time.Time

	mu      sync.Mutex
	resting map[string]time.Time // account label -> limited until
	held    int64                // request bytes kept for a retry, all requests
}

// reserve takes n bytes of the shared retry budget, if they're free.
func (g *Gateway) reserve(n int64) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.held+n > retryBudget {
		return false
	}
	g.held += n
	return true
}

func (g *Gateway) release(n int64) {
	g.mu.Lock()
	g.held -= n
	g.mu.Unlock()
}

// account is one credential the gateway can attach.
type account struct {
	label string // "main" for the original credential
	kind  string // OAuthTokenFile or APIKeyFile
	value string
}

// NewGateway forwards to upstream (https://api.anthropic.com in
// production) with the credentials found in credDir.
func NewGateway(upstream *url.URL, credDir string) *Gateway {
	g := &Gateway{upstream: upstream, credDir: credDir, base: http.DefaultTransport, now: time.Now, resting: map[string]time.Time{}}
	g.proxy = &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(upstream)
			r.Out.Host = upstream.Host
			// Whatever the agent sent is a placeholder; never forward it.
			r.Out.Header.Del("Authorization")
			r.Out.Header.Del("X-Api-Key")
		},
		Transport: roundTripFunc(g.roundTrip),
		// Streamed responses (server-sent events) must reach the agent as
		// they arrive, not when the turn ends.
		FlushInterval: -1,
		ErrorLog:      log.New(os.Stderr, "model gateway: ", log.LstdFlags),
	}
	return g
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// accounts reads the credentials on every request, so adding, rotating or
// removing one takes effect without restarting the proxy. The main
// credential comes first (a subscription token wins over an API key,
// matching Claude Code's own order), then the extra accounts by label.
func (g *Gateway) accounts() []account {
	var out []account
	for _, k := range []string{OAuthTokenFile, APIKeyFile} {
		if v := readCred(filepath.Join(g.credDir, k)); v != "" {
			out = append(out, account{label: MainAccount, kind: k, value: v})
			break
		}
	}
	entries, _ := os.ReadDir(g.credDir)
	var extra []account
	for _, e := range entries {
		label, kind, ok := ParseAccountFile(e.Name())
		if !ok {
			continue
		}
		if v := readCred(filepath.Join(g.credDir, e.Name())); v != "" {
			extra = append(extra, account{label: label, kind: kind, value: v})
		}
	}
	slices.SortFunc(extra, func(a, b account) int { return strings.Compare(a.label, b.label) })
	return append(out, extra...)
}

// ParseAccountFile reads an extra account's file name:
// account.<label>.oauth or account.<label>.apikey.
func ParseAccountFile(name string) (label, kind string, ok bool) {
	if !strings.HasPrefix(name, AccountPrefix) {
		return "", "", false
	}
	rest := strings.TrimPrefix(name, AccountPrefix)
	switch {
	case strings.HasSuffix(rest, AccountOAuth):
		label, kind = strings.TrimSuffix(rest, AccountOAuth), OAuthTokenFile
	case strings.HasSuffix(rest, AccountAPIKey):
		label, kind = strings.TrimSuffix(rest, AccountAPIKey), APIKeyFile
	default:
		return "", "", false
	}
	return label, kind, label != "" && label != MainAccount
}

func readCred(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// usable orders the accounts for one request: the ones not resting, in
// order, then (when every one is resting) the one whose limit ends first,
// so the agent gets Anthropic's own answer about the limit.
func (g *Gateway) usable(all []account) []account {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	var ready []account
	var soonest *account
	for i, a := range all {
		until, rests := g.resting[a.label]
		if !rests || !now.Before(until) {
			delete(g.resting, a.label)
			ready = append(ready, a)
			continue
		}
		if soonest == nil || until.Before(g.resting[soonest.label]) {
			soonest = &all[i]
		}
	}
	if len(ready) == 0 && soonest != nil {
		return []account{*soonest}
	}
	return ready
}

// rest marks an account limited until the time the 429 response names.
func (g *Gateway) rest(a account, resp *http.Response) {
	until := restUntil(resp, g.now())
	g.mu.Lock()
	g.resting[a.label] = until
	g.mu.Unlock()
	log.Printf("model gateway: account %q reached its limit; resting until %s", a.label, until.UTC().Format(time.RFC3339))
}

// restUntil reads when a limited account may be used again: Anthropic's
// unified reset (Unix seconds) for subscriptions, else Retry-After, else a
// minute. It is kept between 30 seconds and a week.
func restUntil(resp *http.Response, now time.Time) time.Time {
	until := now.Add(time.Minute)
	if s := resp.Header.Get("Anthropic-Ratelimit-Unified-Reset"); s != "" {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			until = time.Unix(n, 0)
		}
	} else if s := resp.Header.Get("Retry-After"); s != "" {
		if n, err := strconv.Atoi(s); err == nil {
			until = now.Add(time.Duration(n) * time.Second)
		}
	}
	if until.Before(now.Add(30 * time.Second)) {
		until = now.Add(30 * time.Second)
	}
	if until.After(now.Add(7 * 24 * time.Hour)) {
		until = now.Add(7 * 24 * time.Hour)
	}
	return until
}

// roundTrip sends the request with the first usable account, and on a 429
// again with the next, while there is one.
func (g *Gateway) roundTrip(r *http.Request) (*http.Response, error) {
	accts := g.usable(g.accounts())
	if len(accts) == 0 {
		return g.base.RoundTrip(r)
	}
	var body []byte
	retryable := len(accts) > 1 && r.ContentLength <= maxRetryBody
	if retryable && r.Body != nil && r.Body != http.NoBody {
		// Hold the most the body can be: its length when known.
		hold := int64(maxRetryBody)
		if r.ContentLength > 0 {
			hold = r.ContentLength
		}
		if !g.reserve(hold) {
			retryable = false
		} else {
			defer g.release(hold)
			b, err := io.ReadAll(io.LimitReader(r.Body, maxRetryBody+1))
			if err != nil {
				_ = r.Body.Close()
				return nil, err
			}
			if len(b) > maxRetryBody {
				// Too big to hold: send it once, with what was read
				// followed by the rest.
				r.Body = struct {
					io.Reader
					io.Closer
				}{io.MultiReader(bytes.NewReader(b), r.Body), r.Body}
				retryable = false
			} else {
				_ = r.Body.Close()
				body = b
			}
		}
	}
	for i, a := range accts {
		out := r.Clone(r.Context())
		if body != nil {
			out.Body = io.NopCloser(bytes.NewReader(body))
			out.ContentLength = int64(len(body))
		}
		if a.kind == OAuthTokenFile {
			out.Header.Set("Authorization", "Bearer "+a.value)
		} else {
			out.Header.Set("X-Api-Key", a.value)
		}
		resp, err := g.base.RoundTrip(out)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusTooManyRequests {
			return resp, nil
		}
		g.rest(a, resp)
		if !retryable || i == len(accts)-1 {
			return resp, nil
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		log.Printf("model gateway: trying account %q", accts[i+1].label)
	}
	return nil, nil // not reached
}

func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.URL.Path, "/v1/") {
		http.Error(w, "tiny model gateway: only /v1/ is forwarded", http.StatusNotFound)
		return
	}
	if len(g.accounts()) == 0 {
		http.Error(w, "tiny model gateway: no Claude credential is stored for this namespace — run `tiny gateway on` or `tiny setup`", http.StatusServiceUnavailable)
		return
	}
	log.Printf("model gateway: %s %s", r.Method, r.URL.Path)
	g.proxy.ServeHTTP(w, r)
}
