# Channels, stage 1 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A greenhouse shows as a workspace of channels and direct helpers: a Channel object with title and topic, helpers created in or moved to a channel (topic given at join), a workspace switcher on the app's left side, greenhouse management moved into Settings.

**Architecture:** A namespaced `Channel` CRD in tiny (written only by clients, no controller); a helper's home channel is the label `tinysystems.io/channel` on its Session. `sessions.Store` gets channel CRUD and moves; `fleet` and the CLI expose them; the app binds them and redraws its left side per greenhouse.

**Tech Stack:** Go 1.26, controller-runtime client, kubebuilder markers + controller-gen, envtest; Wails v2 app, vanilla JS frontend, Playwright e2e against the web demo.

**Spec:** `tiny/docs/superpowers/specs/2026-12-10-channels-design.md` (stage 1 only).

## Global Constraints

- No controller or manager; clients write Channels with the person's own access.
- One home channel per helper; no label = direct helper. Label is `tinysystems.io/channel` (the spec wrote `tiny.systems/channel`; matching the existing `tinysystems.io/parent` label).
- Caps: channel name a DNS label of at most 40 characters; title ≤ 80; topic ≤ 4000.
- Copy: "greenhouse", "helper", "channel"; plain sentences; no jargon in UI.
- tiny: `GOTOOLCHAIN=go1.26.0 make test lint` (race on); if setup-envtest download fails, run `go test -race` with `KUBEBUILDER_ASSETS=bin/k8s/1.36.2-darwin-arm64` plus `bin/golangci-lint run`. Revert gofmt churn.
- App: `scripts/check.sh` before every push; the app must depend on a tagged tiny (TestEngineVersionNamesTiny), so the app is pushed only after a tiny release, which needs the user's "release".
- Never stage `tiny/images/agent/Dockerfile`. Commit as Tiny Systems <dev@tinysystems.io> with the session's attribution lines.
- Every user-facing change updates README + website docs in the same round.

## Review Focus

1. Creating a helper in a channel that doesn't exist or is archived must refuse with the channel's name, never create an unlabeled helper (the unvalidated-reference bug class). Pinned in Task 2.
2. An old cluster without the Channel CRD: listing channels must not break the helper list; the app shows "update the runtime" instead. Pinned in Tasks 2 and 1.
3. A teammate who can list Sessions but not Channels (RBAC gap): helpers still list, channels section says it can't read channels. Pinned in Task 2.
4. Moving a helper to a channel must not touch its running pod (label patch only). Pinned in Task 2.
5. A topic that is longer than the cap, or a channel name with capitals or spaces, is refused by the API server with a message the app shows. Pinned in Task 1 (envtest) and Task 6 (e2e).

---

### Task 1: Channel CRD

**Files:**
- Create: `api/v1alpha1/channel_types.go`, `api/v1alpha1/channel_validation_test.go`
- Generate: `config/crd/bases/agents.tinysystems.io_channels.yaml`, `api/v1alpha1/zz_generated.deepcopy.go`
- Modify: `internal/runtimeinstall/outdated.go` (+ its test)

**Interfaces:**
- Produces: `agentsv1.Channel{Spec: ChannelSpec{Title, Topic string; Archived bool}}`, `agentsv1.ChannelList`; printcolumns Title, Archived. `runtimeinstall.MissingFields` also reports `"Channel"` when the cluster has no channels CRD (only when CRDs are readable).

