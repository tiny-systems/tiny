package sessions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1 "github.com/tiny-systems/tiny/api/v1alpha1"
	"github.com/tiny-systems/tiny/internal/playbook"
	"github.com/tiny-systems/tiny/internal/workload"
)

// RunOpts is what a person asks for when starting a run.
type RunOpts struct {
	Playbook string
	Input    string
	Options  playbook.Options
}

// RunPlan is a checked run, ready for the person's one approval.
type RunPlan struct {
	Playbook     *playbook.Playbook
	Source       []byte
	Input        string // as checked: a PR in owner/repo#N form
	Summary      string
	MemoryNeeded resource.Quantity
}

// TeamPlaybooks reads the greenhouse's own playbooks (the tiny-playbooks
// ConfigMap); none is fine.
func (s *Store) TeamPlaybooks(ctx context.Context) (map[string]string, error) {
	cm := &corev1.ConfigMap{}
	err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: playbook.TeamConfigMap}, cm)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read team playbooks: %w", err)
	}
	return cm.Data, nil
}

// PlanRun resolves the playbook, applies the person's changes, and checks
// the greenhouse can hold the run and has its assistants, before anything
// is created.
func (s *Store) PlanRun(ctx context.Context, o RunOpts) (*RunPlan, error) {
	team, err := s.TeamPlaybooks(ctx)
	if err != nil {
		return nil, err
	}
	base, src, err := playbook.Find(team, o.Playbook)
	if err != nil {
		return nil, err
	}
	p, err := base.Apply(o.Options)
	if err != nil {
		return nil, err
	}
	switch p.Input {
	case playbook.InputPR:
		pr, err := ParsePR(o.Input)
		if err != nil {
			return nil, err
		}
		o.Input = pr.String() // the PR as tiny reads it, never extra text
	default:
		if strings.TrimSpace(o.Input) == "" {
			return nil, fmt.Errorf("playbook %s needs a question or text to work on", p.Name)
		}
	}
	if len(o.Input) > 8000 {
		return nil, fmt.Errorf("the input is %d characters; the limit is 8000", len(o.Input))
	}
	slots := p.AgentSlots()
	agents := []string{p.Lead.Agent}
	for _, sl := range slots {
		if a, _ := playbook.SplitPick(sl.Pick); !slices.Contains(agents, a) {
			agents = append(agents, a)
		}
	}
	for _, a := range agents {
		if err := s.AgentReady(ctx, a); err != nil {
			return nil, err
		}
	}
	mem := resource.MustParse(p.Budget.SeatMemory)
	need := resource.Quantity{}
	for range len(slots) + 1 { // the lead takes a seat's memory too
		need.Add(mem)
	}
	free, err := s.FreeMemory(ctx)
	checked := err == nil
	if apierrors.IsForbidden(err) {
		err = nil // a teammate whose access stops at the namespace can't see nodes
	}
	if err != nil {
		return nil, err
	}
	if checked && need.Cmp(free) > 0 {
		return nil, fmt.Errorf("this run needs %s and the greenhouse has %s free; try --seats %d or a smaller seat_memory",
			gib(need), gib(free), max(1, int(free.Value()/mem.Value())-1))
	}
	summary := playbook.Describe(p, o.Input) + fmt.Sprintf(", %s of memory.", gib(need))
	if !checked {
		summary = playbook.Describe(p, o.Input) + fmt.Sprintf(", %s of memory (memory not checked: you can't see the cluster's nodes).", gib(need))
	}
	return &RunPlan{Playbook: p, Source: src, Input: o.Input, Summary: summary, MemoryNeeded: need}, nil
}

// AgentReady refuses an assistant the greenhouse can't run: a seat
// without a login sits on its sign-in screen and never votes. Claude isn't
// checked, since it may sign in through the gateway or federation instead
// of a stored token; the lead is Claude, so a missing Claude login shows
// at once.
func (s *Store) AgentReady(ctx context.Context, agent string) error {
	if missing := s.MissingAgentHosts(ctx, agent); len(missing) > 0 {
		return fmt.Errorf("the greenhouse's allow-list lacks hosts %s needs (%s); allow them in Settings or pick another agent",
			agent, strings.Join(missing, ", "))
	}
	switch agent {
	case workload.AgentCodex:
		env, err := s.secretData(ctx, workload.AgentEnvSecret)
		if err == nil && (len(env[codexAuthJSON]) > 0 || len(env[openAIKey]) > 0) {
			return nil
		}
		return fmt.Errorf("this greenhouse isn't signed in to Codex; sign in to Codex in Settings (or `tiny setup`) or pick another playbook")
	case workload.AgentGemini:
	default:
		return nil
	}
	if ok, err := s.GeminiKeyInGateway(ctx); err == nil && ok {
		return nil
	}
	if env, err := s.secretData(ctx, workload.AgentEnvSecret); err == nil && (len(env[geminiKey]) > 0 || len(env[geminiOAuth]) > 0) {
		return nil
	}
	return fmt.Errorf("this greenhouse isn't signed in to Gemini; add a key in Settings or pick another agent")
}

