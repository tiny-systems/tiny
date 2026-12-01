package sessions

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// FileEntry is one item of a folder in a session's workspace.
type FileEntry struct {
	Name     string    `json:"name"`
	Dir      bool      `json:"dir"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
}

// Folders of the workspace a person may browse: the project, files sent
// to the agent, and its outbox. Sign-ins (.ssh, .claude, .codex…) and the
// agent's own bookkeeping sit beside them and are never listed.
const (
	projectFolder = "repo"
	gitFolder     = ".git"
)

var browsable = []string{projectFolder, "uploads", "outbox"}

// WorkspacePath turns a folder relative to /workspace into an absolute
// path, refusing anything outside the browsable folders.
func WorkspacePath(rel string) (string, error) {
	clean := path.Clean("/" + strings.TrimSpace(rel))
	top, _, _ := strings.Cut(strings.TrimPrefix(clean, "/"), "/")
	if !slices.Contains(browsable, top) || strings.Contains(rel, "..") {
		return "", fmt.Errorf("%q isn't a folder you can browse", rel)
	}
	return workspaceDir + clean, nil
}

const workspaceDir = "/workspace"

// ListFiles lists one folder of a session's workspace (rel is relative to
// /workspace: "repo", "repo/src", "uploads"). Folders come first, then
// files, each by name; a project's .git is left out. The path goes to
// find as an argument, never through a shell.
func (s *Store) ListFiles(ctx context.Context, pod, rel string) ([]FileEntry, error) {
	if pod == "" {
		return nil, fmt.Errorf("the helper has no running pod; resume it to see its files")
	}
	dir, err := WorkspacePath(rel)
	if err != nil {
		return nil, err
	}
	var out, stderr strings.Builder
	if err := s.execStream(ctx, pod, agentContainer,
		[]string{"find", dir, "-mindepth", "1", "-maxdepth", "1", "-printf", `%y\t%s\t%T@\t%f\n`}, nil, &out, &stderr); err != nil {
		if msg := strings.TrimSpace(stderr.String()); strings.Contains(msg, "No such file") {
			return nil, nil
		}
		return nil, fmt.Errorf("list %s: %s", rel, strings.TrimSpace(stderr.String()+" "+err.Error()))
	}
	return parseFileList(out.String(), dir == workspaceDir+"/"+projectFolder), nil
}

func parseFileList(out string, projectRoot bool) []FileEntry {
	var list []FileEntry
	for line := range strings.SplitSeq(out, "\n") {
		parts := strings.SplitN(line, "\t", 4)
		if len(parts) != 4 || parts[3] == "" {
			continue
		}
		if projectRoot && parts[3] == gitFolder {
			continue
		}
		e := FileEntry{Name: parts[3], Dir: parts[0] == "d"}
		if !e.Dir {
			e.Size, _ = strconv.ParseInt(parts[1], 10, 64)
		}
		if secs, err := strconv.ParseFloat(parts[2], 64); err == nil {
			e.Modified = time.Unix(int64(secs), 0).UTC()
		}
		list = append(list, e)
	}
	slices.SortFunc(list, func(a, b FileEntry) int {
		if a.Dir != b.Dir {
			if a.Dir {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return list
}

// FolderSize is how much one browsable folder holds: Total is every file
// under it, a project's .git excepted (that is Git); Dirs is each folder
// directly inside it.
type FolderSize struct {
	Total int64            `json:"total"`
	Git   int64            `json:"git,omitempty"`
	Dirs  map[string]int64 `json:"dirs"`
}

// FolderSizes measures a folder with one du pass (bytes of file content,
// as ListFiles reports a file's size). A big tree can take seconds, so
// it's a call of its own, made after the listing shows.
func (s *Store) FolderSizes(ctx context.Context, pod, rel string) (FolderSize, error) {
	if pod == "" {
		return FolderSize{}, fmt.Errorf("the helper has no running pod; resume it to see its files")
	}
	dir, err := WorkspacePath(rel)
	if err != nil {
		return FolderSize{}, err
	}
	var out, stderr strings.Builder
	// du exits non-zero on a file it can't read but still prints the rest.
	err = s.execStream(ctx, pod, agentContainer, []string{"du", "-b", "--max-depth=1", dir}, nil, &out, &stderr)
	if out.Len() == 0 && err != nil {
		return FolderSize{}, fmt.Errorf("measure %s: %s", rel, strings.TrimSpace(stderr.String()+" "+err.Error()))
	}
	return parseDu(out.String(), dir, dir == workspaceDir+"/"+projectFolder), nil
}

func parseDu(out, dir string, projectRoot bool) FolderSize {
	fs := FolderSize{Dirs: map[string]int64{}}
	for line := range strings.SplitSeq(out, "\n") {
		size, p, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		n, err := strconv.ParseInt(strings.TrimSpace(size), 10, 64)
		if err != nil {
			continue
		}
		switch name := strings.TrimPrefix(p, dir+"/"); {
		case p == dir:
			fs.Total = n
		case projectRoot && name == gitFolder:
			fs.Git = n
		default:
			fs.Dirs[name] = n
		}
	}
	fs.Total -= fs.Git
	return fs
}
