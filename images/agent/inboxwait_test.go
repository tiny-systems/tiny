package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// deliver says why a message still waits, so the app can tell the person
// instead of a bare "sent".
func TestDeliverSaysWhy(t *testing.T) {
	dir := t.TempDir()
	deliveredPath = filepath.Join(dir, "delivered")
	queueSentPath = filepath.Join(dir, "queue-sent")
	msg := []inboxMessage{{ID: "m-1", Text: "hello"}}
	queued := []inboxMessage{{ID: "m-2", Text: "later", Queued: true}}
	const agentClaude, agentGemini = "claude", "gemini"
	const idleGemini = " *   Type your message or @path/to/file\n YOLO Ctrl+Y"

	cases := []struct {
		name, agent, screen, turn string
		inbox                     []inboxMessage
		want                      string
	}{
		{"nothing waits", agentClaude, "booting…", "", nil, ""},
		{"prompt not up", agentClaude, "booting…", "", msg, waitStarting},
		{"approval menu open", agentGemini, geminiMenu, "", msg, waitApproval},
		{"box won't clear", agentGemini, " *  old prompt\n YOLO Ctrl+Y", "", msg, waitInput},
		{"queued behind a turn", agentGemini, idleGemini, turnBusy, queued, waitBusy},
		{"delivered", agentGemini, idleGemini, "", msg, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TINY_AGENT", tc.agent)
			got := deliver(fakeTmux(t, tc.screen), tc.inbox, nil, map[string]bool{}, tc.turn)
			if got != tc.want {
				t.Fatalf("deliver = %q, want %q", got, tc.want)
			}
		})
	}
	if !readDelivered()["m-1"] {
		t.Fatal("the delivered message wasn't recorded")
	}
}

// recordWait writes the Session only when the reason changes, and clears
// the field with null once nothing waits.
func TestRecordWaitWritesOnChange(t *testing.T) {
	waitPath = filepath.Join(t.TempDir(), "inbox-wait")
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || !strings.HasSuffix(r.URL.Path, "/status") {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
	}))
	defer srv.Close()
	api := &kubeAPI{base: srv.URL, ns: "agents", session: "s-1", c: srv.Client()}

	recordWait(api, "")           // no record yet: written once to be sure
	recordWait(api, "")           // unchanged
	recordWait(api, waitStarting) // changed
	recordWait(api, waitStarting) // unchanged
	recordWait(api, "")           // cleared
	if len(bodies) != 3 {
		t.Fatalf("%d writes, want 3: %q", len(bodies), bodies)
	}
	if bodies[0] != `{"status":{"inboxWait":null}}` || bodies[2] != bodies[0] {
		t.Fatalf("clearing writes %q / %q", bodies[0], bodies[2])
	}
	if !strings.Contains(bodies[1], `"reason":"starting"`) || !strings.Contains(bodies[1], `"since":"`) {
		t.Fatalf("reason write = %s", bodies[1])
	}
}
