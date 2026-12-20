# Greenhouse roles: Owner and Member

Date: 2026-12-20. Status: draft for the owner's approval.

## Why

Maksym and Yuliya share a greenhouse. Today the greenhouse file is the only
key, and whoever has it has the owner's full power: delete any helper, wipe
its code, change the internet allow-list or sign-ins, put the greenhouse to
sleep, delete it. Maksym's words: "so my wife can't destroy my greenhouse".

This replaces the 2026-12-16 decision in the requests spec
(`tiny/docs/superpowers/specs/2026-12-16-requests-design.md`, "How hard
invisible is": "household trust in v1 … strict per-person roles wait for a
real team"). The owner now wants roles for people, enforced.

## Goals

- Two roles per greenhouse: **Owner** and **Member**.
- **Owner's rule (verbatim): "all greenhouse global settings should be not
  allowed for members."**
- The greenhouse enforces it, not only the app: a member's file used with
  any tool cannot change settings or touch other people's helpers.
- A member gets her own key through an **Invite a person** flow; the owner
  can take it back at any time.
- The app shows a member what she can't do, greyed out with why, never a
  failing button.

## Non-goals

- More roles than two, per-project roles, custom permissions.
- Hiding what a member can *see*: reading settings, and seeing other
  people's helpers per the requests spec (open ones only in the app), stays
  as designed there. This spec is about what she can *change*.
- Usage limits per person (her helpers use the owner's model account as
  decided 2026-12-16).

## Anti-goals (failure even if it "works")

- Only the app hides buttons while the file still has full power.
- The owner locks himself out, or a greenhouse ends up with no owner.
- Existing greenhouses break on update: today's key must keep working as
  Owner with no action from the owner.
- Technical words in the UI (no "role binding", "service account",
  "namespace", "cluster").

## What each role can do

| Area | Owner | Member |
|---|---|---|
| Start helpers, runs; message, answer, stop, resume, wake **her own** | yes | yes |
| Delete, move, copy, change **her own** helpers | yes | yes |
| Same on **someone else's** helper | yes | no |
| Projects: create (with a brief), start helpers in one | yes | yes (shared to use) |
| Projects: change a brief or title, archive, delete | yes | no (owner's decision, 2026-12-20) |
| Answer a card meant for someone else | n/a (cards are per person) | no |
| Internet tab: mode, allow-list, one-click Allow | yes | no (reads it) |
| Sign-ins: model accounts, gateway, stored keys | yes | no (reads which exist, never secrets) |
| Advanced: runtime update, sandbox, sleep, any switch | yes | no |
| People: invite, take a key back, change roles | yes | no (sees who's in) |
| Put greenhouse to sleep / wake the greenhouse itself | yes | no |
| Delete greenhouse | yes | no |
| Remove greenhouse from *her own* app list | yes | yes (touches only her Mac) |
| Copy a Mac conversation into the greenhouse | yes | yes (becomes her helper) |

Member-blocked one-click actions on her own helper that would change a
setting (e.g. a stuck helper's **Allow** site) become **Ask the owner**:
a card to the owner "Yuliya's helper wants to reach example.com" with
Allow / Not now. *Call, see below.*

## How (approach A, chosen 2026-12-20)

### In the greenhouse (tiny)

- **Owner key:** today's key, untouched. On update, `tiny init` marks the
  existing identity as the greenhouse's owner.
- **Member key:** per person, revocable alone. Its permission allows
  sessions/questions/requests/projects work and reading settings, and
  nothing that writes the settings ConfigMap (`tiny-settings`), egress /
  proxy objects, model-account secrets, the runtime, or anything outside
  the namespace.
- **Own-only changes:** an admission check refuses update/delete of a
  Session (and its workspace, files, shell, attach) whose owner isn't the
  caller, unless the caller is the owner. Owner = the creator identity
  already recorded on sessions (requests stage 1).
- **Helpers:** a member's helper runs with no more power than the member.
  The requests spec's helper rules (no forged cards, no reading other
  owners' sessions) come with this work, since the shared `tiny-session`
  token would otherwise let any helper bypass roles.
- **Ask the owner:** a Question addressed to the owner, created by the
  greenhouse on the member's behalf; answering Allow runs the change as
  the owner.

### Invite a person

- People tab (owner): **Invite a person** → name → the app makes a member
  key and a file to send (the "a file someone sent you" path Add
  greenhouse already reads). Tailscale access stays a separate tailnet
  invite, explained in one line.
- People tab lists everyone: name, role, last seen if known, and for the
  owner **Take back access** (immediate; her helpers stay, owned by her,
  until the owner deletes them).
- Member sees the list without buttons.

### In the app

- On reading a greenhouse the app asks it what this key may do (one
  "can I" check per action group) and caches it with the greenhouse.
- Things a member can't do stay visible, disabled (`aria-disabled`, still
  focusable), with title and toast "Only the owner can change this."
  Settings tabs show their values read-only.
- Someone else's helper: its row and page show its owner's name; delete,
  move and the like are disabled with "This is Maksym's helper."
- If the greenhouse refuses anyway (old app, race), the error reads
  "Only the owner can do that." — never a raw refusal.
- The switcher, footer and greenhouse bar show the role only for a
  member ("Member" next to the greenhouse name in the switcher menu).

## Stages

1. **Roles in the greenhouse:** owner marking on update, member permission,
   own-only admission, helper token narrowing. Tested with a member-only
   key file (`kubectl` with it must fail for every blocked action).
2. **Invite a person + People tab:** make/send/take back a key.
3. **App:** can-I cache, disabled controls with reasons, owner names on
   others' helpers, friendly refusals, Ask the owner card.

Each stage ships on its own; stage 1 needs `tiny init` once (the update
flow does it). Release only when the owner says "release".

## Settled after the builder check

- **Who owns a helper is fixed by the greenhouse.** On create the owner is
  set to the caller's identity whatever the client sends; nobody can change
  it afterwards; "first person to open collaboration claims it" goes. On
  update `tiny init` gives every helper with no owner to the greenhouse
  owner (the requests spec promised this; it was never done).
- **The owner is recorded by the greenhouse** at `tiny init` time as the
  identity of today's key (whatever form it has; may be shared by the
  owner's Macs). Every policy exempts that identity.
- **Fields a member can't set on her own helper** (they are greenhouse
  switches in disguise): `unconfined`, `runtimeClassName`, `user`, and MCP
  servers whose address isn't already allowed (adding one would widen the
  allow-list; it becomes Ask the owner). Idle-sleep minutes and model are
  hers to set.
- **No secrets in a member's helpers.** A member's helper starts only with
  the model credential held outside the agent container (the gateway, as
  the "keep the Claude credential out of agent pods" work already does).
  If the greenhouse's gateway is off, New says "The owner needs to turn on
  the sign-in gateway before you can start helpers here." Gemini/Codex keys
  stored in the greenhouse follow the same rule.
- **Ask the owner → Allow is done by the owner's app**, with the owner's
  key, when the owner answers (in the app or on the phone page, which
  relays to the owner's Mac). Nothing in the greenhouse holds owner power
  for it. Until answered the card waits and the member's helper stays
  stuck with "Waiting for the owner".
- **Copying someone else's helper is refused** for a member: the copy
  would carry their code into hers.
- **Tailscale:** the invite's one line recommends limiting her tailnet
  access to the greenhouse's address and port; the app can't enforce it.
  Without SSH keys or other keys she can't do more than her key allows.

## Calls I made (check these)

- **Projects: shared to use, owner-only to change the brief** (owner's
  decision 2026-12-20, replacing "members may edit briefs"). A member can
  create a project with its brief and use any project for her helpers.
  Changing any project's topic afterwards, hers included, is the owner's:
  every new helper in it, the owner's too, reads the brief first. The
  title counts as brief (`ChannelBrief` names the project by it), and so
  does archiving (an archived project takes no new helpers). Delete was
  never in the member Role. Labels and annotations stay free; owner
  references and finalizers don't (garbage-collect or hold the project).
  Enforced by `tiny-member-projects` (param-less).
- **Ask the owner** instead of a dead Allow button for a member's stuck
  helper. Alternative: just disabled.
- **Taking back access keeps her helpers** (owner can delete them).
  Alternative: delete them too.
- **One owner per greenhouse.** Handing ownership over waits.
- Waking her own asleep *helper* is allowed; waking or sleeping the
  *greenhouse* is not.

## Left to the builder

- How the member key is made (service account token, client
  certificate, or k3s user), as long as it's per person and revocable.
- Admission mechanism (ValidatingAdmissionPolicy like
  `tiny-session-sleep`, or webhook) and exactly which resources and verbs.
- How helpers' tokens get narrowed (per-owner service account, no token
  in the agent container with reads through the sidecar, or both).
- The "can I" mechanism (SelfSubjectAccessReview or a tiny endpoint).
