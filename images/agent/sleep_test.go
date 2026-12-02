package main

import (
	"os"
	"testing"
	"time"
)

func TestShouldSleep(t *testing.T) {
	now := time.Now()
	long, short := now.Add(-31*time.Minute), now.Add(-29*time.Minute)
	waiting := sleepInput{minutes: 30, turn: turnIdle}
	cases := []struct {
		name     string
		in       sleepInput
		attached bool
		last     time.Time
		want     bool
	}{
		{"waited long enough", waiting, false, long, true},
		{"not long enough", waiting, false, short, false},
		{"switched off", sleepInput{minutes: 0, turn: turnIdle}, false, long, false},
		{"mid-turn", sleepInput{minutes: 30, turn: turnBusy}, false, long, false},
		{"turn unknown", sleepInput{minutes: 30}, false, long, false},
		{"mail not typed in yet", sleepInput{minutes: 30, turn: turnIdle, pending: true}, false, long, false},
		{"has schedules", sleepInput{minutes: 30, turn: turnIdle, schedules: true}, false, long, false},
		{"terminal open", waiting, true, long, false},
	}
	for _, c := range cases {
		if got := shouldSleep(now, c.in, c.attached, c.last); got != c.want {
			t.Errorf("%s: shouldSleep = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestIdleMinutesAndSchedules(t *testing.T) {
	zero, two := int32(0), int32(120)
	if idleMinutes(nil) != defaultIdleMinutes || idleMinutes(&zero) != 0 || idleMinutes(&two) != 120 {
		t.Fatal("idleMinutes: unset is the default, 0 is never")
	}
	if activeSchedules([]schedule{{Text: "standup", Paused: true}, {Text: "  "}}) {
		t.Fatal("paused or empty schedules keep a session awake")
	}
	if !activeSchedules([]schedule{{Text: "standup"}}) {
		t.Fatal("a live schedule must keep the session awake")
	}
}

// A pod's idle clock starts when the pod does, not when the workspace's
// files were last touched by an earlier pod.
func TestLastActivityStartsWithThePod(t *testing.T) {
	dir := t.TempDir()
	oldTiny, oldDelivered := tinyDir, deliveredPath
	t.Cleanup(func() { tinyDir, deliveredPath, podStateDir = oldTiny, oldDelivered, "" })
	tinyDir, deliveredPath, podStateDir = dir, dir+"/inbox-delivered", t.TempDir()
	markTurn(turnIdle)
	hourAgo := time.Now().Add(-time.Hour)
	_ = osChtimes(dir+"/"+turnFileName, hourAgo)
	if last := lastActivity(); time.Since(last) > time.Minute {
		t.Fatalf("last activity %s ago on a fresh pod", time.Since(last))
	}
}

func osChtimes(path string, at time.Time) error { return os.Chtimes(path, at, at) }

// The pod that put itself to sleep never clears the mark in its last
// seconds, and nothing is cleared before the agent takes input.
func TestWokeUpGuards(t *testing.T) {
	podStateDir = t.TempDir()
	t.Cleanup(func() { podStateDir = "" })
	wokeUp(nil, true, false) // not ready: no call (a nil api would panic)
	wokeUp(nil, false, true) // not asleep
	touch(sleptPath())
	wokeUp(nil, true, true) // the pod going to sleep
}
