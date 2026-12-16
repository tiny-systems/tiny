# Requests: two people working through their agents

Status: reviewed, decisions in (2026-12-16)

## Intent

Two people work independently, each with their own helpers on a shared
greenhouse, and talk to each other through those helpers. The first real
case: Yuliya owns the lumistack product and maintains its website with a
helper that has the lumistack MCP and no code; Maksym owns the code and
delivery and is often away from his desk. Today she hands him bugs,
feature ideas and questions directly.

What should happen instead: her helper raises a bug, feature or question
with one of his helpers. His helper looks into it against the code and
the work already planned, and comes back with a proposal: a fix, "fold
it into feature Y", "not a bug, it works like this", or "not now". Both
people have a say until there's a plan both accept. Then his helper
builds it, and her helper checks the result.

The person is never taken out of the loop. Every message an agent sends
to the other side is first shown to its person as a card: what it found,
the options, and the one it suggests. One tap sends the suggestion;
picking another or writing one's own is just as easy. This is on
purpose: a coding agent sees code but misses product needs, and letting
agents settle things between themselves would take away both people's
awareness of what is happening in their project.

Collaboration is between **sessions**, not people. A greenhouse holds
many sessions of both people, most of them private work. A session is
visible to the other person only while it is switched **open for
collaboration**. Someone who wants to be reachable in general keeps an
open "general questions" session.

## Goals

- Any session can be switched open or closed for collaboration from its
  chat settings, at any time. Closed (the default) means other people and
  their agents can't see it exists.
