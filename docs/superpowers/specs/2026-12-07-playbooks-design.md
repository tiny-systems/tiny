# Playbooks: teammates and agents working one problem together

Date: 2026-12-07. Status: for approval (builder check done, questions answered).

## Intent

A company's own cluster is its collaborative greenhouse: teammates and
their agents work there together, and nothing passes through a server of
ours (a central service would hold every customer's code and credentials,
which is the risk we refuse to carry). On top of that we want saved ways
of working together, called **playbooks**: a review panel, a dispute, a
council. A person says "run review-panel on PR #212" and gets a decision
they can trust more than one agent's opinion, without reading five
reviews.

The first real use, from the user: a pull request reviewed by five
coding agents, ideally different assistants and models so they don't
share blind spots, and a lead agent that decides by quorum.

## Goals

- A playbook format that says who takes part, in which steps, by what
  rule a decision is made, how the run ends, and what it may cost.
- A library shipped with tiny (review panel, dispute, council), plus
  playbooks a team writes and keeps in its greenhouse, shared by everyone
  with access to it.
- One way to start a run from anywhere: a helper ("run review-panel on
  PR #212"), the desktop app, or `tiny playbook run`.
- People as seats: a playbook can reserve seats for teammates; whoever
  answers casts that vote, under their own identity.
- Numbers you can rely on: verdicts in a fixed shape, counted by code,
  not by a model.
- One approval for the whole run; every helper it starts is removed or
  put to sleep when it ends.

## Non-goals

- A central server, hosted runs, or cross-company greenhouses.
- A visual playbook editor (playbooks are files; the app lists and runs
  them).
- Live "watch them debate" screen in the first version (each helper's
  own conversation still shows its part; a run summary view is in scope).
- Weighted or ranked voting beyond a per-seat weight.

## Anti-goals (a failure even if it works)

- A run that spends a plan without the starting person having seen the
  seat count and approved it once.
- A reviewer that can change code, push, or post anywhere. Reviewers
  read and report; acting is the ending's job and goes through the gate.
- Any helper gaining rights over another helper, or a credential, to make
  this work. The rules of the last release hold: a session writes only
  its own status; acts run in a client with a human's credentials.
- A quorum computed by a model.

## Constraints from what exists

- **No standing manager.** Acts happen in the answering client (app or
  CLI) with the answerer's credentials (`internal/actions`). Nothing runs
  when no client is open except the pods themselves.
- **A session's account** can create Questions, read Sessions and pods,
  and write only its own Session's status (policy
  `tiny-session-own-status`). It cannot read ConfigMaps or Secrets.
- **Already shipped (tiny 0.19.42):** `session_create` with agent and
  model, `session_send`, `await_reply`, `ask_human`; peer messages framed
  as another agent's words; 12 sends an hour per session.
- **Capacity:** a small greenhouse holds about three helpers (Garden2
  refused a third at 2 Gi). A five-seat panel needs a bigger greenhouse or
  smaller seats; the run must say so before it starts.
- **Helpers hold no GitHub token.** A private PR's code must reach the
  seats some other way.

## Approaches considered

- **A. A playbook is instructions for a lead helper**, which uses the
  existing tools. Least to build; but counting, step order, approvals
  (one card per seat) and cleanup all depend on the model.
- **B. tiny runs the steps itself.** Exact and tidy, but it needs an
  always-running driver, which we deliberately removed, and it's rigid.
- **C. A fixed frame enforced by tiny, judgement by a lead helper.**
  **Chosen by the user.** tiny enforces seats, models, one approval,
  start and cleanup, verdict shape and counting; the lead helper
  summarises, runs rebuttal rounds, breaks ties and writes the outcome.

## Design

### The playbook file

YAML with a Markdown body; `name` is the id people type.

```yaml
name: review-panel
title: Review panel
description: Five independent reviews of a pull request, decided by quorum.
input: pr                      # pr | text | repo; what the run is about
lead:
  agent: claude
seats:
  - role: reviewer
    count: 4
    pick: [claude:opus, codex, gemini, claude:sonnet]   # one per seat, in order
  - role: reviewer
    human: true                # a teammate's seat
    count: 1
    deadline: 2h               # unanswered by then: abstains
steps:
  - independent                # every seat answers without seeing the others
  - rebuttal: if-split         # one round of objections when votes split
verdict:
  options: [approve, reject]
  findings: true               # file, line, problem
decide:
  quorum: 3                    # votes the winning option needs; else no decision
ending: advice                 # advice | comment | act
budget:
  max_minutes: 60
  seat_memory: 1Gi
---
Instructions for reviewers and the lead, in plain words.
```

