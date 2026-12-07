# Playbooks (tiny side) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Run a saved playbook (review panel, dispute, council) against a PR or text: one approval, agent and human seats, verdicts counted by code, seats that stop and get cleaned up on their own.

**Architecture:** Pure logic (format, library, tally) lives in a new `internal/playbook` package with no cluster dependencies. The answering client starts a run through `sessions.Store` (human credentials): it fetches the PR with the person's git, creates the lead and seat Sessions and the human-seat Questions. Pods enforce the frame with new MCP tools in the existing tools server (`internal/tools`) and a run check in the pod's sleep loop (`images/agent`). Two admission policies make answers carry a verified name.

**Tech Stack:** Go 1.26, controller-runtime, kubebuilder markers + controller-gen, ValidatingAdmissionPolicy (CEL), MCP go-sdk, cobra, envtest.

**Spec:** `docs/superpowers/specs/2026-12-07-playbooks-design.md`

**Second plan (after this one ships):** the desktop app: Run playbook… UI, run view, `spec.for` filtering, seen-by recording, macOS notification, automatic seat cleanup. It consumes the API and Store functions defined here.

## Global Constraints

- No central service; nothing new runs when no client is open except the pods.
- A session writes only its own status (`tiny-session-own-status` stays as is). The session ServiceAccount gains no new rights (no ConfigMaps, no Secrets, no question status writes).
- Acts (creating sessions, shipping code, posting a comment) happen only in a client with a human's credentials.
- Quorum is computed by code (`playbook.Tally`), never by a model. The tally people see is recomputed by the client from seats' `status.verdict` and Questions, never read from the lead's narration.
- Decision = option with the most votes, if it has ≥ `quorum` votes; weight counts as votes; abstentions count nothing; a tie or no quorum is "no decision".
- Invalid verdict = abstention. One person votes once per run.
- `budget.max_minutes` is the hard stop; a human seat `deadline` may not exceed it.
- Run message caps: lead → seats at most `agentSeats × (rounds + 1)` messages in total, each seat → lead at most 3; run-internal sends are exempt from the 12-an-hour cap.
- Seats: no `session_create`, no `playbook_run`, `session_send` only to their lead; clients refuse to pull or hand off a seat's workspace.
- Session names ≤ 40 characters, no `-agent-` (seats use `GenerateName: "s-"`).
- Copy: plain words, sentence case, errors say what's wrong and how to fix it.
- Commits as `Tiny Systems <dev@tinysystems.io>` with the session attribution lines. Never stage `images/agent/Dockerfile` (another session's change).
- Verify with `GOTOOLCHAIN=go1.26.0 make test lint` (race on). Envtest: `KUBEBUILDER_ASSETS=$PWD/bin/k8s/1.36.2-darwin-arm64`. Revert gofmt churn in unrelated files.
- Docs ship in the same round (website `content/docs/`, README).

## Labels and names (used across tasks)

| Key | On | Value |
|---|---|---|
| `tinysystems.io/run` | lead, seats, human Questions | run id = the lead Session's name |
| `tinysystems.io/role` | lead, seats | `lead` or `seat` |
| `tinysystems.io/run-lead` | seats | lead Session name |
| `tinysystems.io/parent` | seats | lead Session name (folds seats under the lead, existing behaviour) |
| `tinysystems.io/seat-role` | seats (annotation) | the playbook role, e.g. `reviewer` |

Constants live in `internal/playbook/labels.go`: `RunLabel`, `RoleLabel`, `RunLeadLabel`, `SeatRoleAnnotation`, `RoleLead = "lead"`, `RoleSeat = "seat"`.

## Review Focus

1. A PR the person can't read (private repo without credentials, wrong number): git must fail fast with a clear message, never hang on a password prompt. Test added to Task 5.
2. A run that fails halfway through creating seats (third seat refused by admission, quota): everything already created is deleted, nothing half-runs. Test added to Task 5.
3. A malformed playbook in the team ConfigMap: the rest of the library still lists and runs; the bad one is reported by name with its error. Test added to Task 2.
4. An add-seats card answered after the run ended or timed out: refused with "the run is over", no seats created. Test added to Task 5.
5. A teammate answering two human seats in one run, or answering after the deadline: the second answer and the late answer count as nothing, and the run view says why. Tests in Task 3.

---

### Task 1: API types for runs, verdicts and addressed questions

**Files:**
- Modify: `api/v1alpha1/session_types.go`
- Modify: `api/v1alpha1/question_types.go`
- Regenerate: `api/v1alpha1/zz_generated.deepcopy.go`, `config/crd/bases/*.yaml` (`make manifests generate`)
- Test: `api/v1alpha1/session_validation_test.go` (extend, envtest CRD validation)

**Interfaces:**
- Produces (Session):
  - `SessionSpec.Playbook *PlaybookRun` json `playbook,omitempty` (set on the lead only, written by the client).
  - `type PlaybookRun struct { Name string; Input string; Definition string /* resolved playbook source, max 64000 */; StartedAt metav1.Time; MaxMinutes int32 /* 1..1440 */; Quorum int32 /* >=1 */; Rounds int32 /* 0..3 */; Seats []RunSeat /* MaxItems 12 */ }`
  - `type RunSeat struct { Name string /* session name, or question name for a human seat */; Role string; Agent string; Model string; Weight int32 /* default 1, 1..10 */; Human bool; For []string; ClosesAt *metav1.Time }`
  - `SessionStatus.Verdict *Verdict` json `verdict,omitempty`; `type Verdict struct { Decision string /* MaxLength 64 */; Confidence int32 /* 0..100 */; Findings []Finding /* MaxItems 30 */; Round int32; At metav1.Time }`; `type Finding struct { File string /* MaxLength 512 */; Line int32; Problem string /* MaxLength 2000 */ }`
  - `SessionStatus.Run *RunState` json `run,omitempty`; `type RunState struct { Round int32; Outcome string /* enum: "", decided, no-decision, timeout */; Decision string; Summary string /* MaxLength 8000 */; Comment string /* MaxLength 8000 */ }`
  - `SessionStatus.RunSent int32` json `runSent,omitempty` (messages this session sent inside its run).
- Produces (Question):
  - `QuestionSpec.For []string` json `for,omitempty`, MaxItems 20, item pattern `^(group:)?[A-Za-z0-9@._:-]{1,253}$`.
  - `QuestionSpec.ClosesAt *metav1.Time` json `closesAt,omitempty`.
  - `QuestionStatus.SeenBy []string` json `seenBy,omitempty`, MaxItems 50.
  - Action constants next to the existing ones: `ActionRunPlaybook = "runPlaybook"`, `ActionAddSeats = "addSeats"`, `ActionPostComment = "postComment"`.

- [ ] **Step 1: Write failing envtest cases** in `session_validation_test.go`: `TestPlaybookRunValidation` (a Session with `Playbook.MaxMinutes: 0` is rejected; 60 accepted; 13 seats rejected), `TestVerdictValidation` (status update with `Confidence: 101` rejected; 31 findings rejected), `TestQuestionForPattern` (`For: ["group:reviewers","anna@example.com"]` accepted, `For: ["a b"]` rejected).
- [ ] **Step 2: Run** `KUBEBUILDER_ASSETS=$PWD/bin/k8s/1.36.2-darwin-arm64 go test ./api/... -run 'Playbook|Verdict|QuestionFor'` — expect compile failure (types missing).
- [ ] **Step 3: Add the types and markers** above; run `make manifests generate`.
- [ ] **Step 4: Run the tests again** — expect PASS.
- [ ] **Step 5: Commit** `feat(api): playbook runs, verdicts, addressed questions`.

---

### Task 2: Playbook format and library

**Files:**
- Create: `internal/playbook/labels.go`, `internal/playbook/format.go`, `internal/playbook/library.go`
- Create: `config/playbooks/review-panel.yaml`, `config/playbooks/dispute.yaml`, `config/playbooks/council.yaml`
- Modify: `config/embed.go` (add `//go:embed playbooks/*.yaml` as `var Playbooks embed.FS`)
- Test: `internal/playbook/format_test.go`, `internal/playbook/library_test.go`

**Interfaces:**
- Produces:
  - `type Playbook struct { Name, Title, Description, Input string; Lead LeadSpec; Seats []SeatGroup; Steps []Step; Verdict VerdictSpec; Decide DecideSpec; Ending string; Budget Budget; Body string }` with `LeadSpec{Agent, Model string}`, `SeatGroup{Role string; Count int; Pick []string; Human bool; For []string; Deadline time.Duration; Weight int}`, `Step{Independent bool; Rebuttal string /* "", "if-split", "always" */}`, `VerdictSpec{Options []string; Findings bool}`, `DecideSpec{Quorum int}`, `Budget{MaxMinutes int; SeatMemory string}`.
  - `func Parse(src []byte) (*Playbook, error)` — YAML front matter, `---` line, Markdown body (use `sigs.k8s.io/yaml`; promote it to a direct dependency).
  - `func (p *Playbook) Validate() error`
  - `type Options struct { Seats int /* 0 = playbook default */; Quorum int; For []string }`
  - `func (p *Playbook) Apply(o Options) (*Playbook, error)` — returns a copy with overrides applied, validated.
  - `func (p *Playbook) Rounds() int` — 1 if any step has a rebuttal, else 0.
  - `type Entry struct { Playbook *Playbook; Source []byte; Team bool; Err error }`
  - `func Library(team map[string]string) []Entry` — embedded library plus team ConfigMap data (one key per playbook); a team playbook with a library name replaces it; a team entry that fails to parse is returned with `Err` set and its key as name; sorted by name.
  - `func Find(team map[string]string, name string) (*Playbook, []byte, error)`
  - `const TeamConfigMap = "tiny-playbooks"`

Validation rules (exact messages are the implementer's, each names the field):
- `name` matches `^[a-z0-9][a-z0-9-]{0,39}$`; `input` ∈ {pr, text, repo}; `ending` ∈ {advice, comment, act}; `lead.agent` and every `pick` agent ∈ {claude, codex, gemini}; `pick` entries are `agent` or `agent:model`.
- An agent seat group needs `count ≥ 1` and `len(pick) ≥ 1`; `pick` shorter than `count` cycles.
- `verdict.options` 2..6 entries, each ≤ 64 chars, unique.
- `decide.quorum` 1..total weight of all seats.
- `budget.max_minutes` 1..1440, default 60; `seat_memory` parses as a quantity, default `1Gi`.
- Human `deadline` ≤ `max_minutes` ("a teammate's deadline can't be longer than the run's max_minutes").
- Total seats (agent + human) ≤ 12. `Apply` with `Seats: n` resizes the agent seats (first agent group grows or shrinks; cycles its `pick`); `Quorum` replaces `decide.quorum`; `For` replaces every human group's `for`; then re-validates.

Library content (Markdown bodies are short plain instructions for seats and lead):
- `review-panel`: input pr; lead claude; agent reviewers ×4 pick `[claude:opus, codex, gemini, claude:sonnet]`; 1 human reviewer, deadline 2h; steps independent, rebuttal if-split; options approve/reject, findings true; quorum 3; ending advice; 60 min, 1Gi.
- `dispute`: input text; seats `for` (claude), `against` (codex) and `judge` (gemini), weight 1 each; options `[for, against]`; quorum 2. The advocates vote their own side, so the judge's vote decides. Steps independent, rebuttal always. Ending advice. 30 min.
- `council`: input text; 3 agent members pick `[claude, codex, gemini]`; options `[yes, no]`; quorum 2; steps independent; ending advice; 30 min.

- [ ] **Step 1: Write failing tests**:
  - `TestParseReviewPanel`: parsing `config/playbooks/review-panel.yaml` gives Name `review-panel`, 5 seats total, quorum 3, Rounds() 1, non-empty Body.
  - `TestValidateRejects` table: unknown agent `cursor`; quorum 6 with 5 seats; deadline 2h with max_minutes 60; 13 seats; options with one entry; name `Review Panel`. Each expects an error containing the field name.
  - `TestApplyOverrides`: review-panel `Apply(Options{Seats: 7, Quorum: 4})` has 7 agent seats with picks cycling (`seat 5 = claude:opus`), quorum 4; `Apply(Options{Quorum: 9})` errors.
  - `TestLibraryTeamOverrideAndBroken` (Review Focus 3): team map `{"review-panel": <valid yaml with title "Ours">, "broken": "name: [", "extra": <valid>}` gives entries: review-panel with Team true and title Ours, `broken` with Err non-nil, `extra`, plus dispute and council untouched.
  - `TestFindUnknown`: `Find(nil, "nope")` error lists the available names.
- [ ] **Step 2: Run** `go test ./internal/playbook/` — FAIL (package missing).
- [ ] **Step 3: Implement** the files above and the three YAML playbooks.
- [ ] **Step 4: Run** `go test ./internal/playbook/` — PASS.
- [ ] **Step 5: Commit** `feat(playbook): format, validation and the built-in library`.

---

### Task 3: The tally

**Files:**
- Create: `internal/playbook/tally.go`
- Test: `internal/playbook/tally_test.go`

**Interfaces:**
- Consumes: `agentsv1.PlaybookRun`, `agentsv1.Session`, `agentsv1.Question` (Task 1).
- Produces:
  - `type SeatState string` with `Voted`, `Pending`, `Abstained`, `NotReached`, `Invalid`, `Duplicate`, `Late`.
  - `type SeatResult struct { Name, Role, Agent, Model string; Human bool; State SeatState; Decision string; Confidence int32; Weight int32; By string; Findings []agentsv1.Finding }`
  - `type Tally struct { Seats []SeatResult; Votes map[string]int32; Quorum int32; Decided bool; Decision string; Open bool }`
  - `func Count(run agentsv1.PlaybookRun, options []string, seats []agentsv1.Session, questions []agentsv1.Question, now time.Time) Tally`

Rules:
- Agent seat: verdict missing ⇒ `Pending` while `now < StartedAt+MaxMinutes`, else `Abstained`. Verdict whose decision isn't in `options`, confidence outside 0..100, or more than 30 findings ⇒ `Invalid` (counts nothing). Latest verdict wins (revisions replace).
- Human seat: unanswered and before `ClosesAt` ⇒ `Pending`; unanswered after ⇒ `NotReached` if `len(SeenBy) == 0`, else `Abstained`. Answered with `AnsweredAt > ClosesAt` ⇒ `Late`. Answer not in options ⇒ `Invalid`. A second human seat answered by the same `AnsweredBy` ⇒ `Duplicate` (earliest `AnsweredAt` counts).
- `Votes` sums `Weight` of `Voted` seats per option. `Decided` when exactly one option has the max and it's ≥ `Quorum`. `Open` when any seat is `Pending`.

- [ ] **Step 1: Write failing table test** `TestCount` with cases (5 seats, quorum 3 unless noted):
  - 3 approve, 2 reject ⇒ Decided, approve, Votes `{approve:3, reject:2}`.
  - 2 approve, 2 reject, 1 abstained ⇒ not Decided (tie).
  - 2 approve, 3 pending ⇒ not Decided, Open.
  - weight 2 seat approves + 1 approve, quorum 3 ⇒ Decided approve.
  - seat verdict `"lgtm"` ⇒ that seat `Invalid`, not counted.
  - human seat unanswered past ClosesAt, SeenBy empty ⇒ `NotReached`; SeenBy `["anna"]` ⇒ `Abstained`.
  - Review Focus 5: two human seats both answered by `anna` ⇒ second is `Duplicate`; answer at ClosesAt+1m ⇒ `Late`.
  - after `StartedAt+MaxMinutes` with an agent seat lacking a verdict ⇒ `Abstained`, Open false.
- [ ] **Step 2: Run** `go test ./internal/playbook/ -run TestCount` — FAIL.
- [ ] **Step 3: Implement** `Count`.
- [ ] **Step 4: Run** — PASS.
- [ ] **Step 5: Commit** `feat(playbook): count votes by quorum`.

---

### Task 4: Verified names on answers

**Files:**
- Modify: `config/install/install.yaml` (new policy `tiny-question-answer` + binding)
- Create: `internal/sessions/me.go`
- Modify: `internal/sessions/store.go` (`Answer`, `ClearAttention`, `ClearPermissions` write the username; new `MarkSeen`)
- Test: `pkg/runtime/answer_test.go` (envtest), `internal/sessions/me_test.go`

**Interfaces:**
- Produces:
  - `type Identity struct { Username string; Groups []string }`
  - `func (s *Store) Me(ctx context.Context) (Identity, error)` — `authentication.k8s.io/v1` SelfSubjectReview, cached on the Store after the first success; error text: "can't tell who you are on this cluster (SelfSubjectReview failed: …); answers need a verified name".
  - `func (id Identity) Matches(forList []string) bool` — empty list ⇒ true; entry `group:x` matches if `x` ∈ Groups; else equals Username.
  - `func (s *Store) MarkSeen(ctx context.Context, questionName string) error` — appends Username to `status.seenBy` once (retry on conflict).
  - `Store.Answer` refuses before writing when `!id.Matches(q.Spec.For)`: "this question is for <for list>; you're signed in as <username>".

Policy `tiny-question-answer` (failurePolicy Fail, `questions/status` UPDATE, all users):
```yaml
validations:
  - expression: >-
      !has(object.status.answeredBy) ||
      (has(oldObject.status.answeredBy) && oldObject.status.answeredBy == object.status.answeredBy) ||
      object.status.answeredBy == request.userInfo.username
    message: "an answer must be signed with the answering user's own name"
  - expression: >-
      !has(object.status.answeredBy) ||
      (has(oldObject.status.answeredBy) && oldObject.status.answeredBy == object.status.answeredBy) ||
      !has(object.spec.for) || size(object.spec.for) == 0 ||
      object.spec.for.exists(f, f == request.userInfo.username ||
        (f.startsWith('group:') && f.substring(6) in request.userInfo.groups))
    message: "this question is addressed to someone else"
  - expression: >-
      !has(object.status.seenBy) ||
      object.status.seenBy.all(u, u == request.userInfo.username ||
        (has(oldObject.status.seenBy) && u in oldObject.status.seenBy))
    message: "you can only mark a question seen for yourself"
```

- [ ] **Step 1: Write failing envtests** in `pkg/runtime/answer_test.go` (reuse the user-impersonation helpers in `ownstatus_test.go`): `TestAnswerSignedByAnswerer` (user `anna` writing `answeredBy: anna` passes, `answeredBy: bob` denied), `TestAnswerRespectsFor` (`for: [group:reviewers]`: anna in group `reviewers` passes, bob not in it denied), `TestSeenByOwnNameOnly` (anna adds `anna` passes, adds `bob` denied).
- [ ] **Step 2: Write failing unit tests** in `me_test.go`: `TestIdentityMatches` (empty list, name, group, miss).
- [ ] **Step 3: Run** both — FAIL.
- [ ] **Step 4: Implement** the policy, `Me`, `Matches`, `MarkSeen`; change the three `AnsweredBy = "tiny"/"attach"` writes to `id.Username`.
- [ ] **Step 5: Run** `make test` — PASS (existing Answer tests updated to expect the fake identity; give `Store` a test hook `meOverride *Identity`).
- [ ] **Step 6: Commit** `feat: answers carry the answerer's verified name`.

---

### Task 5: Starting a run from a client

**Files:**
- Create: `internal/sessions/playbook_run.go`, `internal/sessions/prfetch.go`, `internal/sessions/capacity.go`
- Modify: `internal/sessions/store.go` (`Answer`: route `ActionRunPlaybook`, `ActionAddSeats`, `ActionPostComment` to the Store before `actions.Execute`)
- Test: `internal/sessions/playbook_run_test.go`, `internal/sessions/prfetch_test.go`

**Interfaces:**
- Consumes: `playbook.Find/Apply/Rounds` (Task 2), Task 1 types, `Store.Me`, `Store.Create`, `Store.PushTree`, `Store.MarkHandoffComplete`.
- Produces:
  - `type RunOpts struct { Playbook string; Input string; Options playbook.Options; Progress func(string) }`
  - `type RunPlan struct { Playbook *playbook.Playbook; Source []byte; Summary string /* the approval text */; MemoryNeeded resource.Quantity }`
  - `func (s *Store) PlanRun(ctx context.Context, o RunOpts) (*RunPlan, error)` — resolve (team ConfigMap via `Kube.Client`), apply options, check capacity and agents, build the summary. Summary exact shape: `Run review-panel on PR owner/repo#212: 4 agents (Claude Opus, Codex, Gemini, Claude Sonnet) and 1 teammate seat, up to 60 minutes, 5 GiB of memory.`
  - `func (s *Store) StartRun(ctx context.Context, plan *RunPlan, input string) (lead string, err error)`
  - `func (s *Store) AddSeats(ctx context.Context, lead string, n int, reason string) ([]string, error)`
  - `func (s *Store) FreeMemory(ctx context.Context) (resource.Quantity, error)` — Σ node allocatable memory − Σ memory requests of non-terminated pods.
  - `type PR struct { Owner, Repo string; Number int }`; `func ParsePR(input string) (PR, error)` accepts `owner/repo#N` and `https://github.com/owner/repo/pull/N[/...]`.
  - `func FetchPR(ctx context.Context, pr PR, dir string) (base string, err error)` with package var `cloneURL = func(pr PR) string { return "https://github.com/" + pr.Owner + "/" + pr.Repo }` for tests.

Behaviour:
- `FetchPR` runs `git clone --filter=blob:none --no-checkout <url> <dir>`, `git fetch origin pull/<N>/head:tiny-pr-<N>`, `git checkout tiny-pr-<N>`, base from `git symbolic-ref --short refs/remotes/origin/HEAD`. Env: `GIT_TERMINAL_PROMPT=0`, `GCM_INTERACTIVE=never`. Failure message: "couldn't fetch PR owner/repo#N with your git access: <last stderr line>".
- Agent check (v1): refuse a gemini seat when neither `GeminiKeyInGateway` nor a gemini key in the agent env exists ("this greenhouse isn't signed in to Gemini; add a key in Settings or pick another agent"). Claude and Codex pass (their sign-in can't be read without the pod; documented limit).
- Capacity: `MemoryNeeded = seats × seat_memory + lead memory (workload default)`; when `> FreeMemory` refuse: "this run needs 5 GiB and the greenhouse has 2.1 GiB free; try --seats 2 or a smaller seat_memory".
- `StartRun` order: fetch PR to a temp dir (for `input: pr`); create lead (`GenerateName s-`, labels run/role=lead, `Spec.Playbook` filled with `StartedAt = now`, roster in `Seats`, task = `playbook.LeadBrief(...)`); patch lead's own `run` label to its name; create agent seats (labels run, role=seat, run-lead, parent; annotation seat-role; `Handoff: true`; memory = seat_memory; task = `playbook.SeatBrief(...)`), ship the PR tree into each seat's `/workspace/repo` and mark handoff complete; create one Question per human seat (labels run, `SessionLabel` = lead, `For`, `ClosesAt`, `Options` = verdict options, text: `Review PR owner/repo#212: approve or reject? (review-panel, closes in 2h)`); update lead `Spec.Playbook.Seats` with the real names. Any error after the first create deletes every Session and Question created so far, then returns the error.
- `playbook.LeadBrief(p *Playbook, run agentsv1.PlaybookRun, base string) string` and `playbook.SeatBrief(p *Playbook, seat agentsv1.RunSeat, base string) string` go in `internal/playbook/brief.go`: playbook body + the frame (seat names; tools to use: seats call `submit_verdict`, lead calls `run_status`, sends one rebuttal round when split, ends with `run_finish`; for ending `act`, the lead makes the fixes in its own workspace and the person sends the branch the usual way; for PR input: "the PR head is checked out on branch tiny-pr-N; review `git diff origin/<base>...HEAD`"). Seats get their brief as their task (deterministic; no lead message needed); the lead's messages are for rebuttals only.
- `Answer` routing: `ActionRunPlaybook` params `{playbook, input, seats, quorum, for}` ⇒ `PlanRun` + `StartRun`, result `started run <lead>: …summary`. `ActionAddSeats` params `{run, n, reason}` ⇒ `AddSeats` (refuse when the lead's `status.run.outcome` is set or the clock is past: "the run is over"; max total 12). `ActionPostComment` params `{run, body}` ⇒ `gh pr comment <N> --repo owner/repo --body-file -` with the person's `gh`; missing `gh` ⇒ "install the GitHub CLI and sign in (gh auth login) to post comments".

- [ ] **Step 1: Write failing tests**:
  - `TestParsePR` table: both forms, `owner/repo` without number errors, `https://gitlab.com/...` errors.
  - `TestFetchPR` with a local bare fixture repo having `refs/pull/7/head` (set `cloneURL` to its path): checkout lands on the PR commit, base `main`.
  - `TestFetchPRNoAccess` (Review Focus 1): clone URL to a nonexistent path returns the "couldn't fetch PR" error within 10s, no prompt (`GIT_TERMINAL_PROMPT=0` asserted via a fake `git` on PATH that records env).
  - `TestPlanRunRefusesWhenFull`: fake client with one node of 2Gi allocatable ⇒ error mentions "needs" and "free".
  - `TestStartRunCreatesRoster` (fake client, PushTree stubbed through a Store hook `pushTree func(...)`): 1 lead with `Spec.Playbook.Quorum 3`, 4 seat Sessions with the four labels and seat memory, 1 Question with `For`, `ClosesAt = StartedAt+2h`, `SessionLabel` = lead; lead roster names match.
  - `TestStartRunRollsBack` (Review Focus 2): interceptor makes the 3rd Session create fail ⇒ no Sessions or Questions remain.
  - `TestAddSeatsAfterRunOver` (Review Focus 4): lead with `status.run.outcome: decided` ⇒ "the run is over", no new Sessions.
  - `TestAnswerRunPlaybookAction`: answering a Question with `ActionRunPlaybook` and "allow" sets `Result` starting `started run`.
- [ ] **Step 2: Run** `go test ./internal/sessions/ -run 'PR|PlanRun|StartRun|AddSeats|RunPlaybook'` — FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** — PASS; then `make test`.
- [ ] **Step 5: Commit** `feat: start playbook runs from a client`.

---

### Task 6: Tools inside the pods

**Files:**
- Create: `internal/tools/playbook.go`
- Modify: `internal/tools/server.go` (register tools; hide `session_create`/`playbook_run` from seats), `internal/tools/peers.go` (run caps, seat send restriction), `internal/tools/sessions.go` (seat refusal in `sessionCreate`)
- Test: `internal/tools/playbook_test.go`, extend `internal/tools/peers_test.go`

**Interfaces:**
- Consumes: `playbook.Count`, `playbook.Parse` (lead `Spec.Playbook.Definition`), labels.
- Produces (MCP tools; inputs/outputs as Go structs in `playbook.go`):
  - `playbook_run(name, input, seats?, quorum?)` — parks a Question with `Action{Type: ActionRunPlaybook, Params: {...}}`, text = a summary built without cluster capacity ("Run review-panel on PR …: 4 agents (…) and 1 teammate seat, up to 60 minutes. Allow?"); the tool reads the library only (team playbooks aren't readable by sessions; a team-only name is passed through and resolved by the answering client). Blocks like `session_create`.
  - `submit_verdict(decision, confidence, findings[])` — seats only; validates against the lead's playbook options and limits; writes own `status.verdict` with `Round` = lead's `status.run.round`; refuses after the run is over ("the run has ended; your verdict wasn't recorded").
  - `run_status()` — lead only; returns `playbook.Count` of its run as readable text plus JSON (seat, state, decision, confidence, findings count, votes, quorum, decided).
  - `run_finish(summary, comment?)` — lead only; computes the tally, writes own `status.run` {outcome decided|no-decision, decision, summary, comment}; with ending `comment` and a non-empty comment, parks a `ActionPostComment` Question; returns the tally line.
  - `playbook_add_seats(n, reason)` — lead only; parks `ActionAddSeats`.
- Run caps in `sessionSend`: when sender and recipient share `RunLabel`, skip the 12/hour check, enforce `RunSent < cap` (lead cap = agent seats × (Rounds+1); seat cap = 3) and increment `status.runSent` in the same status update. A seat sending to anyone but its `run-lead` ⇒ "seats can only message their run's lead (<name>)".

- [ ] **Step 1: Write failing tests** (fake client, `TINY_SESSION_NAME` set per test):
  - `TestSubmitVerdictValidates`: option `lgtm` refused listing `approve, reject`; valid one lands in `status.verdict` with Round from lead.
  - `TestSubmitVerdictOnlySeats`: a session without role=seat gets "only seats in a playbook run can submit a verdict".
  - `TestRunStatusCounts`: 3 seats with verdicts approve/approve/approve, quorum 3 ⇒ output contains `decided: approve`.
  - `TestRunFinishWritesOutcome`: lead status.run.outcome `no-decision` on a tie.
  - `TestSeatCannotSpawnOrMessageOthers`: seat calling session_create refused; session_send to another seat refused, to lead accepted.
  - `TestRunCaps`: lead with 2 agent seats and Rounds 1 can send 4 run messages, 5th refused with "this run's message budget"; 13 run messages from a lead with 6 seats do not hit the hourly cap.
  - `TestPlaybookRunParksQuestion`: Question has `ActionRunPlaybook` and summary text naming 4 agents.
- [ ] **Step 2: Run** `go test ./internal/tools/` — FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** — PASS.
- [ ] **Step 5: Commit** `feat(tools): verdicts, run status and run limits`.

---

### Task 7: Clock and stopping in the pod

**Files:**
- Create: `images/agent/run.go`
- Modify: `images/agent/sleep.go` (`shouldSleep` input gains run state; main loop calls `checkRun`)
- Test: `images/agent/run_test.go`

**Interfaces:**
- Produces:
  - `type runInfo struct { Role, Lead string; Deadline time.Time; Outcome string; LeadGone bool }`
  - `func readRun(api *kubeAPI, self sessionDoc) (runInfo, bool)` — from own labels; for a seat, reads the lead Session (gone ⇒ `LeadGone`).
  - `func runOver(r runInfo, now time.Time) bool` — outcome set, past deadline, or lead gone.
  - `func checkRun(api *kubeAPI, r runInfo, now time.Time)` — seat: when `runOver`, `setAsleep(true)` then `scaleToZero()` (existing self-sleep path, allowed by `tiny-session-sleep`). Lead: past deadline with empty outcome ⇒ write `status.run.outcome = timeout` (own status), then sleep.
  - `shouldSleep` returns false for a lead whose run is open (outcome empty, before deadline).

- [ ] **Step 1: Write failing tests**: `TestRunOver` table (outcome set; deadline passed; lead gone; open run ⇒ false); `TestLeadDoesNotIdleSleepInOpenRun`; `TestLeadTimeoutWritesOutcome` (fake kubeAPI records the status patch with `timeout`).
- [ ] **Step 2: Run** `go test ./images/agent/` — FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** — PASS.
- [ ] **Step 5: Commit** `feat(agent): seats stop when their run ends` (stage only the new and modified Go files, never `images/agent/Dockerfile`).

---

### Task 8: `tiny playbook` commands and seat workspace guard

**Files:**
- Create: `internal/cli/playbook.go`
- Modify: `internal/cli/root.go` (register), `internal/cli/pull.go` and `internal/cli/handoff.go` (refuse seats)
- Test: `internal/cli/playbook_test.go`

**Interfaces:**
- Consumes: `playbook.Library`, `Store.PlanRun/StartRun`, `playbook.Count`, `Store.Me`.
- Produces commands:
  - `tiny playbook list` — name, title, team/library, error for broken team ones.
  - `tiny playbook show <name>` — the source.
  - `tiny playbook run <name> <input> [--seats N] [--quorum Q] [--for a,group:b] [-y]` — prints the plan summary, confirms (skip with `-y`), starts, prints `tiny playbook status <lead>`.
  - `tiny playbook status [<lead>]` — the client-side `Count` (not the lead's narration): one line per seat with state, then votes, quorum, outcome, and the lead's summary.
  - `tiny playbook clean` — deletes seats and human Questions of runs that are over (`runOver` logic moved to `playbook.RunOver(lead agentsv1.Session, now) bool` so CLI and pod agree; pod copy calls the same rule).
  - pull/handoff on a session labelled role=seat: "this is a seat in run <lead>; seats' changes never leave their workspace".

- [ ] **Step 1: Write failing tests** using the existing fake-store CLI test helpers: `TestPlaybookListShowsTeamAndBroken`, `TestPlaybookRunConfirms` (no `-y`, answer "n" ⇒ nothing created), `TestPlaybookStatusUsesClientTally` (lead `status.run.decision: reject` but seats say approve×3 ⇒ printed decision approve), `TestPlaybookCleanRemovesFinishedSeats`, `TestPullRefusesSeat`.
- [ ] **Step 2: Run** `go test ./internal/cli/ -run 'Playbook|PullRefusesSeat'` — FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `GOTOOLCHAIN=go1.26.0 make test lint` — PASS.
- [ ] **Step 5: Commit** `feat(cli): tiny playbook list, run, status, clean`.

---

### Task 9: Docs, then a live run

**Files:**
- Create: `../website/content/docs/playbooks.md`
- Modify: `../website/content/docs/spawning.md` (link to playbooks, run caps), `../website/content/docs/gate.md` (addressed questions, verified names, `tiny-question-answer`), `README.md` (playbooks line), threat model page (`../website/content/docs/threat-model.md`: peeking seat limit, verified names)
- Memory: update `collective-mind-idea.md`

- [ ] **Step 1: Write the docs**: what a playbook is; the library; the YAML format (copy the spec example); `tiny playbook` commands; how decisions are made; trust (client tally, verified names, the peeking-seat limit); teammate seats (`for`, deadline, not reached vs abstained); limits (capacity, Claude/Codex sign-in not checked, phone push only from the person's own Mac).
- [ ] **Step 2: Build the site** `cd ../website && go run .` — no errors; `dist/dev/docs/playbooks/index.html` exists.
- [ ] **Step 3: Commit** docs in both repos.
- [ ] **Step 4: Live run on garden2** (after the user says go; new sessions only, live helpers untouched): build a dev image per the usual release-free path or wait for the release, then `tiny playbook run council "Should session names allow underscores?" --seats 2 --quorum 2 -y`; check two seats start, both submit verdicts, `tiny playbook status` shows the client tally, the lead finishes, seats scale to zero, `tiny playbook clean` removes them. Record the outcome.
- [ ] **Step 5: Report** results and wait for "release".