- [ ] **Step 1: Write the failing envtest** `TestChannelValidation` (follow `session_validation_test.go`): creating `Channel{Name:"website", Spec:{Title:"Website", Topic:"tinysystems.io"}}` succeeds; Topic of 4001 runes is refused; Title of 81 is refused; name `"Web Site"` is refused by the API server.
- [ ] **Step 2: Run** `KUBEBUILDER_ASSETS=$PWD/bin/k8s/1.36.2-darwin-arm64 go test ./api/... -run TestChannelValidation` — Expected: build failure, `Channel` undefined.
- [ ] **Step 3: Write `channel_types.go`** with markers: `+kubebuilder:object:root=true`, `+kubebuilder:resource:scope=Namespaced`, `MaxLength=80` on Title, `MaxLength=4000` on Topic, a name-length/shape rule as `+kubebuilder:validation:XValidation:rule="self.metadata.name.size() <= 40"` on the type; register in `init()` like Session. Then `make manifests generate`.
- [ ] **Step 4: Run** the envtest again. Expected: PASS.
- [ ] **Step 5: Test + implement outdated check**: `TestMissingFieldsReportsAbsentChannelCRD` (fake client with sessions CRD only → result contains `"Channel"`; with both → no `"Channel"`). Implement by Getting the `channels.agents.tinysystems.io` CRD; NotFound → append `"Channel"`; Forbidden → say nothing.
- [ ] **Step 6: Run** `go test -race ./internal/runtimeinstall ./api/...` — PASS. Commit `api: Channel CRD (title, topic, archived)`.

### Task 2: Store: channels, moves, create in a channel

**Files:**
- Create: `internal/sessions/channels.go`, `internal/sessions/channels_test.go`
- Modify: `internal/workload/workload.go` (label const), `internal/sessions/store.go` (CreateOpts.Channel, Row.Channel)

**Interfaces:**
- Consumes: Task 1 types.
- Produces:
  - `workload.ChannelLabel = "tinysystems.io/channel"`
  - `(s *Store) Channels(ctx) ([]agentsv1.Channel, error)` sorted by name; returns `ErrNoChannels` (wrapping NotFound/NoKindMatch) on a cluster without the CRD and `ErrChannelsForbidden` on Forbidden.
  - `(s *Store) CreateChannel(ctx, name, title, topic string) error`
  - `(s *Store) UpdateChannel(ctx, name string, title, topic *string) error`
  - `(s *Store) ArchiveChannel(ctx, name string, archived bool) error`
  - `(s *Store) MoveToChannel(ctx, session, channel string) error` ("" = direct)
  - `ChannelBrief(c agentsv1.Channel) string`
  - `CreateOpts.Channel string`; `Row.Channel string` (from the label).

- [ ] **Step 1: Write failing tests** in `channels_test.go` with the fake client used elsewhere in the package:
  - `TestCreateInChannelLabelsAndBriefs`: Channel website {Title "Website", Topic "Go generator; never commit .hugo_build.lock"}; `Create(CreateOpts{Task:"fix CLS", Channel:"website"})` → Session label `tinysystems.io/channel=website`, `Spec.Task` starts with `ChannelBrief(...)` and ends with `"fix CLS"`; brief contains `#website`, the title and the topic.
  - `TestCreateInMissingOrArchivedChannelRefuses`: channel "nope" absent → error contains `no channel #nope`; archived channel → error contains `#old is archived`; no Session created in either case.
  - `TestMoveToChannelPatchesOnlyTheLabel`: existing Session + Deployment; move to "website" → label set, Deployment's resourceVersion unchanged; move to "" → label removed; move to missing channel refuses.
  - `TestChannelsWithoutCRD`: fake client whose scheme lacks Channel → `errors.Is(err, ErrNoChannels)`; `Snapshot` still lists sessions.
  - `TestChannelsForbidden`: interceptor returning Forbidden on List ChannelList → `errors.Is(err, ErrChannelsForbidden)`.
  - `TestSnapshotRowCarriesChannel`: Row.Channel == label value.
- [ ] **Step 2: Run** `go test ./internal/sessions -run 'Channel'` — Expected: build failures (undefined).
- [ ] **Step 3: Implement.** `ChannelBrief` format (exact copy):
  ```
  You are a helper in channel #<name> (<title>). What this channel is for:
  <topic>

  Your task:
  ```
  followed by the task on the next line (Create joins them). Topic empty → omit the "What this channel is for" lines. Create validates the channel before anything else; MoveToChannel uses a merge patch on metadata.labels; Update/Archive use RetryOnConflict.
