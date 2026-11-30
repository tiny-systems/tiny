package sessions

import (
	"testing"
)

func TestWorkspacePathStaysInBrowsableFolders(t *testing.T) {
	for rel, want := range map[string]string{
		"repo":            "/workspace/repo",
		"repo/src/":       "/workspace/repo/src",
		"uploads/a.png":   "/workspace/uploads/a.png",
		"outbox":          "/workspace/outbox",
		".ssh":            "",
		".claude/x":       "",
		"":                "",
		"repo/../.ssh":    "",
		"/etc/passwd":     "",
		"repo/../../etc":  "",
		"repository/file": "",
	} {
		got, err := WorkspacePath(rel)
		if want == "" {
			if err == nil {
				t.Errorf("WorkspacePath(%q) = %q, want refused", rel, got)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("WorkspacePath(%q) = %q, %v; want %q", rel, got, err, want)
		}
	}
}

func TestParseFileListFoldersFirstWithoutGit(t *testing.T) {
	out := "f\t3400\t1790630506.79\tREADME.md\n" +
		"d\t4096\t1790630499.10\tinternal\n" +
		"d\t4096\t1790630499.10\t.git\n" +
		"f\t49\t1790630499.10\tgo.mod\n" +
		"d\t4096\t1790630499.10\tDocs\n" +
		"garbage line\n"
	got := parseFileList(out, true)
	names := make([]string, 0, len(got))
	for _, e := range got {
		names = append(names, e.Name)
	}
	want := []string{"Docs", "internal", "go.mod", "README.md"}
	if len(names) != len(want) {
		t.Fatalf("names = %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("names = %v, want %v", names, want)
		}
	}
	if got[0].Size != 0 || !got[0].Dir {
		t.Errorf("a folder has no size: %+v", got[0])
	}
	if got[3].Size != 3400 || got[3].Modified.Unix() != 1790630506 {
		t.Errorf("README.md = %+v", got[3])
	}
	// Outside the project root a folder named .git is just a folder.
	if n := len(parseFileList(out, false)); n != 5 {
		t.Errorf("outside the project root got %d entries, want 5", n)
	}
}