// Codex's login names in tiny-agent-env.
const (
	codexAuthJSON = "TINY_CODEX_AUTH_JSON"
	openAIKey     = "OPENAI_API_KEY"
)

// shipTree is how a seat gets the PR's code; tests replace it.
func (s *Store) ship(ctx context.Context, session, dir string) error {
	if s.shipTree != nil {
		return s.shipTree(ctx, session, dir)
	}
	deadline := time.Now().Add(10 * time.Minute)
	for {
		stage, pod, failure, err := s.Birth(ctx, session)
		if err != nil {
			return err
		}
		if failure != "" {
			return fmt.Errorf("seat %s failed to start: %s", session, failure)
		}
		if stage == "" && pod != "" {
			if err := s.PushTree(ctx, pod, "/workspace/repo", dir, nil); err != nil {
				return fmt.Errorf("ship the PR into %s: %w", session, err)
			}
			return s.MarkHandoffComplete(ctx, pod)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("seat %s didn't start within 10 minutes (%s)", session, stage)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// runBuild carries what creating a run's sessions needs.
type runBuild struct {
	p        *playbook.Playbook
	run      *agentsv1.PlaybookRun
	lead     string
	dir      string
	base     string
	prNumber int
	created  []client.Object
}

func (s *Store) fetchInput(ctx context.Context, p *playbook.Playbook, input string) (dir, base string, number int, err error) {
	if p.Input != playbook.InputPR {
		return "", "", 0, nil
	}
	pr, err := ParsePR(input)
	if err != nil {
		return "", "", 0, err
	}
	dir, err = os.MkdirTemp("", "tiny-pr-")
	if err != nil {
		return "", "", 0, err
	}
	base, err = fetchPR(ctx, pr, dir+"/repo")
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", "", 0, err
	}
	return dir + "/repo", base, pr.Number, nil
}

func (s *Store) rollback(created []client.Object) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, o := range created {
		_ = s.Kube.Client.Delete(ctx, o)
	}
}

// StartRun creates a planned run: the lead, its seats with the PR's code,
// and a question per teammate seat. It returns the lead's name, which is
// the run's id. On any failure everything already created is deleted.
func (s *Store) StartRun(ctx context.Context, plan *RunPlan, input string) (lead string, err error) {
	p := plan.Playbook
	if plan.Input != "" {
		input = plan.Input
	}
	dir, base, number, err := s.fetchInput(ctx, p, input)
	if err != nil {
		return "", err
	}
	if dir != "" {
		defer func() { _ = os.RemoveAll(strings.TrimSuffix(dir, "/repo")) }()
	}
	now := metav1.Now()
	run := &agentsv1.PlaybookRun{Name: p.Name, Input: input, Definition: string(plan.Source), StartedAt: now,
		MaxMinutes: int32(p.Budget.MaxMinutes), Quorum: int32(p.Decide.Quorum), Rounds: int32(p.Rounds())}
	b := &runBuild{p: p, run: run, dir: dir, base: base, prNumber: number}
	defer func() {
		if err != nil {
			s.rollback(b.created)
		}
	}()
	leadAgent, leadModel := p.Lead.Agent, p.Lead.Model
	se, err := s.Create(ctx, CreateOpts{Agent: leadAgent, Model: leadModel, Memory: p.Budget.SeatMemory,
		Task: playbook.LeadBrief(p, *run, base, number), Playbook: run,
		Labels: map[string]string{playbook.RoleLabel: playbook.RoleLead}})
	if se != nil {
		b.created = append(b.created, se)
	}
	if err != nil {
		return "", fmt.Errorf("start the lead: %w", err)
	}
	b.lead = se.Name
	for _, sl := range p.AgentSlots() {
		seat, err := s.createSeat(ctx, b, sl)
		if err != nil {
			return "", err
		}
		run.Seats = append(run.Seats, seat)
	}
	for _, g := range p.Seats {
		if !g.Human {
			continue
		}
		for range g.Count {
			seat, err := s.createHumanSeat(ctx, b, g)
			if err != nil {
				return "", err
			}
			run.Seats = append(run.Seats, seat)
		}
	}
	if err := s.shipAll(ctx, b, run.Seats); err != nil {
		return "", err
	}
	if err := s.saveRoster(ctx, b.lead, run.Seats, true); err != nil {
		return "", err
	}
	return b.lead, nil
}

func (s *Store) createSeat(ctx context.Context, b *runBuild, sl playbook.Slot) (agentsv1.RunSeat, error) {
	agent, model := playbook.SplitPick(sl.Pick)
	seat := agentsv1.RunSeat{Role: sl.Role, Agent: agent, Model: model, Weight: int32(sl.Weight)}
	se, err := s.Create(ctx, CreateOpts{Agent: agent, Model: model, Memory: b.p.Budget.SeatMemory,
		Task:    playbook.SeatBrief(b.p, *b.run, seat, b.lead, b.base, b.prNumber),
		Handoff: b.dir != "",
		Labels: map[string]string{playbook.RunLabel: b.lead, playbook.RoleLabel: playbook.RoleSeat,
			playbook.RunLeadLabel: b.lead, playbook.ParentLabel: b.lead},
		Annotations: map[string]string{playbook.SeatRoleAnnotation: sl.Role}})
	if se != nil {
		b.created = append(b.created, se)
	}
	if err != nil {
		return seat, fmt.Errorf("start a %s seat (%s): %w", sl.Role, playbook.DisplayName(sl.Pick), err)
	}
	seat.Name = se.Name
	return seat, nil
}

func (s *Store) createHumanSeat(ctx context.Context, b *runBuild, g playbook.SeatGroup) (agentsv1.RunSeat, error) {
	d := g.Deadline
	if d == 0 {
		d = time.Duration(b.run.MaxMinutes) * time.Minute
	}
	closes := metav1.NewTime(b.run.StartedAt.Add(d))
	text := fmt.Sprintf("%s: %s? (%s, closes in %s)", humanAsk(b.p, b.run.Input),
		strings.Join(b.p.Verdict.Options, " or "), b.p.Name, shortDuration(d))
	q := &agentsv1.Question{
		ObjectMeta: metav1.ObjectMeta{GenerateName: b.lead + "-vote-", Namespace: s.Kube.Namespace,
			Labels: map[string]string{playbook.RunLabel: b.lead, workload.SessionLabel: b.lead}},
		Spec: agentsv1.QuestionSpec{Text: text, Options: slices.Clone(b.p.Verdict.Options), For: slices.Clone(g.For),
			ClosesAt: &closes, Session: agentsv1.SessionRef{Name: b.lead, Kind: kindSession}},
	}
	if err := s.Kube.Client.Create(ctx, q); err != nil {
		return agentsv1.RunSeat{}, fmt.Errorf("ask the teammate seat: %w", err)
	}
	b.created = append(b.created, q)
	return agentsv1.RunSeat{Name: q.Name, Role: g.Role, Human: true, Weight: int32(g.Weight), For: slices.Clone(g.For), ClosesAt: &closes}, nil
}

func humanAsk(p *playbook.Playbook, input string) string {
	if p.Input == playbook.InputPR {
		return "Review PR " + strings.TrimSpace(input)
	}
	return p.Title + " on " + playbook.InputLine(p.Input, input)
}

func shortDuration(d time.Duration) string {
	h, m := int(d.Hours()), int(d.Minutes())%60
	switch {
	case h > 0 && m > 0:
		return fmt.Sprintf("%dh%dm", h, m)
	case h > 0:
		return fmt.Sprintf("%dh", h)
	default:
		return fmt.Sprintf("%dm", m)
	}
}

// shipAll puts the PR's code into every new agent seat, in parallel.
func (s *Store) shipAll(ctx context.Context, b *runBuild, seats []agentsv1.RunSeat) error {
	if b.dir == "" {
		return nil
	}
	var wg sync.WaitGroup
	errs := make([]error, len(seats))
	for i, seat := range seats {
		if seat.Human {
			continue
		}
		wg.Go(func() { errs[i] = s.ship(ctx, seat.Name, b.dir) })
	}
	wg.Wait()
	return errors.Join(errs...)
}

// saveRoster writes the seats into the lead's spec and labels the lead
// with its own run id.
func (s *Store) saveRoster(ctx context.Context, lead string, seats []agentsv1.RunSeat, replace bool) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		se := &agentsv1.Session{}
		if err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: lead}, se); err != nil {
			return err
		}
		if se.Spec.Playbook == nil {
			return fmt.Errorf("session %s isn't leading a run", lead)
		}
		if replace {
			se.Spec.Playbook.Seats = seats
		} else {
			se.Spec.Playbook.Seats = append(se.Spec.Playbook.Seats, seats...)
		}
		if se.Labels == nil {
			se.Labels = map[string]string{}
		}
		se.Labels[playbook.RunLabel] = lead
		return s.Kube.Client.Update(ctx, se)
	})
}

