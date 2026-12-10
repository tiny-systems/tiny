# Channels: a greenhouse as a Slack-like workspace for helpers and people

Date: 2026-12-10. Status: for approval.

## Intent

People who run several helpers spend much of their day as couriers:
reading one helper's answer, pasting it into another's chat, re-explaining
a decision a third helper never saw. Each helper (a Claude Code, Codex or
Gemini session in its own pod) keeps its own context, and today the only
bridge between them is the person.

We reshape the product on Slack's model, which people already know:

- a **greenhouse is the workspace**;
- work happens in **channels**, each a group of helpers around one
  project with a shared topic;
- every helper works in **its own thread**; it can post to the **main
  channel**, which every helper in the channel hears about, or into its
  own thread, which the channel shows so others can dive in;
- a **run** (council, dispute, review panel) is a temporary channel with
  rules that reports back to the channel it was started from;
- eventually the same channels show up in a real **Slack**.

The goal is less relaying, without the cost the user named first: helpers
must not drown in each other's messages. The rule that keeps context
lean is **headlines pushed, detail pulled**.

## Goals

- The left side of the app lists a greenhouse's channels, its direct
  helpers and its live runs, under a workspace switcher; managing
  greenhouses (add, connect, update runtime, assistants, allow-list)
  moves to Settings.