`pick` entries are `agent` or `agent:model`. A seat whose agent the
greenhouse isn't signed in to is refused before anything starts.

### Where playbooks live

- **Library:** embedded in tiny (`config/playbooks/*.yaml`), so the CLI
  and the app ship the same ones.
- **A team's own:** a ConfigMap `tiny-playbooks` in the greenhouse's
  namespace, one key per playbook. Everyone with access to the greenhouse
  sees the same set. Sessions can't read ConfigMaps, which is fine: only
  clients read playbooks.
- A team playbook with a library name overrides it in that greenhouse.

### Starting a run

From anywhere it becomes one approval:

1. A helper calls a new tool `playbook_run(name, input)`; or the person
   uses the app (Run playbook… on a helper or from the greenhouse) or
   `tiny playbook run <name> <input>`.
2. From a helper, this parks a Question with a new action `runPlaybook`.
   The card states the playbook, the input, every seat with its agent and
   model, the people seats, the budget, and the plan usage it will draw
   on: "Run review-panel on PR #212: 4 agents (Claude Opus, Codex,
   Gemini, Claude Sonnet) and 1 teammate seat, up to 60 minutes. Allow?"
   From the app or CLI the same summary is a confirm.
3. The answering client (human credentials) carries it out:
   - reads the playbook (library or ConfigMap) and validates it;
   - for a PR input, fetches the PR with the person's own git access and
     ships it into each seat's workspace (the existing folder-shipping
     path), so private repositories work with no token in any helper;
   - creates the lead session with the playbook and input in a new
     `spec.playbook` field, and the seat sessions labelled
     `tinysystems.io/run=<id>` and `tinysystems.io/role=<role>`, each
     with its agent, model and the seat memory;
   - creates one Question per human seat, with the verdict options and
     the deadline, addressed with `spec.for` (see "Reaching people").

### During a run

- The lead's sidecar reads its own `spec.playbook` and drives the frame;
  the lead model handles the words.
- Each seat gets its brief from the lead (`session_send`) and answers
  with a new tool `submit_verdict(decision, confidence, findings)`. The
  sidecar validates the shape against the playbook and writes it to the
  seat's own `status.verdict`.
- A new lead tool `run_status` returns the tally, computed by the
  sidecar from seats' `status.verdict` and the human seats' Questions:
  who voted what, who is pending, who abstained, whether quorum is met.
- `rebuttal: if-split`: when votes split, the lead sends each seat the
  opposing findings once; seats may submit a revised verdict, which
  replaces the first.
- The lead writes the run's state to its own `status.run`: playbook,
  seats, round, tally, outcome. The app and CLI read this for the run
  view.

### How a decision is made

- A run's decision is the option with the most votes, if it has at least
  `quorum` votes. A seat's `weight` (default 1) counts as that many votes.
  Abstentions count for nothing.
