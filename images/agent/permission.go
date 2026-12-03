package main

// Gemini CLI asks before some commands even in YOLO mode: when parts of a
// command came from text it doesn't trust (a web page, command output),
// and no setting turns that off. Nobody watches the terminal, so the
// prompt becomes a question in the app with the agent's own choices, and
// a watcher types the answer back into the prompt.
//
//	tiny-notify --gemini      Gemini's Notification hook (JSON on stdin)
//	tiny-notify --permission  the watcher, started detached by --gemini

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
)

// Gemini's choices, in its menu's order. The first is highlighted when
// the prompt opens, so Enter picks it; Escape declines.
const (
	answerAllowOnce = "Allow once"
	answerDecline   = "Decline"
)

const sidecar = "http://127.0.0.1:8080"

// permissionPID holds the running watcher's pid, so a new prompt retires
// the previous watcher instead of letting it answer the wrong prompt.
var permissionPID = "/workspace/.tiny/permission.pid"

// geminiNotification is the JSON Gemini CLI gives a Notification hook.
type geminiNotification struct {
	Type    string `json:"notification_type"`
	Message string `json:"message"`
	Details struct {
		Type     string `json:"type"`
		Title    string `json:"title"`
		Command  string `json:"command"`
		FileName string `json:"fileName"`
		Tool     string `json:"toolDisplayName"`
	} `json:"details"`
}

// permissionText is the card's text for one of Gemini's prompts.
func permissionText(n geminiNotification) string {
	d := n.Details
	switch d.Type {
	case kindExec:
		cmd := visible(strings.TrimSpace(d.Command))
		if tooLong(d.Command) {
			return "Gemini asks before running a command too long to show here, because parts of it came from text " +
				"it doesn't trust. Read it in the Assistant tab before allowing it there; from here you can only decline."
		}
		return "Gemini asks before running this command, because parts of it came from text " +
			"it doesn't trust (a web page or a command's output):\n\n" + cmd
	case "edit":
		return "Gemini asks before editing " + orElse(d.FileName, "a file") + "."
	case "mcp":
		return "Gemini asks before using " + orElse(d.Tool, d.Title) + "."
	}
	return "Gemini asks before " + orElse(d.Title, "going on") + "."
}

// kindExec is Gemini's name for a shell command prompt.
const kindExec = "exec"

// maxShown is the longest command a card shows. A longer one is never
// offered for approval from the card: an approval must cover everything
// it approves, so a cut-off command could hide its worst part.
const maxShown = 8000

func tooLong(cmd string) bool { return len([]rune(strings.TrimSpace(cmd))) > maxShown }

// visible makes control characters show (as \x1b, \u200b and so on), so nothing in
// a command can hide, move or recolour the text around it. Line breaks
// and tabs stay: commands span lines.
func visible(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case hidden(r):
			if r <= 0xff {
				fmt.Fprintf(&b, "\\x%02x", r)
			} else {
				fmt.Fprintf(&b, "\\u%04x", r)
			}
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// hidden reports characters that act instead of showing: every control
// (Cc) and format character (Cf: zero-width spaces, direction marks and
// overrides, and the like), and the line and paragraph separators.
func hidden(r rune) bool {
	return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp)
}

// permissionOptions are the choices a card offers: no Allow once for a
// command the card can't show whole.
func permissionOptions(n geminiNotification) []string {
	if n.Details.Type == kindExec && tooLong(n.Details.Command) {
		return []string{answerDecline}
	}
	return []string{answerAllowOnce, answerDecline}
}

func orElse(s, d string) string {
	if strings.TrimSpace(s) == "" {
		return d
	}
	return s
}