// RunOver reports whether a lead's run has ended.
func RunOver(lead *agentsv1.Session, now time.Time) bool {
	return playbook.RunOver(lead, now)
}

// AddSeats adds agent seats to a running run, after the person approved
// the lead's request.
func (s *Store) AddSeats(ctx context.Context, lead string, n int, reason string) (_ []string, err error) {
	se, _, err := s.leadRun(ctx, lead)
	if err != nil {
		return nil, err
	}
	if playbook.RunOver(se, time.Now()) {
		return nil, fmt.Errorf("the run is over; start a new one instead")
	}
	run := se.Spec.Playbook.DeepCopy()
	if n < 1 || len(run.Seats)+n > playbook.MaxSeats {
		return nil, fmt.Errorf("a run has at most %d seats; it has %d", playbook.MaxSeats, len(run.Seats))
	}
	p, err := playbook.Parse([]byte(run.Definition))
	if err != nil {
		return nil, fmt.Errorf("the run's playbook can't be read: %w", err)
	}
	slots := p.AgentSlots()
	if len(slots) == 0 {
		return nil, fmt.Errorf("playbook %s has no agent seats to add", p.Name)
	}
	dir, base, number, err := s.fetchInput(ctx, p, run.Input)
	if err != nil {
		return nil, err
	}
	if dir != "" {
		defer func() { _ = os.RemoveAll(strings.TrimSuffix(dir, "/repo")) }()
	}
	b := &runBuild{p: p, run: run, lead: lead, dir: dir, base: base, prNumber: number}
	defer func() {
		if err != nil {
			s.rollback(b.created)
		}
	}()
	agentCount := 0
	for _, st := range run.Seats {
		if !st.Human {
			agentCount++
		}
	}
	var added []agentsv1.RunSeat
	var names []string
	for i := range n {
		seat, err := s.createSeat(ctx, b, slots[(agentCount+i)%len(slots)])
		if err != nil {
			return nil, err
		}
		added = append(added, seat)
		names = append(names, seat.Name)
	}
	if err := s.shipAll(ctx, b, added); err != nil {
		return nil, err
	}
	if err := s.saveRoster(ctx, lead, added, false); err != nil {
		return nil, err
	}
	_ = reason // shown on the approval card; nothing to keep
	return names, nil
}

