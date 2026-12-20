package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestMemberAddNeedsName(t *testing.T) {
	for _, args := range [][]string{{"add"}, {"rm"}} {
		cmd := newMemberCmd()
		cmd.SetArgs(args)
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "arg") {
			t.Errorf("tiny member %s with no name: %v, want an argument error", args[0], err)
		}
	}
}

func TestMemberAddRefusesBadNameBeforeTouchingAnything(t *testing.T) {
	cmd := newMemberCmd()
	cmd.SetArgs([]string{"add", "Yuliya"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "lowercase") {
		t.Fatalf("tiny member add Yuliya: %v, want the name rule", err)
	}
}

func TestMemberKeyPath(t *testing.T) {
	if got := memberKeyPath("yuliya", ""); got != "yuliya.kubeconfig" {
		t.Errorf("default path = %q", got)
	}
	if got := memberKeyPath("yuliya", "/tmp/k"); got != "/tmp/k" {
		t.Errorf("explicit path = %q", got)
	}
}
