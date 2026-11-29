package sessions

import "testing"

func TestParseDuKB(t *testing.T) {
	if kb, err := parseDuKB("123456\t/workspace\n"); err != nil || kb != 123456 {
		t.Fatalf("got %d, %v", kb, err)
	}
	for _, bad := range []string{"", "\n", "du: cannot read\n", "-5 /workspace"} {
		if _, err := parseDuKB(bad); err == nil {
			t.Errorf("parseDuKB(%q) accepted", bad)
		}
	}
}
