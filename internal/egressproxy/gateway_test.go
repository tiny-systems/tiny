package egressproxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// upstreamRecorder stands in for api.anthropic.com and remembers what
// arrived.
func upstreamRecorder(t *testing.T) (*httptest.Server, *http.Request) {
	t.Helper()
	got := &http.Request{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*got = *r.Clone(r.Context())
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: ok\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv, got
}

func gatewayFor(t *testing.T, upstream string, creds map[string]string) *Gateway {
	t.Helper()
	dir := t.TempDir()
	for k, v := range creds {
		if err := os.WriteFile(filepath.Join(dir, k), []byte(v+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	u, err := url.Parse(upstream)
	if err != nil {
		t.Fatal(err)
	}
	return NewGateway(u, dir)
}

func send(g *Gateway, path string, header http.Header) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"x"}`))
	req.Header = header
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, req)
	return rec
}

// The agent's placeholder never leaves the namespace: the subscription
// token replaces it, and other headers (the OAuth beta flag Claude Code
// sends with a subscription token) pass through.
func TestGatewaySwapsInTheSubscriptionToken(t *testing.T) {
	up, got := upstreamRecorder(t)
	g := gatewayFor(t, up.URL, map[string]string{OAuthTokenFile: "sk-ant-oat01-real"})
	h := http.Header{}
	h.Set("Authorization", "Bearer sk-ant-oat01-tiny-gateway-placeholder")
	h.Set("Anthropic-Beta", "oauth-2025-04-20")
	rec := send(g, "/v1/messages", h)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "data: ok") {
		t.Fatalf("status %d body %q", rec.Code, rec.Body.String())
	}
	if a := got.Header.Get("Authorization"); a != "Bearer sk-ant-oat01-real" {
		t.Fatalf("upstream Authorization = %q", a)
	}
	if got.Header.Get("Anthropic-Beta") != "oauth-2025-04-20" {
		t.Fatal("the beta header must pass through")
	}
	if got.URL.Path != "/v1/messages" {
		t.Fatalf("upstream path = %q", got.URL.Path)
	}
}

func TestGatewayUsesAnAPIKeyAsXAPIKey(t *testing.T) {
	up, got := upstreamRecorder(t)
	g := gatewayFor(t, up.URL, map[string]string{APIKeyFile: "sk-ant-api03-real"})
	h := http.Header{}
	h.Set("X-Api-Key", "sk-ant-api03-tiny-gateway-placeholder")
	if rec := send(g, "/v1/messages", h); rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
	if got.Header.Get("X-Api-Key") != "sk-ant-api03-real" || got.Header.Get("Authorization") != "" {
		t.Fatalf("upstream x-api-key=%q authorization=%q", got.Header.Get("X-Api-Key"), got.Header.Get("Authorization"))
	}
}

// Only the model API is relayed with the namespace's credential.
func TestGatewayRefusesOtherPaths(t *testing.T) {
	up, got := upstreamRecorder(t)
	g := gatewayFor(t, up.URL, map[string]string{OAuthTokenFile: "sk-ant-oat01-real"})
	if rec := send(g, "/api/oauth/profile", http.Header{}); rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", rec.Code)
	}
	if got.URL != nil {
		t.Fatal("a refused path reached upstream")
	}
}

// No credential stored is a clear 503 naming the fix, not an anonymous
// call upstream.
func TestGatewayWithoutACredential(t *testing.T) {
	up, got := upstreamRecorder(t)
	g := gatewayFor(t, up.URL, nil)
	rec := send(g, "/v1/messages", http.Header{})
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "tiny gateway on") {
		t.Fatalf("status %d body %q", rec.Code, rec.Body.String())
	}
	if got.URL != nil {
		t.Fatal("a request without a credential reached upstream")
	}
}

// Rotating the Secret takes effect on the next request.
func TestGatewayRereadsTheCredential(t *testing.T) {
	up, got := upstreamRecorder(t)
	g := gatewayFor(t, up.URL, map[string]string{OAuthTokenFile: "sk-ant-oat01-old"})
	send(g, "/v1/messages", http.Header{})
	if err := os.WriteFile(filepath.Join(g.credDir, OAuthTokenFile), []byte("sk-ant-oat01-new"), 0o600); err != nil {
		t.Fatal(err)
	}
	send(g, "/v1/messages", http.Header{})
	if got.Header.Get("Authorization") != "Bearer sk-ant-oat01-new" {
		t.Fatalf("after rotation upstream got %q", got.Header.Get("Authorization"))
	}
}

// limitedUpstream answers 429 to the tokens in limited (with a reset time)
// and 200 to the rest, and records which token each request carried.
func limitedUpstream(t *testing.T, limited map[string]bool, reset time.Time) (*httptest.Server, *[]string) {
	t.Helper()
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if string(body) != `{"model":"x"}` {
			t.Errorf("upstream body = %q", body)
		}
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		seen = append(seen, tok)
		if limited[tok] {
			w.Header().Set("Anthropic-Ratelimit-Unified-Reset", strconv.FormatInt(reset.Unix(), 10))
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error"}}`)
			return
		}
		_, _ = io.WriteString(w, "data: ok\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

// A limited main account hands the request to the next one; the agent sees
// a normal answer, and later requests skip the resting account until its
// reset time.
func TestGatewayFallsBackToTheNextAccountOnALimit(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	reset := now.Add(2 * time.Hour)
	limited := map[string]bool{"tok-main": true}
	up, seen := limitedUpstream(t, limited, reset)
	g := gatewayFor(t, up.URL, map[string]string{
		OAuthTokenFile:                    "tok-main",
		"account.work.oauth":              "tok-work",
		"account.b-spare.oauth":           "tok-spare",
		"account.notes.txt":               "ignored",
		AccountPrefix + "main" + ".oauth": "never-used",
	})
	g.now = func() time.Time { return now }
	h := http.Header{}
	h.Set("Authorization", "Bearer placeholder")
	if rec := send(g, "/v1/messages", h); rec.Code != 200 {
		t.Fatalf("status %d body %q", rec.Code, rec.Body.String())
	}
	// Labels go in order: b-spare before work.
	if got := strings.Join(*seen, ","); got != "tok-main,tok-spare" {
		t.Fatalf("tokens tried = %s", got)
	}
	*seen = nil
	if rec := send(g, "/v1/messages", h); rec.Code != 200 {
		t.Fatalf("second request: status %d", rec.Code)
	}
	if got := strings.Join(*seen, ","); got != "tok-spare" {
		t.Fatalf("resting account was tried again: %s", got)
	}
	// After the reset the main account is first again.
	*seen = nil
	delete(limited, "tok-main")
	g.now = func() time.Time { return reset.Add(time.Second) }
	send(g, "/v1/messages", h)
	if got := strings.Join(*seen, ","); got != "tok-main" {
		t.Fatalf("after the reset: %s", got)
	}
}

// When every account is limited, the agent gets Anthropic's own 429, from
// the account whose limit ends first.
func TestGatewayPassesTheLimitOnWhenEveryAccountRests(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	up, seen := limitedUpstream(t, map[string]bool{"tok-main": true, "tok-work": true}, now.Add(time.Hour))
	g := gatewayFor(t, up.URL, map[string]string{OAuthTokenFile: "tok-main", "account.work.oauth": "tok-work"})
	g.now = func() time.Time { return now }
	h := http.Header{}
	if rec := send(g, "/v1/messages", h); rec.Code != http.StatusTooManyRequests || !strings.Contains(rec.Body.String(), "rate_limit_error") {
		t.Fatalf("status %d body %q", rec.Code, rec.Body.String())
	}
	if got := strings.Join(*seen, ","); got != "tok-main,tok-work" {
		t.Fatalf("tokens tried = %s", got)
	}
	*seen = nil
	send(g, "/v1/messages", h)
	if len(*seen) != 1 {
		t.Fatalf("with all resting, one try expected: %v", *seen)
	}
}

func TestRestUntilBounds(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	resp := &http.Response{Header: http.Header{}}
	if got := restUntil(resp, now); !got.Equal(now.Add(time.Minute)) {
		t.Fatalf("default = %v", got.Sub(now))
	}
	resp.Header.Set("Retry-After", "5")
	if got := restUntil(resp, now); !got.Equal(now.Add(30 * time.Second)) {
		t.Fatalf("floor = %v", got.Sub(now))
	}
	resp.Header.Set("Anthropic-Ratelimit-Unified-Reset", strconv.FormatInt(now.Add(30*24*time.Hour).Unix(), 10))
	if got := restUntil(resp, now); !got.Equal(now.Add(7 * 24 * time.Hour)) {
		t.Fatalf("cap = %v", got.Sub(now))
	}
}

// With the shared retry budget used up, a request still goes, once,
// without the fallback.
func TestGatewaySendsOnceWhenTheRetryBudgetIsUsed(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	up, seen := limitedUpstream(t, map[string]bool{"tok-main": true}, now.Add(time.Hour))
	g := gatewayFor(t, up.URL, map[string]string{OAuthTokenFile: "tok-main", "account.work.oauth": "tok-work"})
	g.now = func() time.Time { return now }
	if !g.reserve(retryBudget) {
		t.Fatal("budget should start empty")
	}
	if rec := send(g, "/v1/messages", http.Header{}); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d", rec.Code)
	}
	if got := strings.Join(*seen, ","); got != "tok-main" {
		t.Fatalf("tokens tried = %s", got)
	}
	g.release(retryBudget)
	if g.held != 0 {
		t.Fatalf("held = %d", g.held)
	}
}