// geminiNotify handles Gemini's Notification hook: a tool permission
// prompt becomes a question with Gemini's choices and a watcher; anything
// else is the plain "waiting for you" note. It returns at once: Gemini
// waits for its hooks.
func geminiNotify(stdin io.Reader) map[string]string {
	var n geminiNotification
	_ = json.NewDecoder(io.LimitReader(stdin, 1<<20)).Decode(&n)
	if n.Type != "ToolPermission" {
		return map[string]string{keyMessage: "The agent is waiting for your input."}
	}
	body, _ := json.Marshal(map[string]any{
		keyReason:  "permission",
		keyMessage: permissionText(n),
		"options":  permissionOptions(n),
	})
	c := &http.Client{Timeout: 5 * time.Second}
	resp, err := c.Post(sidecar+"/attention", "application/json", bytes.NewReader(body))
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		QuestionID string `json:"questionId"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out) != nil || out.QuestionID == "" {
		return nil
	}
	startWatcher(out.QuestionID, permissionKey(n))
	return nil
}

// permissionKey is a piece of the prompt the watcher looks for on screen,
// so it never answers a different prompt.
func permissionKey(n geminiNotification) string {
	k := strings.Join(strings.Fields(orElse(n.Details.Command, orElse(n.Details.FileName, n.Details.Title))), " ")
	if r := []rune(k); len(r) > 24 {
		k = string(r[:24])
	}
	return k
}

func startWatcher(question, key string) {
	stopWatcher()
	exe, err := os.Executable()
	if err != nil {
		return
	}
	cmd := exec.Command(exe, "--permission", question, key)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if cmd.Start() == nil {
		_ = os.WriteFile(permissionPID, []byte(strconv.Itoa(cmd.Process.Pid)), 0o644)
		_ = cmd.Process.Release()
	}
}

func stopWatcher() {
	raw, err := os.ReadFile(permissionPID)
	if err != nil {
		return
	}
	if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && pid > 1 {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
	_ = os.Remove(permissionPID)
}

// promptOnScreen says whether Gemini's approval menu is showing, and
// whether it is the one about key.
func promptOnScreen(screen, key string) (menu, ours bool) {
	flat := strings.Join(strings.Fields(screen), " ")
	menu = strings.Contains(flat, answerAllowOnce) && strings.Contains(flat, "No, suggest changes")
	if !menu {
		return false, false
	}
	return true, key == "" || strings.Contains(flat, key)
}

// keysFor is what an answer types into the menu. Any other answer (the
// card cleared because someone attached to the terminal) types nothing:
// they answer it there.
func keysFor(answer string) (string, bool) {
	switch answer {
	case answerAllowOnce:
		return "Enter", true
	case answerDecline:
		return "Escape", true
	}
	return "", false
}

// watchPermission waits for the card's answer and types it into the
// prompt. It gives up once the prompt is gone (answered in the terminal,
// or Gemini moved on), so a late answer never lands anywhere else.
func watchPermission(question, key string) {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	tmux := filepath.Join(filepath.Dir(exe), "tmux")
	screen := func() string {
		out, _ := exec.Command(tmux, "capture-pane", "-p", "-t", "main").Output()
		return string(out)
	}
	c := &http.Client{Timeout: 5 * time.Second}
	gone := 0
	for range 24 * 60 * 30 { // a day at 2s
		time.Sleep(2 * time.Second)
		if _, ours := promptOnScreen(screen(), key); !ours {
			// The menu redraws; one miss isn't the end of it.
			if gone++; gone >= 3 {
				return
			}
			continue
		}
		gone = 0
		answer, ok := fetchAnswer(c, question)
		if !ok {
			continue
		}
		if keys, ok := keysFor(answer); ok {
			_ = exec.Command(tmux, "send-keys", "-t", "main", keys).Run()
		}
		_ = os.Remove(permissionPID)
		return
	}
}

// fetchAnswer asks the sidecar whether the question has an answer yet.
func fetchAnswer(c *http.Client, question string) (string, bool) {
	resp, err := c.Get(sidecar + "/answer?id=" + url.QueryEscape(question))
	if err != nil {
		return "", false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", false
	}
	var out struct {
		Answered bool   `json:"answered"`
		Answer   string `json:"answer"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out) != nil || !out.Answered {
		return "", false
	}
	return out.Answer, true
}
