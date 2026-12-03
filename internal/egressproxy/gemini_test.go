package egressproxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

// The agent's placeholder never leaves; the stored key goes upstream, on
// the path without /gemini, and only the Gemini API is relayed.
func TestGeminiGatewayAttachesTheKey(t *testing.T) {
	var got *http.Request
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Clone(r.Context())
		_, _ = io.WriteString(w, "data: ok\n\n")
	}))
	defer up.Close()
	dir := t.TempDir()
	u, _ := url.Parse(up.URL)
	h := Routes(http.NotFoundHandler(), NewGeminiGateway(u, dir))

	do := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.Header.Set("X-Goog-Api-Key", "tiny-gateway-placeholder")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	if w := do("/gemini/v1beta/models/gemini-3-flash:streamGenerateContent?alt=sse"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("no key stored: %d", w.Code)
	}
	if err := os.WriteFile(filepath.Join(dir, GeminiKeyFile), []byte("real-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := do("/gemini/v1beta/models/gemini-3-flash:streamGenerateContent?alt=sse&key=tiny-gateway-placeholder")
	if w.Code != http.StatusOK || got == nil {
		t.Fatalf("forward: %d %s", w.Code, w.Body.String())
	}
	if got.URL.Path != "/v1beta/models/gemini-3-flash:streamGenerateContent" || got.URL.Query().Get("alt") != "sse" || got.URL.Query().Has("key") {
		t.Errorf("upstream got %s", got.URL)
	}
	if k := got.Header.Get("X-Goog-Api-Key"); k != "real-key" {
		t.Errorf("upstream key %q", k)
	}
	for _, path := range []string{"/gemini/upload/x", "/gemini", "/geminiv1beta/models"} {
		got = nil
		if w := do(path); w.Code == http.StatusOK || got != nil {
			t.Errorf("%s was relayed", path)
		}
	}
}