// leadRun reads the session that leads a run, refusing any other.
func (s *Store) leadRun(ctx context.Context, name string) (*agentsv1.Session, *playbook.Playbook, error) {
	se := &agentsv1.Session{}
	if err := s.Kube.Client.Get(ctx, client.ObjectKey{Namespace: s.Kube.Namespace, Name: name}, se); err != nil || se.Spec.Playbook == nil ||
		se.Labels[playbook.RoleLabel] != playbook.RoleLead {
		return nil, nil, fmt.Errorf("session %q doesn't lead a playbook run", name)
	}
	p, err := playbook.Parse([]byte(se.Spec.Playbook.Definition))
	if err != nil {
		return nil, nil, fmt.Errorf("the run's playbook can't be read: %w", err)
	}
	return se, p, nil
}

// commentToPost is the PR and comment a finished run proposes: the PR from
// the run's spec (written by the starter's client) and the text from the
// lead's own status, never from a question's parameters.
func (s *Store) commentToPost(ctx context.Context, lead string) (PR, string, error) {
	se, p, err := s.leadRun(ctx, lead)
	if err != nil {
		return PR{}, "", err
	}
	if se.Status.Run == nil || se.Status.Run.Outcome == "" {
		return PR{}, "", fmt.Errorf("run %s hasn't finished", lead)
	}
	if p.Ending != playbook.EndingComment {
		return PR{}, "", fmt.Errorf("playbook %s doesn't end with a comment", p.Name)
	}
	body := strings.TrimSpace(se.Status.Run.Comment)
	if body == "" {
		return PR{}, "", fmt.Errorf("run %s proposed no comment", lead)
	}
	// The lead's words go out under the person's name only when its
	// recorded decision is the one the votes give.
	tally, _, err := s.RunTally(ctx, lead)
	if err != nil {
		return PR{}, "", err
	}
	if se.Status.Run.Decision != tally.Decision {
		return PR{}, "", fmt.Errorf("run %s's recorded decision %q doesn't match the votes (%s); not posting its comment",
			lead, se.Status.Run.Decision, orDefault(tally.Decision, "no decision"))
	}
	body = fmt.Sprintf("%s\n\n(votes: %s, quorum %d)", body, voteLine(tally), tally.Quorum)
	pr, err := ParsePR(se.Spec.Playbook.Input)
	return pr, body, err
}

