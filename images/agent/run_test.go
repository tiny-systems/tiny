package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

var runStart = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

func TestRunOver(t *testing.T) {
	deadline := runStart.Add(30 * time.Minute)
	during, after := runStart.Add(10*time.Minute), runStart.Add(31*time.Minute)
	cases := []struct {
		name string
		r    runInfo
		now  time.Time
		want bool
	}{
		{"open", runInfo{Role: "seat", Deadline: deadline}, during, false},
		{"outcome set", runInfo{Role: "seat", Deadline: deadline, Outcome: "decided"}, during, true},
		{"time up", runInfo{Role: "seat", Deadline: deadline}, after, true},
		{"lead gone", runInfo{Role: "seat", Deadline: deadline, LeadGone: true}, during, true},
	}
	for _, c := range cases {
		if got := runOver(c.r, c.now); got != c.want {
			t.Errorf("%s: runOver = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestLeadDoesNotIdleSleepInOpenRun(t *testing.T) {
	now := time.Now()
	in := sleepInput{minutes: 30, turn: turnIdle, runOpen: true}
	if shouldSleep(now, in, false, now.Add(-time.Hour)) {
		t.Error("a lead with an open run went to sleep")
	}
}

// fakeAPI serves a lead and a seat and records writes.
type fakeAPI struct {
	mu      sync.Mutex
	lead    string // JSON of the lead session, "" for gone
	patches []string
}

func (f *fakeAPI) server(t *testing.T) *kubeAPI {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Method == http.MethodPatch {
			b, _ := io.ReadAll(r.Body)
			f.patches = append(f.patches, r.URL.Path+" "+string(b))
			_, _ = w.Write([]byte(`{}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/sessions/s-lead") && f.lead != "" {
			_, _ = w.Write([]byte(f.lead))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return &kubeAPI{base: srv.URL, ns: "agents", session: "s-1", c: srv.Client()}
}

const leadJSON = `{"metadata":{"name":"s-lead","labels":{"tinysystems.io/role":"lead","tinysystems.io/run":"s-lead"}},
  "spec":{"playbook":{"startedAt":"2026-12-07T10:00:00Z","maxMinutes":30}},"status":{"run":{"outcome":%q}}}`

func seatDoc() runDoc {
	var d runDoc
	d.Metadata.Labels = map[string]string{"tinysystems.io/role": "seat", "tinysystems.io/run-lead": "s-lead"}
	return d
}

func TestSeatStopsWhenRunEnds(t *testing.T) {
	f := &fakeAPI{lead: strings.Replace(leadJSON, "%q", `""`, 1)}
	api := f.server(t)
	r, ok := readRun(api, seatDoc())
	if !ok || r.Role != "seat" || !r.Deadline.Equal(runStart.Add(30*time.Minute)) {
		t.Fatalf("readRun = %+v, %v", r, ok)
	}
	podStateDir = t.TempDir()
	checkRun(api, r, runStart.Add(5*time.Minute))
	if len(f.patches) != 0 {
		t.Fatalf("a seat in an open run stopped: %v", f.patches)
	}
	f.lead = strings.Replace(leadJSON, "%q", `"decided"`, 1)
	r, _ = readRun(api, seatDoc())
	checkRun(api, r, runStart.Add(6*time.Minute))
	if len(f.patches) < 2 || !strings.Contains(f.patches[0], "/scale") ||
		!strings.Contains(f.patches[1], `"asleep":true`) {
		t.Fatalf("seat didn't stop: %v", f.patches)
	}
	f.lead = ""
	r, _ = readRun(api, seatDoc())
	if !r.LeadGone {
		t.Error("a missing lead wasn't noticed")
	}
}

func TestLeadTimeoutWritesOutcome(t *testing.T) {
	f := &fakeAPI{}
	api := f.server(t)
	var d runDoc
	d.Metadata.Labels = map[string]string{"tinysystems.io/role": "lead"}
	d.Spec.Playbook = &struct {
		StartedAt  time.Time `json:"startedAt"`
		MaxMinutes int       `json:"maxMinutes"`
	}{runStart, 30}
	r, ok := readRun(api, d)
	if !ok || r.Role != "lead" {
		t.Fatalf("readRun = %+v", r)
	}
	podStateDir = t.TempDir()
	checkRun(api, r, runStart.Add(31*time.Minute))
	if len(f.patches) == 0 || !strings.Contains(f.patches[0], `"outcome":"timeout"`) {
		t.Fatalf("patches %v", f.patches)
	}
}

// A lead whose run finished is an ordinary session again: woken later, it
// must not stop itself.
func TestFinishedLeadStaysUp(t *testing.T) {
	f := &fakeAPI{}
	api := f.server(t)
	podStateDir = t.TempDir()
	done := runInfo{Role: roleLead, Deadline: runStart.Add(30 * time.Minute), Outcome: "decided"}
	checkRun(api, done, runStart.Add(2*time.Hour))
	if len(f.patches) != 0 {
		t.Fatalf("a finished lead stopped itself: %v", f.patches)
	}
}

// Seats stay up while their run is open, so the lead's rebuttal reaches
// them; a lead too.
func TestRunKeepsAwake(t *testing.T) {
	open := runInfo{Role: roleSeat, Deadline: runStart.Add(30 * time.Minute)}
	if !runKeepsAwake(open, true, runStart.Add(time.Minute)) {
		t.Error("a seat in an open run may idle-sleep")
	}
	if runKeepsAwake(open, true, runStart.Add(31*time.Minute)) || runKeepsAwake(open, false, runStart) {
		t.Error("kept awake outside an open run")
	}
}
