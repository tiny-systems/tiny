package main

// Playbook runs, from the pod's side: a seat stops itself when its run
// ends (an outcome, the run's time limit, or the lead gone), so seats end
// even when no client is open and the lead is asleep or deleted. A lead
// whose time is up records "timeout" and stops too. The rule mirrors
// internal/playbook.RunOver; the agent binary keeps no Kubernetes types.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

const (
	roleLabel    = "tinysystems.io/role"
	runLeadLabel = "tinysystems.io/run-lead"
	roleLead     = "lead"
	roleSeat     = "seat"
)

// runDoc is the part of a Session a run check reads.
type runDoc struct {
	Metadata struct {
		Labels map[string]string `json:"labels"`
	} `json:"metadata"`
	Spec struct {
		Playbook *struct {
			StartedAt  time.Time `json:"startedAt"`
			MaxMinutes int       `json:"maxMinutes"`
		} `json:"playbook"`
	} `json:"spec"`
	Status struct {
		Run *struct {
			Outcome string `json:"outcome"`
		} `json:"run"`
	} `json:"status"`
}

type runInfo struct {
	Role, Lead string
	Deadline   time.Time
	Outcome    string
	LeadGone   bool
}

func (d runDoc) deadline() time.Time {
	if d.Spec.Playbook == nil {
		return time.Time{}
	}
	return d.Spec.Playbook.StartedAt.Add(time.Duration(d.Spec.Playbook.MaxMinutes) * time.Minute)
}

func (d runDoc) outcome() string {
	if d.Status.Run == nil {
		return ""
	}
	return d.Status.Run.Outcome
}

// readRun says whether this session is in a run, and where the run stands.
func readRun(api *kubeAPI, self runDoc) (runInfo, bool) {
	switch self.Metadata.Labels[roleLabel] {
	case roleLead:
		if self.Spec.Playbook == nil {
			return runInfo{}, false
		}
		return runInfo{Role: roleLead, Deadline: self.deadline(), Outcome: self.outcome()}, true
	case roleSeat:
		lead := self.Metadata.Labels[runLeadLabel]
		r := runInfo{Role: roleSeat, Lead: lead}
		url := fmt.Sprintf("%s/apis/agents.tinysystems.io/v1alpha1/namespaces/%s/sessions/%s", api.base, api.ns, lead)
		resp, err := api.do(http.MethodGet, url, "", nil)
		if err != nil {
			return runInfo{}, false // unreachable is not gone: try again next tick
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode == http.StatusNotFound {
			r.LeadGone = true
			return r, true
		}
		var d runDoc
		bad := resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&d) != nil
		if bad || d.Spec.Playbook == nil {
			return runInfo{}, false
		}
		r.Deadline, r.Outcome = d.deadline(), d.outcome()
		return r, true
	}
	return runInfo{}, false
}

// runKeepsAwake: a session whose run is open doesn't idle-sleep, so the
// lead's rebuttal reaches its seats and the lead itself stays up.
func runKeepsAwake(r runInfo, inRun bool, now time.Time) bool {
	return inRun && !runOver(r, now)
}

func runOver(r runInfo, now time.Time) bool {
	return r.LeadGone || r.Outcome != "" || (!r.Deadline.IsZero() && !now.Before(r.Deadline))
}

// checkRun stops a session whose run is over.
func checkRun(api *kubeAPI, r runInfo, now time.Time) {
	if !runOver(r, now) || (r.Role == roleLead && r.Outcome != "") {
		return // a lead whose run finished is an ordinary session again
	}
	if _, err := os.Stat(sleptPath()); err == nil {
		return // already stopping
	}
	if r.Role == roleLead && r.Outcome == "" {
		if err := api.patch(api.sessionURL()+"/status", []byte(`{"status":{"run":{"outcome":"timeout"}}}`)); err != nil {
			fmt.Fprintf(os.Stderr, "run: cannot record the timeout: %v\n", err)
		}
	}
	if err := api.scaleToZero(); err != nil {
		fmt.Fprintf(os.Stderr, "run: the run is over but this session can't stop itself (run `tiny init`): %v\n", err)
		return
	}
	touch(sleptPath())
	if err := api.setAsleep(true); err != nil {
		fmt.Fprintf(os.Stderr, "run: stopped but cannot mark the session asleep: %v\n", err)
	}
	fmt.Fprintf(os.Stderr, "run: the playbook run is over; stopped\n")
}