- A helper can see the open sessions of other people (name, owner, what
  it's for) and open a **request** to one of them: a bug, a feature or a
  question.
- A request is one thread between two sessions with a visible state, so
  "what is going on" is a glance at a list.
- Every outgoing message in a request is a draft until its session's
  owner approves it from a card with options and a suggested choice; one
  tap takes the suggestion. Approving is how it is sent.
- Both sides can comment, propose, accept, decline or redirect ("handled
  as part of request 7") until a plan is agreed; the builder side marks
  it delivered, the asking side accepts it or reopens it.
- An open session that is asleep is woken when a message is sent to it.
- Yuliya does all of this in the desktop app on macOS 12; Maksym in the
  app or on the phone page.

## Non-goals

- A person-to-person chat. People talk through their sessions' requests;
  the app is not a messenger.
- Agents agreeing, declining or sending anything without their person's
  tap. No "auto-approve" setting in v1.
- Sharing a session's conversation, files or repo with the other side.
  The other side sees only the request thread.
- Approvals in the Claude mobile app (investigated separately; the
  existing phone page is the phone surface for v1).
- Teams larger than a few people, roles, per-request permissions.
- Requests across greenhouses.
- Channels (2026-12-10 design). Requests stand on their own; a later
  stage can show a request as a kind of thread in a channel.

## Anti-goals

- Agents negotiating while the people drift out of the loop. If a flow
  makes a person approve something they didn't read, it failed even if it
  works.
- A closed session leaking: its name, title or activity showing up
  anywhere the other person or their agents can see.
- A helper gaining new power over someone else's sessions (waking,
  messaging, reading) outside a request its owner approved.
- Card fatigue: cards so frequent or so long that tapping the suggestion
  becomes reflex. A card must fit a phone screen.

## Constraints

- No controller or always-on manager in the greenhouse (tiny's rule).
  Whatever acts on an approval is the approving person's client, with
  their own credentials, as gated actions do today.
- Helpers' pods may not wake other sessions: the `tiny-session-sleep`
  policy allows a pod only to scale its own Deployment to 0, and
  `session_send` refuses an asleep peer. That stays.
- Yuliya's Mac runs macOS 12; the app supports it (0.1.60) and joins the
  tailnet with its built-in Tailscale.
- The greenhouse is `oci` (k3s, Tailscale only); new CRDs or fields need
  `tiny init` once.
- Today a helper can `session_send` to any session in the namespace.
  Across owners that must stop: between people, requests are the only
  path.

## Approaches considered

- **A. Approval cards on `session_send`.** A helper asks its owner before
  each send. Almost no new code, but no shared thread and no states: the
  history is split across two transcripts, and awareness is weak. Kept
  only as an idea for a quick trial.
- **B. A Request object in the greenhouse (chosen).** One object per
  request with both sides, a state and the messages; drafts go through
  the existing Question cards. Matches the flow as described, gives the
  states that awareness needs, ships without the channels work.
- **C. Channels first, requests as channel threads.** Stages 1 to 4 of
  the channels design before any value; channels are built for a room of
  helpers, not a two-sided negotiation.

Maksym picked B.

## Design

### Ownership and the switch

- A session gets an **owner**: the Kubernetes identity of whoever created
  it, recorded at creation and not editable by helpers. Existing sessions
  belong to the identity that runs `tiny` on the greenhouse today.
- A session gets **collaboration**: `open` (bool) and `about` (one line:
  what this session can help with, shown to the other side). Only the
  owner's client changes it; the chat settings show a switch and the
  line. Switching on asks for `about` (prefilled from the session title).

### The Request object

A namespaced CRD, one per request:

- `from`, `to`: session name, owner identity, and the session's `about`
  at the time (so the thread still reads well if a session is renamed or
  closed).
- `kind`: bug, feature or question. `title`: one line.
- `state`: open → proposed → agreed → building → delivered → closed.
  `closed` carries a resolution: done, answered, declined, or
  `handledIn: <request>`.
- `messages`: each with id, side (from/to), intent (comment, propose,
  accept, decline, redirect, deliver, reopen), text, the options the card
  offered and which was chosen, who approved it, and when. Bounded in
  count and size; long material goes in a link (a branch, a PR, a page).
- `plan`: the text of the last accepted proposal, so "what was agreed"
  never needs reading the whole thread.
- `delivered`: a link to look at (preview, PR, page) when marked
  delivered.

State follows message intents. The `to` side is always the one that
does the work (answers, fixes, builds); the `from` side asked. Rules (my
call, see "Calls made"):

| Intent | Who | When | Effect |
|---|---|---|---|
| comment | either | any state but closed | no state change |
| propose | either (counter-proposals allowed) | open, proposed | proposed; replaces the pending proposal |
| accept | the side that did *not* write the pending proposal | proposed | agreed; plan copied |
| answer | `to` | open, proposed (questions mainly) | closed: answered |
| deliver | `to` | agreed, building | delivered; link required |
| accept | `from` | delivered | closed: done |
| reopen | `from` | delivered, or closed done/answered | open |
| decline | either | any state but closed | closed: declined |
| redirect | `to` | any state but closed | closed: handledIn another request |

The first `to` message after agreed sets building. A bug or feature may
also end as `answer` ("not a bug, it works like this"). Tools, the app
and any policy enforce the same table.

### Drafts and cards

A helper never writes to a Request. Its tools create a **draft**: a
Question for its session's owner with a new gated action (send request
message), carrying the intended intent and text, the options, and the
suggested one. The card shows:

- the request's title and state, and the last message from the other side
  in one or two lines;
- what the helper found, short;
- the options, suggestion marked; plus "edit" and "don't send".

When the owner answers, their client carries out the action with their
credentials: appends the message (with the chosen option or edited text)
to the Request, moves the state, wakes the other session if asleep, and
puts one line in its inbox ("request 12 from Yuliya · website: new reply,
proposed"). "Don't send" tells the helper so; nothing reaches the other
side. Cards appear wherever questions appear today: the app's waiting
list and helper chat, notifications, and the phone page.

### Tools for helpers (sidecar MCP)

- `collab_sessions()`: open sessions of other owners: name, owner, about,
  asleep or awake. Closed sessions and own sessions never appear.
- `request_open(to, kind, title, text, options, suggested)`: drafts the
  first message; the Request itself is created when the owner approves.
- `request_reply(id, intent, text, options, suggested)`: drafts a reply.
- `request_read(id)`: the thread, plan and state.
- `requests()`: this session's requests, newest activity first.

They refuse with a clear reason: the target is closed; the request isn't
this session's; it isn't this side's turn for that intent. `session_send`
refuses a session with a different owner and points to `request_open`.

### Waking

The approving client wakes the receiving session, so no helper wakes
anything. Yuliya's credential may wake Maksym's sessions only while they
are open for collaboration, and may not touch his closed ones at all.
The request shows "waking" until the session reports running, as the Wake
button does.

### Closing a session mid-request

Switching collaboration off keeps its existing requests readable by both
sides and lets its owner finish them; new requests to it are refused, and
the other side sees "closed for collaboration". Deleting a session closes
its open requests as declined with a note.

### The second person

- **Access:** Yuliya joins Maksym's tailnet (a Tailscale invite) and the
  app gets a greenhouse credential with her own identity, revocable on
  its own. Settings gets an "Invite a person" flow that produces it.
- **What her credential allows:** household trust in v1 (see "How hard
  invisible is"): full access in the namespace; the app and tools show
  her only her own sessions, open sessions of others, and requests she
  is a side of, and wake only open sessions.
- **Her helper** is a tiny session on the same greenhouse, created under
  her identity, with the lumistack MCP. It uses Maksym's account through
  the greenhouse's model gateway (decided 2026-12-16): nothing for her to
  sign in to; her usage counts against his limits. The app should show
  usage per owner so that stays visible.
- **Identity in the UI:** messages, cards and the Requests list show
  owners by name.

### The app

- **Requests** on the left: open first, each with title, the other
  session and owner, state, and whether it waits for me.
- **Request view:** title, state, plan, the thread (each message with
  who approved it), any pending card inline, the delivered link.
- **Chat settings:** the collaboration switch and the about line.
- **Phone page:** cards work as today; a read-only thread view is enough
  for v1.

## Stages

1. Owner and collaboration on sessions; Request CRD; the tools; drafts as
   gated Questions; the app's Requests list, request view and switch.
   Testable by one person with two sessions marked as different owners.
2. The second person: invite flow, her credential and its limits, waking
   open sessions, `session_send` closed across owners, names in the UI.
3. Phone thread view, redirect to another request, the asker's helper
   checking a delivered link and proposing accept or reopen.

Each stage ships on its own; 1 and 2 need `tiny init` once.

## How hard "invisible" is (decided: in between)

Found in review: every helper pod runs as the one shared `tiny-session`
service account, whose token is mounted into the agent container (only
command sessions turn it off, `workload.go`). It can get and list every
Session (including `status.inbox` and `sent`) and every Question, and
create Questions. So a helper can read others' sessions with `kubectl`
whatever the tools filter, and can create a card addressed to anyone.

Decision (Maksym, 2026-12-16):

- **People: household trust in v1.** Yuliya's credential is her own
  (per person, revocable, named in answers) but not narrowed; "closed"
  hides sessions from her app and from her helpers' tools. The docs say
  plainly that a person with the greenhouse credential and `kubectl` can
  see everything. Strict per-person roles wait for a real team.
- **Helpers: enforced in the greenhouse.**
  - A helper can create a Question only with `spec.for` equal to its own
    session's owner (admission policy keyed on the caller's bound pod,
    like `tiny-session-sleep`). No card can be forged for the other side.
  - A helper can't read sessions, Questions or Requests of other owners
    beyond what `collab_sessions` and its own requests expose. How (a
    service account per owner, no token in the agent container with all
    reads going through the sidecar, or both) is left to the builder,
    with tests that use a token-only kubeconfig.
  - Waking stays with people's clients; helpers still can't wake.

This changes today's behaviour for every helper, not just requests:
anything a helper does today with the shared token outside the sidecar
must keep working or move into the sidecar.

## Calls made while writing (check these)

- Owner = the creator's Kubernetes identity; existing sessions go to
  today's admin identity.
- The Request is created only when the first draft is approved, so a
  refused opener leaves nothing behind.
- One request is between exactly two sessions; bringing in a third is a
  new request.
- Cards carry at most four options; longer reasoning sits behind "more".
- No auto-approve in v1, even for "acknowledged" replies.

## Left to the builder

- CRD names and field names; where owner and collaboration live (spec
  field vs annotation), given helpers must not be able to change them.
- Limits on messages per request and text size.
- How the invite produces the credential (service account token, client
  certificate, or k3s user) as long as it is per person and revocable.
- Exact card layout in the app and on the phone, within "fits a phone
  screen".
- How the app learns that a request waits for me (watch vs poll).
