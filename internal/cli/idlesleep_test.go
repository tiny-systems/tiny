package cli

import "testing"

func TestParseIdleSleep(t *testing.T) {
	for in, want := range map[string]int32{"30m": 30, "2h": 120, "1h30m": 90, "off": 0, "never": 0, "0": 0} {
		got, err := parseIdleSleep(in)
		if err != nil || got == nil || *got != want {
			t.Errorf("parseIdleSleep(%q) = %v, %v; want %d", in, got, err, want)
		}
	}
	if got, err := parseIdleSleep(""); err != nil || got != nil {
		t.Errorf("empty must mean the default (nil), got %v, %v", got, err)
	}
	for _, bad := range []string{"10s", "soon", "-5m"} {
		if _, err := parseIdleSleep(bad); err == nil {
			t.Errorf("parseIdleSleep(%q) accepted", bad)
		}
	}
	if s := describeIdleSleep(new(int32(90))); s != "after 1h30m of waiting" {
		t.Errorf("describe 90 = %q", s)
	}
}
