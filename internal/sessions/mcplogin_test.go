package sessions

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"
)

// On a terminal Claude Code prints the sign-in link as a hyperlink: an
// OSC 8 escape before it and a bell after. The link must stop at those.
func TestSignInLinkOnATerminal(t *testing.T) {
	link := "https://example.com/authorize?redirect_uri=http%3A%2F%2Flocalhost%3A47101%2Fcallback&state=s"
	line := "  \x1b]8;;" + link + "\a" + link + "\x1b]8;;\a"
	if got := signInLink.FindString(line); got != link {
		t.Fatalf("link = %q, want %q", got, link)
	}
}

func TestCatchCallback(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const port = 47199
	back, err := catchCallback(ctx, port)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := catchCallback(ctx, port); err == nil {
		t.Fatal("a second listener on a busy port should fail")
	}
	get := func(path string) int {
		t.Helper()
		resp, err := http.Get("http://localhost:47199" + path)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if code := get("/favicon.ico"); code != http.StatusNotFound {
		t.Fatalf("a stray request answered %d", code)
	}
	if code := get("/callback?code=abc&state=xyz"); code != http.StatusOK {
		t.Fatalf("the callback answered %d", code)
	}
	select {
	case u := <-back:
		if u != "http://localhost:47199/callback?code=abc&state=xyz" {
			t.Fatalf("came back with %q", u)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the callback was not passed on")
	}
	cancel()
	time.Sleep(100 * time.Millisecond)
	if _, err := catchCallback(t.Context(), port); err != nil {
		t.Fatalf("the port was not freed: %v", err)
	}
}
