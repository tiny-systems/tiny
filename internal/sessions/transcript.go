package sessions

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"strconv"
	"strings"
)

// transcriptScript finds the agent's newest session log and prints its
// path, size and the offset it starts reading at, then the bytes from
// there (at most limit). It takes only two integers; nothing a session
// controls reaches the shell. Claude Code's sub-agent logs (agent-*) are
// left out: they're the sub-agent's conversation, not this one. Gemini's
// sub-agents write under chats/<parent>/, which the pattern doesn't reach.
const transcriptScript = `off=$1; lim=$2
f=$(ls -t /workspace/.claude/projects/*/*.jsonl /workspace/.codex/sessions/*/*/*/rollout-*.jsonl /workspace/.gemini/tmp/*/chats/session-*.jsonl 2>/dev/null | grep -v '/agent-' | head -n 1)
[ -n "$f" ] || exit 0
s=$(wc -c < "$f" | tr -d ' ')
if [ "$off" -lt 0 ] || [ "$off" -gt "$s" ]; then off=$(( s > lim ? s - lim : 0 )); fi
printf '%s\n%s\n%s\n' "$f" "$s" "$off"
tail -c +$((off + 1)) "$f" | head -c "$lim"`

// TranscriptChunk is part of an agent's session log.
type TranscriptChunk struct {
	// Path is the log file; a new path means a new conversation.
	Path string
	// Size is the file's size when read; Start is where Data begins.
	Size, Start int64
	Data        []byte
}

// ReadTranscript reads the agent's newest session log from offset (or its
// last limit bytes when offset is negative or past the end). An empty
// Path means the agent hasn't written one yet.
func (s *Store) ReadTranscript(ctx context.Context, pod string, offset, limit int64) (TranscriptChunk, error) {
	if pod == "" {
		return TranscriptChunk{}, fmt.Errorf("the session has no running pod")
	}
	var out bytes.Buffer
	var stderr strings.Builder
	w := &capWriter{buf: &out, limit: limit + 4096}
	err := s.execStream(ctx, pod, agentContainer,
		[]string{"sh", "-c", transcriptScript, "sh", strconv.FormatInt(offset, 10), strconv.FormatInt(limit, 10)}, nil, w, &stderr)
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return TranscriptChunk{}, fmt.Errorf("read the transcript: %s", msg)
		}
		return TranscriptChunk{}, fmt.Errorf("read the transcript: %w", err)
	}
	return parseChunk(out.Bytes())
}

func parseChunk(b []byte) (TranscriptChunk, error) {
	if len(b) == 0 {
		return TranscriptChunk{}, nil
	}
	r := bufio.NewReader(bytes.NewReader(b))
	var head [3]string
	for i := range head {
		line, err := r.ReadString('\n')
		if err != nil {
			return TranscriptChunk{}, fmt.Errorf("read the transcript: short header")
		}
		head[i] = strings.TrimSuffix(line, "\n")
	}
	size, err1 := strconv.ParseInt(head[1], 10, 64)
	start, err2 := strconv.ParseInt(head[2], 10, 64)
	if err1 != nil || err2 != nil {
		return TranscriptChunk{}, fmt.Errorf("read the transcript: bad header")
	}
	rest := b[len(head[0])+len(head[1])+len(head[2])+3:]
	return TranscriptChunk{Path: head[0], Size: size, Start: start, Data: rest}, nil
}
