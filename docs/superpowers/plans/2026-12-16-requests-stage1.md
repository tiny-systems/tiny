# Requests, stage 1 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Two sessions with different owners can hold a request (bug, feature, question) whose every message is a card its owner approves, with a visible state, in `tiny` and the desktop app.

**Architecture:** Sessions gain `spec.owner` and `spec.collaboration`. A new namespaced `Request` CRD holds both sides, the state and the messages. Helpers never write a Request: their sidecar tools create a gated `Question` (action `sendRequest`) for their own owner; when that person answers, `Store.Answer` (their client, their credentials) applies the turn table, appends the message, and messages both sessions through the existing inbox, which also wakes a sleeping one. The app lists requests, shows a thread, renders draft cards with the suggestion marked, and adds the collaboration switch to the helper menu.

**Tech Stack:** Go 1.26, controller-runtime fake client in tests, controller-gen (`make generate manifests`), MCP Go SDK (sidecar tools), Wails v2 app (Go + vanilla JS), Playwright e2e with `frontend/web/shim.js`.

**Spec:** `docs/superpowers/specs/2026-12-16-requests-design.md` (stage 1 only).

## Global Constraints

- Stage 1 only: no invite flow, no per-person credentials, no admission policies, `session_send` unchanged (all stage 2).
- No controller: everything that acts on an approval runs in the answering client (`Store.Answer`).
- Helpers may not wake sessions; waking happens only through the person's client (`Store.SendText` already wakes).
- No auto-approve; every outgoing message is a card.
- A card carries at most 4 options plus "Don't send".
- A request is between exactly two sessions; it is created only when its opener draft is approved.
- Copy: "Open for collaboration", "Don't send", states shown as open / proposed / agreed / building / delivered / closed.
- Commits as `Tiny Systems <dev@tinysystems.io>` with the session's Co-Authored-By and Claude-Session lines; never stage `images/agent/Dockerfile` in `tiny`.
- Verify `tiny` with `GOTOOLCHAIN=go1.26.0 make test lint`; the app with `scripts/check.sh` ("all checks passed") before any push.
- README and website docs updated in the same round as user-facing changes. Tag/release only when the user says "release".

## Review Focus

