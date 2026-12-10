package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestChannelTargetDashMeansDirect(t *testing.T) {
	for in, want := range map[string]string{"-": "", "website": "website", " docs ": "docs"} {
		if got := channelTarget(in); got != want {
			t.Errorf("channelTarget(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestChannelSubcommandsCheckTheirArguments(t *testing.T) {
	for _, args := range [][]string{{"new"}, {"topic", "website"}, {"move", "fixer"}, {"archive"}} {
		cmd := newChannelCmd()
		cmd.SetArgs(args)
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "arg") {
			t.Errorf("args %v: want an argument error, got %v", args, err)
		}
	}
}