- [ ] **Step 4: Run** `go test -race ./internal/sessions` — PASS.
- [ ] **Step 5: Commit** `sessions: channels, move to channel, create in a channel with its brief`.

### Task 3: fleet + CLI + docs

**Files:**
- Create: `pkg/fleet/channels.go`, `pkg/fleet/channels_test.go`, `internal/cli/channel.go`, `internal/cli/channel_test.go`
- Modify: `pkg/fleet` CreateOpts passthrough if it wraps sessions.CreateOpts; `internal/cli/run.go` (`--channel` on `tiny new`); `internal/cli/root.go`; `README.md`; `../website/content/docs/commands.md`; new `../website/content/docs/channels.md`

**Interfaces:**
- Consumes: Task 2.
- Produces: `fleet.ChannelView{Name, Title, Topic string; Archived bool; Helpers int}`; `(c *Client) ChannelViews(ctx) ([]ChannelView, string, error)` where the string is a reason channels can't be shown (`"update the runtime to use channels"` for ErrNoChannels, `"you can't read this greenhouse's channels"` for forbidden) and error is for anything else. CLI: `tiny channel list|new <name> [--title] [--topic]|topic <name> <text>|archive <name>|unarchive <name>|move <helper> <channel|->`, `tiny new --channel <name>`.

- [ ] **Step 1: Failing tests**: `TestChannelViewsCountsHelpers` (two sessions labeled website, one direct → website Helpers 2); `TestChannelViewsExplainsAnOldRuntime` (no CRD → reason "update the runtime to use channels", nil error). CLI test `TestChannelCommandsRoundTrip` following `rm_test.go`'s fake setup: new → list shows it → topic → move → archive.
- [ ] **Step 2: Run** — FAIL (undefined).
- [ ] **Step 3: Implement**; `tiny channel move x -` means direct.
- [ ] **Step 4: Run** full tiny suite + lint (Global Constraints) — PASS.
- [ ] **Step 5: Docs**: `channels.md` (what a channel is, topic given at join, one home channel, move, archive; stages to come in one line), commands.md rows, README one paragraph. Commit tiny + website (website not pushed until release).

### Task 4: tiny release gate

- [ ] Ask the user for "release". On yes: tag next patch on tiny, wait for release + images, bump the app's go.mod to the tag. Until then app tasks run against the pushed pseudo-version locally and are committed, not pushed.

### Task 5: App bindings + demo

**Files:**
- Create: `channels.go` (app root), demo data in `demo_runs.go` or new `demo_channels.go`
- Modify: `app.go` (`NewSessionRequest.Channel`), regenerate `frontend/wailsjs` bindings, `frontend/web/shim.js` if it lists methods, `frontend/web/demo.json` via `scripts/web-demo.sh`

**Interfaces:**
- Produces Wails methods: `Channels(t Target) (ChannelsResult, error)` with `ChannelsResult{Channels []fleet.ChannelView; Reason string}`; `CreateChannel(t, name, title, topic string) error`; `UpdateChannel(t, name, title, topic string) error`; `ArchiveChannel(t, name string, archived bool) error`; `MoveHelper(t, session, channel string) error`; `NewSessionRequest.Channel string` → `CreateOpts.Channel`. Demo: channels `website` (topic set, 2 helpers) and `pictag` (1 helper), rest direct.