- Existing sessions with no owner: the spec says they belong to today's admin identity. Expect `SetCollaboration` on an unowned session to claim it for the caller, and a draft from an unowned session to be answerable by anyone (`For` empty). Pinned in Task 3.
- A draft answered after the request moved on (the other side's message landed first, so it isn't this side's turn for that intent): expect nothing appended, the card's result naming why, and a line to the drafting helper. Pinned in Task 3.
- Target switched closed between draft and approval: a new request is refused; replies on an existing request still go. Pinned in Task 3.
- Target session deleted: the opener fails with "no session named X"; an existing request's reply is appended but its delivery line is skipped with a note in the result. Pinned in Task 3.
- Both owners approve at the same moment: the second status update conflicts; expect a re-read and retry, not a lost message. Pinned in Task 3.

---

### Task 1: API types, CRD, install

**Files:**
- Modify: `api/v1alpha1/session_types.go` (SessionSpec)
- Create: `api/v1alpha1/request_types.go`
- Modify: `api/v1alpha1/question_types.go` (action const)
- Generate: `api/v1alpha1/zz_generated.deepcopy.go`, `config/crd/bases/agents.tinysystems.io_requests.yaml`, `config/crd/bases/agents.tinysystems.io_sessions.yaml`
- Modify: `config/install/install.yaml` (tiny-session Role)
- Modify: `internal/runtimeinstall/outdated.go`
- Test: `api/v1alpha1/request_validation_test.go`, `internal/runtimeinstall/outdated_test.go`

**Interfaces:**
- Produces:
  - `SessionSpec.Owner string` (`json:"owner,omitempty"`); `SessionSpec.Collaboration *Collaboration` (`json:"collaboration,omitempty"`); `type Collaboration struct { Open bool \`json:"open,omitempty"\`; About string \`json:"about,omitempty"\` }`.
  - `const ActionSendRequest = "sendRequest"`.
  - `type RequestKind string` with `RequestBug="bug"`, `RequestFeature="feature"`, `RequestQuestion="question"`.
  - `type RequestState string`: `StateOpen="open"`, `StateProposed="proposed"`, `StateAgreed="agreed"`, `StateBuilding="building"`, `StateDelivered="delivered"`, `StateClosed="closed"`.
  - `type Intent string`: `comment, propose, accept, answer, deliver, reopen, decline, redirect`.
  - `type Side string`: `SideFrom="from"`, `SideTo="to"`.
  - `type RequestParty struct { Session, Owner, About string }`.
  - `RequestSpec { From, To RequestParty; Kind RequestKind; Title string }`.
  - `RequestMessage { ID string; Side Side; Intent Intent; Text string; Options []string; Chosen string; ApprovedBy string; At metav1.Time; Link string }`.
  - `RequestStatus { State RequestState; Resolution string /* done|answered|declined|handled */; HandledIn string; Messages []RequestMessage; Plan string; PendingProposal string /* message ID */; Delivered string }`.
  - `Request` with `+kubebuilder:subresource:status`, printcolumns From, To, State, Title; `RequestList`.
  - CRD validation: `Title` MinLength 1 MaxLength 200; `Text` MaxLength 4000; `Messages` MaxItems 200.

- [ ] **Step 1: Write the failing tests**

`TestRequestCRDValidation` reads the generated `agents.tinysystems.io_requests.yaml` and asserts: `spec.title` has `maxLength: 200`, `status.messages` has `maxItems: 200`, message `text` has `maxLength: 4000`, the status subresource exists. `TestOutdatedReportsMissingRequestCRD` (pattern of the Channel case): a fake cluster with sessions and channels CRDs but no `requests.agents.tinysystems.io` reports `"Request"` missing; one whose sessions CRD lacks `owner`/`collaboration` reports those fields.

- [ ] **Step 2: Run, expect FAIL** — `GOTOOLCHAIN=go1.26.0 go test ./api/... ./internal/runtimeinstall/...` fails (file missing / no "Request").

- [ ] **Step 3: Implement** the types, `make generate manifests`, the Role rule `requests: get, list` for `tiny-session` (helpers read requests through tools; they never write them), and the Request CRD check in `outdated.go` beside the Channel one.

- [ ] **Step 4: Run, expect PASS**, then `GOTOOLCHAIN=go1.26.0 make test lint`.

- [ ] **Step 5: Commit** `api: Request CRD, session owner and collaboration`.

---

### Task 2: The turn table

**Files:**
- Create: `internal/requests/turns.go`
- Test: `internal/requests/turns_test.go`

**Interfaces:**
- Consumes: Task 1 types.
- Produces: `func Apply(r *agentsv1.Request, m agentsv1.RequestMessage) error` — validates `m.Side`/`m.Intent` against `r.Status`, then mutates `r.Status` (appends `m`, sets State, Resolution, Plan, PendingProposal, Delivered, HandledIn). `m.Link` carries the delivered link for `deliver` and the request name for `redirect`. Errors are `*TurnError{Reason string}` whose `Reason` is a sentence a helper can act on ("only the other side can accept this proposal").

Table (from the spec, exactly):

| Intent | Side | Allowed in | Result |
|---|---|---|---|
| comment | either | not closed | none |
| propose | either | open, proposed | proposed; PendingProposal = m.ID |
| accept | not author of PendingProposal | proposed | agreed; Plan = that message's Text |
| answer | to | open, proposed | closed, answered |
| deliver | to | agreed, building | delivered; Delivered = m.Link (required) |
| accept | from | delivered | closed, done |
| reopen | from | delivered, closed (done/answered) | open; Resolution cleared |
| decline | either | not closed | closed, declined |
| redirect | to | not closed | closed, handled; HandledIn = m.Link (required) |

Any `to` message while agreed (other than deliver/decline/redirect) sets building. A fresh Request (no messages) accepts only `side=from` with intent `comment` or `propose`; a comment sets State open, a propose sets proposed.

- [ ] **Step 1: Write the failing test** `TestApplyTable`: one table-driven case per row above, plus refusals: accept own proposal; `from` deliver; deliver without link; comment on closed; reopen a declined request; `to` writing the first message. Assert state, resolution, plan and the refusal reason substring.
- [ ] **Step 2: Run, expect FAIL** (`go test ./internal/requests/`).
- [ ] **Step 3: Implement `Apply`.**
- [ ] **Step 4: Run, expect PASS.**
- [ ] **Step 5: Commit** `requests: the turn table`.

---

### Task 3: Store: owner, switch, carrying out drafts

**Files:**
- Modify: `internal/sessions/store.go` (`CreateOpts.Owner`, `Create`, `Answer`)
- Create: `internal/sessions/requests.go`
- Test: `internal/sessions/requests_test.go`

**Interfaces:**
- Consumes: Task 1 types, `requests.Apply`.
- Produces:
  - `CreateOpts.Owner string` — empty means `Me().Username`.
  - `func (s *Store) SetCollaboration(ctx context.Context, session string, open bool, about string) error` — caller must be the owner; an unowned session becomes the caller's. `about` required (≤ 200 chars) when opening.
  - `type RequestView struct { Name, Title string; Kind, State, Resolution string; From, To agentsv1.RequestParty; MySide string /* "from", "to" or "" */; WaitsForMe bool; Plan, Delivered, HandledIn string; Messages []agentsv1.RequestMessage; Drafts []DraftView; Updated time.Time }`.
  - `type DraftView struct { Question, Session string; Options []string; Suggested string; Intent string; Text string }` (pending `sendRequest` questions of my sessions on this request).
  - `func (s *Store) Requests(ctx context.Context) ([]RequestView, error)` — requests where either party's Owner is me, newest activity first; `WaitsForMe` = a pending draft card for me exists on it.
  - `func (s *Store) Request(ctx context.Context, name string) (RequestView, error)`.
  - `type DraftParams` and `func DraftParamsFrom(map[string]string) (DraftParams, error)` / `func (DraftParams) Map() map[string]string` — params of a `sendRequest` action: `request` (empty for an opener), `session` (drafting session), `to`, `kind`, `title` (opener only), `drafts` (JSON `[]Draft{Label, Intent, Text, Link}`), `suggested` (a label). Shared with Task 4.
  - In `Answer`: a `sendRequest` action is carried out for any answer (not gated by `AllowsAction`) via `func (s *Store) sendRequestMessage(ctx, q, answer string) (string, error)`:
    - answer `"Don't send"` → nothing appended; result `"not sent"`.
    - answer equal to a draft label → that draft; any other text → the suggested draft's intent with `answer` as text.
    - opener: target must exist and be open for collaboration; create `Request` (GenerateName `r-`) with From = drafting session/owner/about, To = target.
    - `requests.Apply` under `retry.RetryOnConflict` (re-get, re-apply) then `Status().Update`.
    - `ApprovedBy` = `Me().Username`, `Chosen` = label or `"edited"`.
    - delivery: `s.SendText(other side's session, "request <name> from <owner> · <session>: <intent> — <first 200 chars>")`; this wakes it. Then `SendText(drafting session, "your draft on request <name> was sent (<label>)")`. A missing recipient skips delivery and says so in the result.
    - on a `TurnError`: nothing appended; result is the reason; drafting session gets `"your draft on request <name> was not sent: <reason>"`.

- [ ] **Step 1: Write the failing tests** (fake client fixture like `sleep_test.go`, two sessions `dev` owner `maksym`, `po` owner `yuliya`, a `Me` stub):
  - `TestCreateRecordsOwner` — `Create` with empty Owner sets `spec.owner` to Me.
  - `TestSetCollaborationOwnerOnly` — non-owner refused; unowned session claimed; opening without about refused.
  - `TestOpenerCreatesRequest` — answering an opener draft with its suggested label creates a Request in state open with one message, `ApprovedBy` set, and puts one line in `dev`'s inbox.
  - `TestDontSendLeavesNothing` — no Request created, result "not sent", line to drafting session.
  - `TestEditedAnswerUsesSuggestedIntent`.
  - `TestStaleTurnNotAppended` — draft `accept` answered after the other side's new proposal replaced the pending one by its own author: refused, reason in result and in the drafting session's inbox.
  - `TestOpenerToClosedSessionRefused` and `TestReplyAfterClosedStillSent`.
  - `TestOpenerToMissingSession` and `TestReplyToDeletedSessionAppendsWithoutDelivery`.
  - `TestConcurrentApprovalsBothLand` — interceptor returns one Conflict on the first status update; both messages present after.
  - `TestRequestsOnlyMine` — a request between two other owners is not listed; `WaitsForMe` true when my draft card is pending.
  - `TestSendWakesAsleepRecipient` — recipient `status.asleep` true; after approval its Deployment is scaled to 1 (reuse the sleep fixture assertion).
- [ ] **Step 2: Run, expect FAIL** — `GOTOOLCHAIN=go1.26.0 go test -race ./internal/sessions/ -run 'Request|Collaboration|Owner|Opener|DontSend|Stale|Concurrent|WakesAsleep'`.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run, expect PASS**, then `make test lint`.
- [ ] **Step 5: Commit** `sessions: owners, collaboration and request drafts carried out on approval`.

---

### Task 4: Helper tools

**Files:**
- Create: `internal/tools/requests.go`
- Modify: `internal/tools/server.go` (register)
- Test: `internal/tools/requests_test.go`

**Interfaces:**
- Consumes: `sessions.DraftParams` (Task 3; import or move to `internal/requests` if the import cycle bites — then Task 3 imports it from there), `s.self`, `s.createQuestion`, `s.sessionFor`.
- Produces MCP tools (names exact):
  - `collab_sessions` → `[]{session, owner, about, asleep}` of sessions with `collaboration.open` and owner ≠ mine (empty owner counts as mine).
  - `request_open {to, kind, title, drafts:[{label,intent,text}], suggested}` → `{questionId, note}`.
  - `request_reply {request, drafts:[{label,intent,text,link}], suggested}` → `{questionId, note}`.
  - `request_read {request}` → the RequestView fields minus drafts.
  - `requests {}` → my session's requests (either party is this session), newest first.
- Behaviour:
  - Drafts create a Question: `Text` = `"<request title> · <state>\n<last other-side message, ≤200 chars>\n\n<suggested draft text>"`, `Options` = draft labels + `"Don't send"`, `For` = `[]string{self.Spec.Owner}` (empty owner → nil), `Action{Type: ActionSendRequest, Params: DraftParams.Map()}`, `Reason: ReasonTool`. They do not block; `note` says the owner will decide and a line arrives in the inbox either way.
  - Refusals: 1–4 drafts; `suggested` must be one of the labels; labels unique, ≤ 60 chars; text ≤ 4000; opener target must exist, be open and not owned by my owner; reply request must include this session as a party; `requests.Apply` dry-run on a copy refuses an intent that is not this side's turn (same reason text).
- [ ] **Step 1: Write the failing tests** (pattern of `peers_test.go`): `TestCollabSessionsHidesClosedAndOwn`, `TestRequestOpenCreatesCardForOwner` (For = owner, options end with "Don't send", action params round-trip), `TestRequestOpenRefusals` (closed target, own owner, 5 drafts, bad suggested), `TestRequestReplyRefusesWrongTurn`, `TestRequestReadNotAParty`.
- [ ] **Step 2: Run, expect FAIL** (`go test ./internal/tools/ -run Request|Collab`).
- [ ] **Step 3: Implement and register** with descriptions that tell the agent: every message is shown to its person first; propose options with the best one as `suggested`; one request per topic.
- [ ] **Step 4: Run, expect PASS**, `make test lint`.
- [ ] **Step 5: Commit** `tools: collab_sessions and request tools`.

---

### Task 5: fleet, CLI, docs (tiny)

**Files:**
- Modify: `pkg/fleet/fleet.go` (aliases)
- Modify: `internal/cli/` (new `collab.go`, `requests.go`; `--owner` hidden flag on `tiny new`)
- Modify: `README.md`, `docs/` page for helpers' tools
- Test: `internal/cli/collab_test.go`

**Interfaces:**
- Produces: `fleet.RequestView = sessions.RequestView`, `fleet.DraftView = sessions.DraftView`. CLI: `tiny collab open <session> --about "<text>"`, `tiny collab close <session>`, `tiny requests` (table: name, title, from, to, state, waits), `tiny request <name>` (thread). `tiny new --owner <name>` (hidden; for testing two owners alone).
- [ ] **Step 1: Failing test** `TestCollabOpenNeedsAbout` and `TestRequestsTable` (golden output on a fake store).
- [ ] **Step 2: Run, expect FAIL.**
- [ ] **Step 3: Implement; document** the switch, requests, the five tools and that stage 1 trusts everyone with greenhouse access (stated plainly).
- [ ] **Step 4: `GOTOOLCHAIN=go1.26.0 make test lint`, expect PASS.**
- [ ] **Step 5: Commit** `cli: collab and requests; docs`.

---

### Task 6: App bindings

**Files (tiny-systems-app):**
- Create: `requests.go`, `requests_test.go`
- Modify: `app.go` (`Asking.Request *RequestCard`), `go.mod` (tiny to the commit/tag with Tasks 1–5)
- Modify: `demo.go`/demo data, `frontend/web/shim.js`

**Interfaces:**
- Consumes: `fleet.RequestView`, `Client.Requests/Request/SetCollaboration`.
- Produces (Wails-bound):
  - `func (a *App) Requests(t Target) ([]fleet.RequestView, error)`
  - `func (a *App) Request(t Target, name string) (fleet.RequestView, error)`
  - `func (a *App) SetCollaboration(t Target, session string, open bool, about string) error`
  - `type RequestCard struct { Request, Title, State string; Suggested string; Drafts []string }` on `Asking` for `sendRequest` questions, so the card shows the suggestion and the request it belongs to.
  - `Row` gains `Owner string`, `CollabOpen bool`, `About string`.
  - Demo greenhouse: two owners, one open session each, one request in `proposed` with a pending draft for me.
- [ ] **Step 1: Failing test** `TestAskingCarriesRequestCard` (a sendRequest Question maps to Asking with Request card, suggested label) and `TestDemoRequests` (demo has one request waiting for me).
- [ ] **Step 2: Run, expect FAIL** (`go test -run 'RequestCard|DemoRequests' .`).
- [ ] **Step 3: Implement**; regenerate bindings with `wails generate module`.
- [ ] **Step 4: `go test -race ./...`, expect PASS.**
- [ ] **Step 5: Commit** `requests: bindings and demo data`.

---

### Task 7: App screens

**Files (tiny-systems-app):**
- Modify: `frontend/src/main.js`, `frontend/src/style.css`, `frontend/index.html`
- Modify: `frontend/web/shim.js`
- Test: `frontend/e2e/app.spec.js`, `frontend/e2e/feedback.spec.js` (new screens join the sweep)

**Interfaces:**
- Consumes: Task 6 bindings.
- Produces:
  - Rail entry **Requests** under the greenhouse tiles with a count of requests waiting for me.
  - Requests list: open first; row = title, kind, other side (`owner · session`), state chip, "waits for you" dot.
  - Request view: title, state, plan (when agreed), thread (side, intent, text, "approved by"), delivered link, pending draft card inline.
  - Draft card (anywhere cards show): options as buttons with the suggested one first and marked "suggested", "Edit…" (textarea, sends the typed text) and "Don't send"; ≤ 4 options.
  - `helperMenu(r)`: "Open for collaboration…" (dialog with the about line, prefilled from the title) or "Close for collaboration"; a small open marker on the helper row.
  - All actions use the busy model (`run`/`activity`) so every click answers at once.
- [ ] **Step 1: Failing e2e tests**: `requests list shows what waits for me`, `answering a draft with its suggestion sends it and the state moves`, `edit sends my own text`, `don't send leaves the thread unchanged`, `opening a helper for collaboration asks what it can help with`.
- [ ] **Step 2: Run, expect FAIL** (`cd frontend && npx playwright test -g "request|collaboration"`).
- [ ] **Step 3: Implement**, shim entries for `Requests`, `Request`, `SetCollaboration`, and Answer on a sendRequest card updating the demo request.
- [ ] **Step 4: `scripts/check.sh`, expect "all checks passed".**
- [ ] **Step 5: Commit** `requests: list, thread, draft cards and the collaboration switch`; README bullets and website `content/docs/fleet-screen.md` section in the same round (website commit separate).
