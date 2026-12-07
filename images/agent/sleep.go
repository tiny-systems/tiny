package main

// Idle sleep: a session that has waited long enough for a message scales
// its own Deployment to zero. The workspace and transcript stay on the
// volume; the next message wakes it (the sender's client scales it back)
// and the new pod replays the transcript like after any restart.
//
// The pod is the one that decides, so a session sleeps even while every
// laptop is closed. The cluster lets it scale only its own Deployment,
// and only to zero (config/install: the tiny-session-sleep policy).

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// defaultIdleMinutes mirrors api/v1alpha1.DefaultIdleSleepMinutes.
const defaultIdleMinutes = 30

// busyCPU is the share of one core above which the container counts as
// working even while the agent waits: a build, a test run, a download the
// agent left going in the background.
const busyCPU = 0.10

func idleMinutes(v *int32) int {
	if v == nil {
		return defaultIdleMinutes
	}
	return int(*v)
}

func activeSchedules(list []schedule) bool {
	for _, sc := range list {
		if !sc.Paused && strings.TrimSpace(sc.Text) != "" {
			return true
		}
	}
	return false
}

// sleepInput is what the session's spec and status say this tick.
type sleepInput struct {
	minutes   int
	turn      string
	pending   bool // inbox messages not typed in yet
	schedules bool // schedules run on this pod's clock
	runOpen   bool // a lead whose playbook run is still open stays up
}

// shouldSleep is the whole rule. last is the newest sign of life.
func shouldSleep(now time.Time, in sleepInput, attached bool, last time.Time) bool {
	if in.minutes <= 0 || in.turn != turnIdle || in.pending || in.schedules || in.runOpen || attached {
		return false
	}
	return now.Sub(last) >= time.Duration(in.minutes)*time.Minute
}

// podStateDir replaces podDir in tests.
var podStateDir string

// podDir is per pod (an emptyDir), unlike the workspace: a fresh pod must
// not inherit the old one's idle clock.
func podDir() string {
	if podStateDir != "" {
		return podStateDir
	}
	exe, err := os.Executable()
	if err != nil {
		return os.TempDir()
	}
	return filepath.Dir(filepath.Dir(exe))
}

func awakePath() string { return filepath.Join(podDir(), "awake") }

// touch marks a sign of life now.
func touch(path string) {
	now := time.Now()
	if err := os.Chtimes(path, now, now); err != nil {
		_ = os.WriteFile(path, nil, 0o644)
	}
}

func mtime(path string) time.Time {
	st, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return st.ModTime()
}

// lastActivity is the newest of: this pod starting, the turn changing, a
// message typed in, the container burning CPU.
func lastActivity() time.Time {
	awake := awakePath()
	if _, err := os.Stat(awake); err != nil {
		touch(awake) // first tick of this pod: its clock starts now
	}
	last := mtime(awake)
	for _, p := range []string{filepath.Join(tinyDir, turnFileName), deliveredPath} {
		if t := mtime(p); t.After(last) {
			last = t
		}
	}
	return last
}

// cpuBusy samples the container's CPU since the previous tick and says
// whether it worked harder than busyCPU.
func cpuBusy(now time.Time) bool {
	path := filepath.Join(podDir(), "cpu-sample")
	usec := readCPUUsec()
	var prevUsec, prevNano int64
	if raw, err := os.ReadFile(path); err == nil {
		_, _ = fmt.Sscanf(string(raw), "%d %d", &prevUsec, &prevNano)
	}
	_ = os.WriteFile(path, fmt.Appendf(nil, "%d %d", usec, now.UnixNano()), 0o644)
	if prevNano == 0 || usec < prevUsec {
		return false
	}
	wall := now.Sub(time.Unix(0, prevNano))
	if wall <= 0 {
		return false
	}
	return float64(usec-prevUsec)/float64(wall.Microseconds()) > busyCPU
}

// attached says whether a person has the agent's terminal open.
func attached() bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	out, err := exec.Command(filepath.Join(filepath.Dir(exe), "tmux"), "list-clients", "-t", "main").Output()
	return err == nil && strings.TrimSpace(string(out)) != ""
}

func maybeSleep(api *kubeAPI, now time.Time, in sleepInput) {
	if in.minutes <= 0 {
		return
	}
	if cpuBusy(now) {
		touch(awakePath())
		return
	}
	if !shouldSleep(now, in, attached(), lastActivity()) {
		return
	}
	// Whatever happens next, the idle clock starts over: a refused sleep
	// is retried after another full wait, not every five seconds.
	touch(awakePath())
	// Scale first, mark after: a session marked asleep with its pod still
	// up reads as waking. The pod has its grace period to write the mark.
	if err := api.scaleToZero(); err != nil {
		fmt.Fprintf(os.Stderr, "sleep: cannot scale to zero (run `tiny init` to allow idle sleep): %v\n", err)
		return
	}
	// This pod is going: it must not clear the mark it is about to set.
	touch(sleptPath())
	if err := api.setAsleep(true); err != nil {
		fmt.Fprintf(os.Stderr, "sleep: scaled to zero but cannot mark the session asleep: %v\n", err)
	}
	fmt.Fprintf(os.Stderr, "sleep: idle for %d minutes, scaled to zero\n", in.minutes)
}

func sleptPath() string { return filepath.Join(podDir(), "slept") }

// wokeUp clears the asleep mark once this pod's agent takes input, so the
// session shows as waking until the first reply can actually start.
func wokeUp(api *kubeAPI, asleep, ready bool) {
	if !asleep || !ready {
		return
	}
	if _, err := os.Stat(sleptPath()); err == nil {
		return // the pod that went to sleep, in its last seconds
	}
	if err := api.setAsleep(false); err != nil {
		fmt.Fprintf(os.Stderr, "sleep: cannot clear the asleep mark: %v\n", err)
	}
}

func (a *kubeAPI) setAsleep(asleep bool) error {
	body := fmt.Appendf(nil, `{"status":{"asleep":%t}}`, asleep)
	return a.patch(a.sessionURL()+"/status", body)
}

func (a *kubeAPI) scaleToZero() error {
	url := fmt.Sprintf("%s/apis/apps/v1/namespaces/%s/deployments/%s-agent/scale", a.base, a.ns, a.session)
	return a.patch(url, []byte(`{"spec":{"replicas":0}}`))
}

func (a *kubeAPI) patch(url string, body []byte) error {
	resp, err := a.do(http.MethodPatch, url, "application/merge-patch+json", body)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		msg := make([]byte, 512)
		n, _ := resp.Body.Read(msg)
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(msg[:n])))
	}
	return nil
}
