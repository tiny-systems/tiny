package fleet

import (
	"context"
	"slices"
	"time"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/playbook"
	"github.com/tiny-systems/tiny/internal/sessions"
)

// PlaybookInfo is one playbook a greenhouse can run, for a picker.
type PlaybookInfo struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	// Input is what it works on: "pr" (owner/repo#123), "text" (a
	// question) or "repo".
	Input string `json:"input"`
	// Team marks the greenhouse's own playbooks, kept in its
	// tiny-playbooks ConfigMap; the rest ship with tiny.
	Team bool `json:"team,omitempty"`
	// Seats is the agent seats, People the teammate seats.
	Seats  int `json:"seats"`
	People int `json:"people,omitempty"`
	Quorum int `json:"quorum"`
	// Assistants are the assistants its seats and lead use.
	Assistants []string `json:"assistants,omitempty"`
	MaxMinutes int      `json:"maxMinutes"`
	// Error is why a team playbook can't be used; it is still listed.
	Error string `json:"error,omitempty"`
	// Unready says, one line per assistant, why this greenhouse can't run
	// it yet (a missing sign-in, a host the allow-list lacks): the refusal
	// Check would give, shown before anyone picks it.
	Unready []string `json:"unready,omitempty"`
}

// Playbooks lists the built-in playbooks and the greenhouse's own.
func (c *Client) Playbooks(ctx context.Context) ([]PlaybookInfo, error) {
	team, err := c.TeamPlaybooks(ctx)
	if err != nil {
		return nil, err
	}
	var out []PlaybookInfo
	ready := map[string]error{} // asked once per assistant
	for _, e := range playbook.Library(team) {
		info := PlaybookInfo{Name: e.Name, Team: e.Team}
		if e.Err != nil {
			info.Error = e.Err.Error()
			out = append(out, info)
			continue
		}
		p := e.Playbook
		info.Title, info.Description, info.Input = p.Title, p.Description, p.Input
		info.Seats, info.People = p.AgentSeats(), p.TotalSeats()-p.AgentSeats()
		info.Quorum, info.MaxMinutes = p.Decide.Quorum, p.Budget.MaxMinutes
		info.Assistants = []string{p.Lead.Agent}
		for _, pick := range p.AgentPicks() {
			a, _ := playbook.SplitPick(pick)
			if !slices.Contains(info.Assistants, a) {
				info.Assistants = append(info.Assistants, a)
			}
		}
		for _, a := range info.Assistants {
			err, ok := ready[a]
			if !ok {
				err = c.AgentReady(ctx, a)
				ready[a] = err
			}
			if err != nil {
				info.Unready = append(info.Unready, err.Error())
			}
		}
		out = append(out, info)
	}
	return out, nil
}

// RunRequest is what a person asks for when starting a run. Zero Seats or
// Quorum keeps the playbook's.
type RunRequest struct {
	Playbook string   `json:"playbook"`
	Input    string   `json:"input"`
	Seats    int      `json:"seats,omitempty"`
	Quorum   int      `json:"quorum,omitempty"`
	For      []string `json:"for,omitempty"`
}

func (r RunRequest) opts() sessions.RunOpts {
	return sessions.RunOpts{Playbook: r.Playbook, Input: r.Input,
		Options: playbook.Options{Seats: r.Seats, Quorum: r.Quorum, For: r.For}}
}

// CheckRun checks a run fits the greenhouse and has its assistants, and
// says what it will start: the seats, the time limit, the memory. Nothing
// is created.
func (c *Client) CheckRun(ctx context.Context, r RunRequest) (string, error) {
	plan, err := c.PlanRun(ctx, r.opts())
	if err != nil {
		return "", err
	}
	if plan.Playbook.Input == playbook.InputPR {
		pr, err := sessions.ParsePR(plan.Input)
		if err != nil {
			return "", err
		}
		if err := reachPR(ctx, pr); err != nil {
			return "", err
		}
	}
	return plan.Summary, nil
}

// reachPR is sessions.ReachPR, replaceable in tests.
var reachPR = sessions.ReachPR

// StartRun checks the run again and starts it, returning the run's id (its
// lead helper's name). A PR is fetched with this computer's git access and
// shipped into each seat.
func (c *Client) StartRun(ctx context.Context, r RunRequest) (string, error) {
	plan, err := c.PlanRun(ctx, r.opts())
	if err != nil {
		return "", err
	}
	return c.Store.StartRun(ctx, plan, r.Input)
}

