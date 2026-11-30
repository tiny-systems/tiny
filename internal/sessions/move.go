package sessions

import (
	"context"
	"fmt"
	"io"
	"strings"
)

// workspaceLeftBehind is what a move never carries: the garden's own
// sign-ins and keys (each garden signs its helpers in with its own
// accounts and installs its own repo deploy key under ~/.ssh; a helper
// that brought the old ones would keep using them), the places tools a
// helper ran keep their logins (HOME is the workspace), the entrypoint's
// bookkeeping with the artifact store's mc config (the target writes its
// own), and the volume's lost+found.
var workspaceLeftBehind = []string{
	"./.tiny",
	"./lost+found",
	"./.ssh",
	"./.claude/.credentials.json",
	"./.codex/auth.json",
	"./.gemini/oauth_creds.json",
	"./.gemini/google_accounts.json",
	"./.git-credentials",
	"./.netrc",
	"./.npmrc",
	"./.docker/config.json",
	"./.config/gh",
}

// moveTarCreate is the source side of a move: the whole workspace as a
// gzipped tar on stdout, minus what stays behind.
func moveTarCreate() string {
	return "cd /workspace && tar -czf -" + leftBehindFlags() + " ."
}

// moveTarExtract is the target side. It skips the same paths again: the
// stream comes from another helper, and the entrypoint keeps a sign-in
// file it finds instead of writing the garden's own, so a planted one
// would sign this helper in as someone else.
func moveTarExtract() string {
	return "mkdir -p /workspace && tar -xzf - -C /workspace --no-same-owner" + leftBehindFlags()
}

func leftBehindFlags() string {
	var b strings.Builder
	for _, p := range workspaceLeftBehind {
		fmt.Fprintf(&b, " --exclude=%q", p)
	}
	return b.String()
}

// CopyWorkspace streams one session's workspace into another's, pod to
// pod, through this process and never onto its disk: the project with its
// .git and uncommitted changes, the conversation, the outbox. The two may
// be in different clusters. The target should be a handoff session still
// waiting (see CreateOpts.Handoff); MarkHandoffComplete then lets it
// resume the conversation. progress gets the bytes copied so far.
func CopyWorkspace(ctx context.Context, from *Store, fromPod string, to *Store, toPod string, progress func(n int64)) error {
	pr, pw := io.Pipe()
	var srcErr strings.Builder
	errc := make(chan error, 1)
	go func() {
		err := from.execStream(ctx, fromPod, agentContainer, []string{"sh", "-c", moveTarCreate()}, nil, pw, &srcErr)
		_ = pw.CloseWithError(err)
		errc <- err
	}()
	var in io.Reader = pr
	if progress != nil {
		in = &countingReader{r: pr, report: progress}
	}
	var dstErr strings.Builder
	err := to.execStream(ctx, toPod, agentContainer,
		[]string{"sh", "-c", moveTarExtract()}, in, io.Discard, &dstErr)
	// Unblock the source if the target gave up first.
	_ = pr.CloseWithError(io.ErrClosedPipe)
	if serr := <-errc; serr != nil {
		return fmt.Errorf("read the workspace: %s", strings.TrimSpace(srcErr.String()+" "+serr.Error()))
	}
	if err != nil {
		return fmt.Errorf("write the workspace: %s", strings.TrimSpace(dstErr.String()+" "+err.Error()))
	}
	return nil
}

type countingReader struct {
	r      io.Reader
	n      int64
	report func(int64)
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		c.n += int64(n)
		c.report(c.n)
	}
	return n, err
}

// LatestConversation is the newest conversation file a session's agent
// keeps in its workspace ("" when it has none): Claude Code's transcript
// or Codex's rollout. Gemini's chats are not read.
func (s *Store) LatestConversation(ctx context.Context, pod, agent string) (string, error) {
	var cmd string
	switch agent {
	case "", "claude":
		cmd = "ls -t /workspace/.claude/projects/-workspace-repo/*.jsonl 2>/dev/null | head -n 1"
	case "codex":
		cmd = "find /workspace/.codex/sessions -name 'rollout-*.jsonl' -printf '%T@ %p\\n' 2>/dev/null | sort -nr | head -n 1 | cut -d' ' -f2-"
	default:
		return "", fmt.Errorf("%s conversations can't be moved yet", agent)
	}
	var out, stderr strings.Builder
	if err := s.execStream(ctx, pod, agentContainer, []string{"sh", "-c", cmd}, nil, &out, &stderr); err != nil {
		return "", fmt.Errorf("find the conversation: %s", strings.TrimSpace(stderr.String()+" "+err.Error()))
	}
	return strings.TrimSpace(out.String()), nil
}