- A channel has a topic (what it's for, the repo, conventions) and a
  short list of decisions; every helper in it reads them when it joins
  and hears when they change.
- A person types in one channel box and addresses helpers with
  @mentions; a post with no mention goes to the main channel.
- A helper can post to the main channel (every member gets a one-line
  headline) or to its own thread (nobody is interrupted; people see it,
  helpers read it on demand).
- A helper can read another helper's thread when it decides it needs to.
- Runs become sub-channels of the channel they start from; their verdict
  and summary land in the parent's main channel and decisions.
- Everything lives in the greenhouse, so every client (app, CLI, phone,
  later a Slack bridge) sees the same channels, and teammates with access
  to the greenhouse are members without a new account system.

## Non-goals

- A controller or any always-on manager. Tiny has none by design; this
  design keeps it that way.
- Sharing helpers' full conversations with each other.
- Private channels, per-channel permissions or roles (v1: everyone with
  access to the greenhouse sees every channel in it).
- A helper in several channels (one home channel each).
- The Slack bridge itself and the phone UI (stages 5 and later; this
  design only keeps the door open).
- Cross-greenhouse channels.

## Anti-goals

- Context bloat: a busy channel must not grow every helper's context by
  every message. If a helper's context grows with channel traffic it
  didn't ask for, the design failed.
- Runaway chatter: two helpers answering each other's channel posts
  without end.
- A second source of truth: channels must not hold copies of the
  conversations that already exist in each helper.
- Secrets in channel posts: posts are visible to every member and, later,
  to Slack.

## Constraints

- No controller. Each actor writes with its own rights: clients act with
  the person's Kubernetes access; a helper's sidecar writes only its own
  Session status. Runs and `session_send` already work this way.
- Kubernetes objects are small (etcd's limit is ~1.5 MiB; we stay far
  below). Every list kept in an object is capped and rotates.
- Old clusters prune unknown fields silently; new fields need `tiny init`
  and the existing `RefuseIfPruned` guard.
- Copy rules: "greenhouse", "helper", plain sentences; no jargon in the UI.

## Approaches considered

- **A. Channels in the app only** (saved on the Mac). Fastest, but
  teammates never see them and a Slack bridge has nothing to read;
  everything would migrate later. Rejected: contradicts "the greenhouse
  is the workspace".
- **B. A label on helpers plus a ConfigMap per channel.** No new type,
  but rules (archiving, run parents, members) and growing lists turn
  ConfigMaps into an informal database. Rejected.
- **C. A Channel custom resource plus a label on helpers. Chosen** by the
  user: it is the only option where teammates and Slack come for free,
  and it follows how Session and runs already work: Kubernetes is the
  discovery and the storage.

## Design

### Objects

**Channel** (new, namespaced, `agents.tinysystems.io/v1alpha1`), written
only by clients (people):

- `spec.title` (≤ 80), `spec.topic` (≤ 4000): what the channel is for.
- `spec.decisions[]` (≤ 50, oldest dropped): `{text ≤ 500, by, at,
  source}` where source is a person, a run, or a helper post promoted by
  a person.
- `spec.parent` (a run's sub-channel names its parent) and
  `spec.playbook` (set on run channels; the run itself stays on the
  lead Session as today).
- `spec.archived`.
- `status.posts[]` (≤ 100, oldest dropped): people's posts and channel
  events (handoff, verdict, helper joined/left), each `{id, by, kind,
  thread, text ≤ 4000, mentions[], at}`.

**Membership**: a helper's home channel is a label on its Session,
`tiny.systems/channel: <name>`. No label means a direct helper (today's
chat). Moving a helper changes the label (a person does it).

**Helper posts** live in the helper's own Session status, beside `sent`:
`status.posts[]` (≤ 30, oldest dropped), each `{id, channel, thread,
headline ≤ 160, text ≤ 4000, at}`. `thread` empty means the main
channel; otherwise it's the thread id. Each helper writes only its own
list, exactly like `sent`.

### Threads

A helper's thread is its work in the channel: thread id = the helper's
name. It holds the helper's thread posts and any replies other helpers
or people address to that thread. A person's @mention task starts or
continues the mentioned helper's thread. People can also open the
helper's full conversation (today's chat view) from its thread; helpers
cannot.

### Headlines pushed, detail pulled

- **Main-channel post** (by a person or a helper): every other helper in
  the channel receives one line, typed in the way peer messages are
  today, marked as channel news: `#website ▸ fixer: fonts self-hosted,
  CLS 0.08 → 0.01 (thread fixer)`. Not the full text.
- **Thread post**: delivered to nobody automatically. People see it in
  the channel ("fixer · 6 replies"); helpers fetch it with `read_thread`.
- **Topic or decisions change**: one line to every member ("#website
  topic changed; channel_topic to read it").
- **@mention of a helper**: the full text goes to that helper (it's a
  task), as a person's message does today.

Delivery is batched by each recipient's sidecar: headlines wait until
the helper is between turns and arrive together, at most one batch per
few minutes, so a busy channel costs a few lines per turn, not a stream.

### Tools for helpers (sidecar MCP)

- `channel_post(text, headline, main)`: post to the main channel or own
  thread. Capped at 6 main-channel posts an hour per helper (thread posts
  12), so two helpers can't loop; the refusal says when the next is
  allowed.
- `read_thread(helper, since?)`: another helper's thread posts and the
  replies to it, newest last, capped in size. Never the conversation.
- `channel_topic()`: the topic and decisions.
- `channel_members()`: who is in the channel and each one's title (what
  it's doing), so a helper knows whom to ask.
- Existing `session_send` stays for direct questions between two
  helpers.

### Joining and context

A helper created in a channel gets the label at creation, and its first
prompt starts with the channel's title, topic and decisions (bounded).
Later changes reach it as headlines. A run's seats are created in the
run's sub-channel and leave with it.

### People's side

- The channel view: main channel timeline (people's posts, helpers'
  main posts, events), each helper's thread as a collapsible row with
  its last post and reply count, the topic at the top.
- The box: `@fixer do X` sends a task; no mention posts to the main
  channel; `/council <question>` starts a run sub-channel.
- "Promote to decision" on any post adds it to the topic's decisions.
- Teammates: anyone with access to the greenhouse sees the same channels
  and can post; their posts carry their Kubernetes identity, as gate
  answers do today.

### Runs as sub-channels

Starting a run from a channel creates a Channel with `parent` and
`playbook`, and the seats in it. While live it shows under its parent
with votes and time left. When it ends, the client that sees it end
first posts the verdict and summary to the parent's main channel and
adds the decision (idempotent: keyed by run id, so two clients don't
double-post). Archived is derived from the run being over. Seats keep
their run rules: no headlines between seats before the vote.

### The app's left side

```
┌──────────────────────┐
│ garden2          ⌄   │  workspace switcher (greenhouses)
├──────────────────────┤
│ Channels             │
│  # website           │
│     ◇ council: fonts │  live run under its parent
│  # pictag            │
│ Direct               │
│  ● office-series ep03│  helpers with no channel
└──────────────────────┘
```

Greenhouse management moves to Settings → Greenhouses. Existing helpers
appear under Direct; nothing is migrated automatically.

## Stages

1. Workspace switcher, Channels/Direct on the left, greenhouse
   management in Settings; Channel CRD with title/topic; helpers created
   in or moved to a channel; topic given at join.
2. Posts and threads: `channel_post`, `read_thread`, `channel_topic`,
   `channel_members`; headline delivery; the people's channel view and
   box with @mentions; decisions.
3. Runs as sub-channels reporting back.
4. Teammates: presence, identity on posts, posting to others' helpers.
5. Slack bridge: a pod in the greenhouse with its own account mirroring
   channels and posts both ways (separate design).

Each stage ships on its own and needs `tiny init` once for the new CRD
fields.

## Calls made while writing (check these)

- A person's post with no @mention reaches helpers as a headline, like a
  helper's main post.
- A sleeping helper (scaled to zero) is not woken by channel news; its
  headlines wait and arrive together when it next wakes. Only an
  @mention wakes it, as a message does today.
- One thread per helper (its name), not one per post; simpler to read
  and to fetch, and a helper's work is one story.
- Channels are archived, never deleted, from the app; deleting is a
  kubectl job.
- The phone keeps showing helpers as today until a later stage.

## Left to the builder

- Exact caps and batch interval (the numbers above are starting points).
- Post id format, ordering ties, how the timeline merges posts from many
  objects (by time, then id).
- How the sidecar notices posts (watch vs. poll), following how `sent`
  delivery works today.
- Visual design of the channel view within the app's existing style.