// DescribeAction says what answering allow to a card will do, computed
// from the action and the cluster, not from the text the agent wrote on
// the card. Clients show this next to the card; it's empty for a card
// that does nothing but take an answer (and for a request draft, whose
// card shows the message itself).
func (s *Store) DescribeAction(ctx context.Context, q *agentsv1.Question) (string, error) {
	if q.Spec.Action == nil {
		return "", nil
	}
	prm := q.Spec.Action.Params
	switch q.Spec.Action.Type {
	case agentsv1.ActionRunPlaybook:
		plan, err := s.PlanRun(ctx, runOptsFrom(prm))
		if err != nil {
			return "", err
		}
		return plan.Summary, nil
	case agentsv1.ActionAddSeats:
		se, p, err := s.leadRun(ctx, prm["run"])
		if err != nil {
			return "", err
		}
		n, _ := strconv.Atoi(prm["n"])
		return fmt.Sprintf("Add %d more agent seats to run %s (%s on %s), %s of memory each.",
			n, se.Name, p.Name, playbook.InputLine(p.Input, se.Spec.Playbook.Input), p.Budget.SeatMemory), nil
	case agentsv1.ActionPostComment:
		pr, body, err := s.commentToPost(ctx, prm["run"])
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Post this comment on PR %s with your GitHub account:\n\n%s", pr, body), nil
	case agentsv1.ActionCreateSession:
		return describeCreateSession(prm)
	case agentsv1.ActionExposePort:
		return describeExposePort(prm)
	case agentsv1.ActionEnableFeature:
		return describeEnableFeature(prm["feature"])
	}
	return "", nil
}

func runOptsFrom(prm map[string]string) RunOpts {
	o := RunOpts{Playbook: prm["playbook"], Input: prm["input"]}
	o.Options.Seats, _ = strconv.Atoi(prm["seats"])
	o.Options.Quorum, _ = strconv.Atoi(prm["quorum"])
	if f := strings.TrimSpace(prm["for"]); f != "" {
		o.Options.For = strings.Split(f, ",")
	}
	return o
}

// PostComment posts a finished run's PR comment with the person's own
// GitHub CLI.
func (s *Store) PostComment(ctx context.Context, lead string) (string, error) {
	pr, body, err := s.commentToPost(ctx, lead)
	if err != nil {
		return "", err
	}
	gh, err := exec.LookPath("gh")
	if err != nil {
		return "", fmt.Errorf("install the GitHub CLI and sign in (gh auth login) to post comments")
	}
	cmd := exec.CommandContext(ctx, gh, "pr", "comment", strconv.Itoa(pr.Number), "--repo", pr.Owner+"/"+pr.Repo, "--body-file", "-")
	cmd.Stdin = strings.NewReader(body)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("gh pr comment: %s", strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

// runAction carries out a playbook question's action for the answering
// person. ok is false for actions that aren't playbook ones.
func (s *Store) runAction(ctx context.Context, q *agentsv1.Question) (result string, ok bool, err error) {
	prm := q.Spec.Action.Params
	switch q.Spec.Action.Type {
	case agentsv1.ActionRunPlaybook:
		o := runOptsFrom(prm)
		plan, err := s.PlanRun(ctx, o)
		if err != nil {
			return "", true, err
		}
		lead, err := s.StartRun(ctx, plan, o.Input)
		if err != nil {
			return "", true, err
		}
		return fmt.Sprintf("started run %s: %s", lead, plan.Summary), true, nil
	case agentsv1.ActionAddSeats:
		n, _ := strconv.Atoi(prm["n"])
		names, err := s.AddSeats(ctx, prm["run"], n, prm["reason"])
		if err != nil {
			return "", true, err
		}
		return "added seats " + strings.Join(names, ", "), true, nil
	case agentsv1.ActionPostComment:
		out, err := s.PostComment(ctx, prm["run"])
		return out, true, err
	}
	return "", false, nil
}

func voteLine(t playbook.Tally) string {
	keys := make([]string, 0, len(t.Votes))
	for k := range t.Votes {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s %d", k, t.Votes[k]))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}