- [ ] **Step 1:** Go unit test `TestDemoChannelsMatchRows` (every demo row's channel names a demo channel). Run — FAIL.
- [ ] **Step 2:** Implement, regenerate bindings (`wails generate module`), run `scripts/web-demo.sh`. Run test — PASS. Commit.

### Task 6: Left side: workspace switcher, Channels and Direct; greenhouses into Settings

**Files:**
- Modify: `frontend/src/main.js` (`renderList`, rail views, `renderSettings`, `openNew`), `frontend/index.html` (switcher markup, remove Greenhouses rail button), `frontend/src/style.css`, `frontend/e2e/app.spec.js`

**Interfaces:**
- Consumes: Task 5 methods.
- Produces: `state.workspace` (a target key or `'mac'`), persisted in localStorage `workspace` (try/catch); `renderList()` draws only the current workspace: Channels (with helper counts, a `+` to add a channel) then Direct (helpers without a channel, today's rows incl. needs-you ordering and parent collapse); `'mac'` shows today's Mac group. Settings gains a **Greenhouses** tab rendering what `renderGardens()` renders today; the rail Greenhouses button goes; `openGarden` opens Settings → Greenhouses → that greenhouse. Search still searches every greenhouse and labels results by greenhouse.

- [ ] **Step 1: Failing e2e tests:**
  - `the switcher picks a greenhouse and the list shows its channels and direct helpers`: switcher lists every demo greenhouse and "This Mac"; picking garden shows `# website` (2) and `# pictag` (1) under Channels and the rest under Direct; reload keeps the pick.
  - `greenhouses are managed in Settings`: no rail button "Greenhouses"; Settings → Greenhouses shows the greenhouse rows; the greenhouse name in the switcher menu has "Manage greenhouses…".
  - `an old runtime says channels need an update`: demo greenhouse with Reason → Channels section shows "Update the runtime to use channels" with a button to Settings → that greenhouse's Advanced.
  - Existing tests that click `.group`/`.gadd`/rail `gardens` updated to the new places (keep their intent).
- [ ] **Step 2: Run** `npx playwright test -g "switcher|Settings|old runtime"` — FAIL.
- [ ] **Step 3: Implement.** Switcher: a button at the top of the list with the greenhouse name and a caret, opening `openMenu` with greenhouses, "This Mac", a divider, "Add a greenhouse…", "Manage greenhouses…". `+` beside a channel opens `newMenu` preset to that channel.
- [ ] **Step 4: Run** full Playwright suite — all pass. Commit.

### Task 7: Channel pane; create in and move to a channel

**Files:**
- Modify: `frontend/src/main.js` (channel pane, `openNew` channel select, helper row menu), `frontend/src/style.css`, `frontend/e2e/app.spec.js`

**Interfaces:**
- Consumes: Tasks 5–6.
- Produces: clicking a channel opens a pane: `#name`, title, topic (editable textarea with Save, shows the 4000 cap), its helpers as rows, **New helper here**, **Archive** (archived channels move to a collapsed "Archived" list and can be unarchived). New channel dialog: name (lowercase, digits, dashes, ≤ 40, checked live), title, topic. New helper dialog gains a Channel select (current channel preselected, "No channel" option). A helper's row menu gains **Move to channel…** (a select; "No channel" = direct).

- [ ] **Step 1: Failing e2e tests:**
  - `a channel is created with a topic and helpers start in it`: create `docs` with topic → appears under Channels → New helper here → the new helper row sits under `# docs` and its first message starts with "You are a helper in channel #docs".
  - `a helper moves between a channel and direct`: Move to channel… → website → row moves; again → No channel → back under Direct.
  - `a bad channel name is refused before sending`: "Web Site" shows the rule inline and Create stays disabled; a 4001-character topic shows the cap.
  - `archiving hides a channel until unarchived`.
- [ ] **Step 2: Run** — FAIL.
- [ ] **Step 3: Implement** (demo backend in `demo_*.go` must honour create/move/archive so the e2e can see results).
- [ ] **Step 4: Run** `scripts/check.sh` — all checks pass. Commit.
- [ ] **Step 5: Docs:** app README (left side, switcher, channels, Settings → Greenhouses), website `fleet-screen.md` and `channels.md` app section. Commit.

### Task 8: Ship (only on the user's "release")

- [ ] Tag tiny (if Task 4 hasn't), bump app go.mod, `scripts/check.sh`, push app + website, tag app, run `scratchpad/ship-app.sh RUN VER` in the background, report.
