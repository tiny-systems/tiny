package sessions

import "testing"

func TestParseChunk(t *testing.T) {
	c, err := parseChunk([]byte("/workspace/.claude/projects/-workspace-repo/a.jsonl\n120\n100\n{\"type\":\"user\"}\n"))
	if err != nil || c.Path != "/workspace/.claude/projects/-workspace-repo/a.jsonl" || c.Size != 120 || c.Start != 100 || string(c.Data) != "{\"type\":\"user\"}\n" {
		t.Fatalf("%+v %v", c, err)
	}
	if c, err := parseChunk(nil); err != nil || c.Path != "" {
		t.Errorf("no log yet: %+v %v", c, err)
	}
	if _, err := parseChunk([]byte("only-a-path\n")); err == nil {
		t.Error("a short header must be an error")
	}
}
