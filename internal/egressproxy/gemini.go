package egressproxy

import (
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// GeminiKeyFile is the Gemini API key the gateway attaches, beside the
// Claude credential in the same directory.
const GeminiKeyFile = "GEMINI_API_KEY"

// GeminiPrefix is where the gateway serves Gemini: agents get
// http://<proxy>:<port>/gemini as GOOGLE_GEMINI_BASE_URL.
const GeminiPrefix = "/gemini"

// geminiVersions are the API paths Gemini CLI uses; anything else sent to
// the gateway is refused rather than relayed with the namespace's key.
var geminiVersions = []string{"/v1beta/", "/v1/", "/v1alpha/"}

// GeminiGateway forwards Gemini API calls upstream and attaches the real
// key on the way. Agents hold a placeholder key, so a compromised session
// has none to take, and printing its environment shows nothing.
type GeminiGateway struct {
	credDir string
	proxy   *httputil.ReverseProxy
}

// NewGeminiGateway forwards to upstream
// (https://generativelanguage.googleapis.com in production).
func NewGeminiGateway(upstream *url.URL, credDir string) *GeminiGateway {
	g := &GeminiGateway{credDir: credDir}
	g.proxy = &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(upstream)
			r.Out.Host = upstream.Host
			r.Out.URL.Path = strings.TrimPrefix(r.In.URL.Path, GeminiPrefix)
			r.Out.URL.RawPath = ""
			// Whatever the agent sent is a placeholder; never forward it.
			q := r.Out.URL.Query()
			q.Del("key")
			r.Out.URL.RawQuery = q.Encode()
			r.Out.Header.Del("Authorization")
			r.Out.Header.Set("X-Goog-Api-Key", g.key())
		},
		FlushInterval: -1, // streamed answers reach the agent as they come
		ErrorLog:      log.New(os.Stderr, "gemini gateway: ", log.LstdFlags),
	}
	return g
}

// key is read on every request, so a new key takes effect without a
// restart.
func (g *GeminiGateway) key() string {
	return readCred(filepath.Join(g.credDir, GeminiKeyFile))
}

func (g *GeminiGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, GeminiPrefix)
	allowed := false
	for _, v := range geminiVersions {
		allowed = allowed || strings.HasPrefix(rest, v)
	}
	if !strings.HasPrefix(r.URL.Path, GeminiPrefix+"/") || !allowed {
		http.Error(w, "tiny model gateway: only the Gemini API is forwarded", http.StatusNotFound)
		return
	}
	if g.key() == "" {
		http.Error(w, "tiny model gateway: no Gemini API key is stored for this namespace — add one with tiny setup or the app", http.StatusServiceUnavailable)
		return
	}
	log.Printf("gemini gateway: %s %s", r.Method, rest)
	g.proxy.ServeHTTP(w, r)
}

// Routes serves Claude on /v1/ and Gemini under /gemini/ from one port.
func Routes(claude, gemini http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, GeminiPrefix+"/") {
			gemini.ServeHTTP(w, r)
			return
		}
		claude.ServeHTTP(w, r)
	})
}
