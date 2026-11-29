package sessions

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// WorkspaceBytes measures a running session's workspace with du, inside
// its agent container. It walks every file, so callers cache the answer:
// on a big workspace (node_modules, build output) it takes seconds.
func (s *Store) WorkspaceBytes(ctx context.Context, pod string) (int64, error) {
	if pod == "" {
		return 0, fmt.Errorf("the session has no running pod")
	}
	var out, stderr strings.Builder
	// -x stays on the workspace volume; errors on unreadable files still
	// leave a total on stdout, so only a missing number is a failure.
	err := s.execStream(ctx, pod, agentContainer, []string{"sh", "-c", "du -skx /workspace 2>/dev/null"}, nil, &out, &stderr)
	kb, perr := parseDuKB(out.String())
	if perr != nil {
		if err != nil {
			return 0, fmt.Errorf("measure the workspace: %w", err)
		}
		return 0, perr
	}
	return kb * 1024, nil
}

// parseDuKB reads the kilobytes from du -sk's "<kb>\t<path>" line.
func parseDuKB(out string) (int64, error) {
	f := strings.Fields(out)
	if len(f) == 0 {
		return 0, fmt.Errorf("measure the workspace: du printed nothing")
	}
	kb, err := strconv.ParseInt(f[0], 10, 64)
	if err != nil || kb < 0 {
		return 0, fmt.Errorf("measure the workspace: unexpected du output %q", strings.TrimSpace(out))
	}
	return kb, nil
}