// RunView is one run, counted from its seats as every client counts it.
type RunView struct {
	// Lead is the run's id and the name of the helper that leads it.
	Lead      string           `json:"lead"`
	Playbook  string           `json:"playbook"`
	Title     string           `json:"title,omitempty"`
	Input     string           `json:"input"`
	InputKind string           `json:"inputKind,omitempty"`
	StartedAt time.Time        `json:"startedAt"`
	Deadline  time.Time        `json:"deadline"`
	Seats     []SeatView       `json:"seats"`
	Votes     map[string]int32 `json:"votes"`
	Options   []string         `json:"options,omitempty"`
	Quorum    int32            `json:"quorum"`
	Decided   bool             `json:"decided,omitempty"`
	Decision  string           `json:"decision,omitempty"`
	// Open is true while a seat can still vote.
	Open bool `json:"open,omitempty"`
	// Over is true once the run has ended: decided and wrapped up, or past
	// its time limit.
	Over bool `json:"over,omitempty"`
	// Cleaned is true once its seats were deleted; the count was kept.
	Cleaned bool `json:"cleaned,omitempty"`
	// Summary is the lead's closing write-up.
	Summary string `json:"summary,omitempty"`
	Error   string `json:"error,omitempty"`
}

// SeatView is one seat of a run.
type SeatView struct {
	Name       string `json:"name"`
	Role       string `json:"role,omitempty"`
	Who        string `json:"who"`
	Human      bool   `json:"human,omitempty"`
	By         string `json:"by,omitempty"`
	State      string `json:"state"`
	Decision   string `json:"decision,omitempty"`
	Confidence int32  `json:"confidence,omitempty"`
	Findings   int    `json:"findings,omitempty"`
}

// Runs lists the greenhouse's playbook runs, newest first, each counted.
func (c *Client) Runs(ctx context.Context) ([]RunView, error) {
	leads, err := c.Store.Runs(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	out := make([]RunView, 0, len(leads))
	for i := range leads {
		lead := &leads[i]
		pr := lead.Spec.Playbook
		v := RunView{Lead: lead.Name, Playbook: pr.Name, Input: pr.Input, StartedAt: pr.StartedAt.Time,
			Deadline: playbook.Deadline(*pr), Cleaned: pr.Result != nil, Over: sessions.RunOver(lead, now)}
		if p, err := playbook.Parse([]byte(pr.Definition)); err == nil {
			v.Title, v.InputKind, v.Options = p.Title, p.Input, p.Verdict.Options
		}
		if r := lead.Status.Run; r != nil {
			v.Summary = r.Summary
		}
		t, _, err := c.RunTally(ctx, lead.Name)
		if err != nil {
			v.Error = err.Error()
			out = append(out, v)
			continue
		}
		v.Votes, v.Quorum, v.Decided, v.Decision, v.Open = t.Votes, t.Quorum, t.Decided, t.Decision, t.Open
		for _, s := range t.Seats {
			sv := SeatView{Name: s.Name, Role: s.Role, Human: s.Human, By: s.By, State: string(s.State),
				Decision: s.Decision, Confidence: s.Confidence, Findings: len(s.Findings)}
			sv.Who = playbook.DisplayName(s.Agent + modelSuffix(s.Model))
			if s.Human {
				sv.Who = "teammate"
			}
			v.Seats = append(v.Seats, sv)
		}
		out = append(out, v)
	}
	return out, nil
}

func modelSuffix(m string) string {
	if m == "" {
		return ""
	}
	return ":" + m
}

// CleanRuns deletes the seats and teammate questions of finished runs and
// returns what it deleted. Each lead stays, with the count and its
// conversation.
func (c *Client) CleanRuns(ctx context.Context) ([]string, error) {
	return c.Store.CleanRuns(ctx, time.Now())
}

// ForMe reports whether a question is addressed to the person this client
// signs in as: one with no addressees is for anyone. When the name can't
// be told, the question is shown, since the cluster refuses a wrong answer
// anyway.
func (c *Client) ForMe(ctx context.Context, q *agentsv1.Question) bool {
	if q == nil || len(q.Spec.For) == 0 {
		return true
	}
	id, err := c.Me(ctx)
	if err != nil {
		return true
	}
	return id.Matches(q.Spec.For)
}

// SeatQuestion reports whether a question is a teammate seat of a run.
func SeatQuestion(q *agentsv1.Question) bool {
	return q != nil && q.Labels[playbook.RunLabel] != ""
}