- Anything else, including a tie, is **no decision**: the run shows the
  tally and every seat's findings, and the lead writes a summary without
  picking a side. (User's choice.)
- The starter can change the seat count and the quorum when starting a
  run (`--seats 7 --quorum 4`, or the same fields in the app); the
  approval card shows the numbers actually used. Defaults come from the
  playbook.
- The lead cannot add seats on its own. When it wants more opinions (say,
  after a split), it asks with `playbook_add_seats(n, reason)`, which is a
  new approval card with the extra cost, never a silent spawn.

### Trust: what holds against whom

Chosen level (user approved): exact against model mistakes and a lying
lead; not yet against a compromised seat peeking.

- **The tally people see is computed by the client** (app, CLI) from each
  seat's own `status.verdict` and the human seats' Questions. The lead's
  `status.run` is only its narration; a lead that misreports can't change
  the numbers on screen. The lead's `run_status` tool computes the same
  way in its sidecar.
- **A seat can only write its own vote** (policy
  `tiny-session-own-status`). A compromised seat could write a vote that
  skips the tool's checks; the client re-validates the shape and counts an
  invalid verdict as an abstention.
- **Human votes carry a verified name**: a new admission policy requires a
  Question's `status.answeredBy` to equal the answering request's
  `userInfo.username`, so the run view shows who really voted.
- **Known limit, documented:** a compromised seat can read other seats'
  verdicts during the independent step (sessions are readable to every
  session in the namespace). Hiding them needs the agent container
  without the session account, which also carries inbox delivery today;
  that is later work.

### Reaching people

No agent per person: each person needs a client (app, CLI, phone page).
Questions are objects in the greenhouse; a client answers with its
person's credentials.

- **`spec.for` on a Question** (new, optional): a list of usernames
  and/or groups (`group:reviewers`, matched against Kubernetes groups in
  `userInfo`). Empty means anyone, as today. A client shows, lists first
  and notifies only questions meant for its person (or for anyone).
- **The answered-by policy also enforces `spec.for`**: an answer from a
  user not listed (by name or group) is refused at admission.
- **A playbook's human seat** names who may take it: `for: [anna, group:reviewers]`;
  the starter may change it per run. Unset means anyone with access.
- **Not reached vs abstained.** At the deadline, an unanswered human seat
  counts as an abstention, but the run view says "not reached" when no
  client of a listed person showed the question (clients record a
  `status.seenBy` entry when they first display it, written with the
  person's credentials), and "abstained" when it was seen and left
  unanswered.
- **Desktop notification** (my call, cheap): the app posts a macOS
  notification for a new question meant for its person, beside the
  existing phone push.
- **Later, not v1: in-greenhouse push sender.** A small opt-in workload
  in the company's cluster holding teammates' phone push subscriptions,
  so people whose Mac is off still get notified. Today phone push goes
  out from the person's own Mac and only while its app is running.

### Ending

- `advice`: the outcome (decision, tally, merged findings) appears in the
  lead's conversation and the run view. Nothing else happens.
- `comment`: the lead proposes the PR comment; posting it is a Question
  action executed by the client with the person's GitHub access.
- `act`: the lead (or a seat it names) makes the fixes in its workspace;
  the result leaves the usual way, as a branch the person sends.

### What seats may do

- Nothing a seat changes ever leaves its workspace: seats get no outbox,
  no branch handoff, no PR flow.
- Seats lose `session_create` and `playbook_run`, and `session_send` only
  reaches their run's lead. (The sidecar reads the seat's role label.)
- Each assistant still runs with its normal tools inside its sandbox; a
  per-agent read-only mode is not part of this design.
- People: the starter may take a human seat; one person votes once per
  run, however many human seats there are.

### Clock, sleep and messages

- `budget.max_minutes` is the hard stop. A human seat's `deadline` may not
  exceed it (validation error when the playbook is loaded).
- The run's start time and limit are in the lead's `spec.playbook`; each
  seat's sidecar reads them and stops its seat on time by itself, so seats
  end even if the lead is asleep or gone.
- The lead does not idle-sleep while its run is open.
- Sessions in the same run are exempt from the 12-sends-an-hour cap
  towards each other; the run's own cap is seats × (rounds + 1) messages
  from the lead, and 3 per seat back to the lead.

### Cleanup and limits

- When `status.run.outcome` is set, or the budget's minutes run out,
  seats stop: each seat's sidecar sees its run is over (it can read the
  lead) and puts its pod to sleep, the existing self-sleep path. The next
  client to see a finished run deletes its seats (the app automatically,
  `tiny playbook clean` for the CLI).
- Seat count and memory are checked against the greenhouse's free
  capacity before the card is shown; a run that won't fit says so and
  suggests smaller seats.
- Session name limits from the last release apply (seats get generated
  `s-` names).

### What people see

- The approval card above.
- In the app, a run view on the lead helper: the playbook, each seat
  with its assistant, its vote and confidence, pending and abstained
  seats, the deciding rule, and the outcome. Seats fold under the lead in
  the helper list.
- Teammates see a human seat as a question in the greenhouse: "Review
  PR #212: approve or reject? (review-panel, closes in 2h)".

## Decided by the user

- Approach C.
- People can take seats.
- Playbooks are a library you pick from and run against an input
  ("run this playbook through this PR").
- What a run does with its decision is set per playbook (the ending).
- Trust level: exact against mistakes and a lying lead; a peeking seat is
  a documented limit for now.
- No quorum (or a tie) means "no decision", shown with the tally.
- No central server; the company cluster is the shared greenhouse.
- Questions get an addressee (`spec.for`), and the run view tells "not
  reached" from "abstained". The in-greenhouse push sender comes later.

## My calls (correct any)

- Unanswered human seats abstain at the deadline; votes count equally
  unless a seat sets `weight`.
- Seat count and quorum can be changed by the starter per run; the lead
  asks for extra seats through a new approval, never on its own.
- The trust level, seat rules, clock and message caps in the sections
  above (from the builder check).
- Team playbooks in a ConfigMap, library embedded in tiny.
- First library: review-panel, dispute (two sides argue, a judge
  decides), council (N members, each a different model, majority).
- A run view in the app, but no live debate screen yet.

## Left to the builder

- Exact field names and validation messages.
- The run view's layout.
- How the client ships a PR's code (reuse folder shipping; a shallow
  fetch of the PR head is enough).
- Whether `run_status` blocks until something changes or returns at once.
