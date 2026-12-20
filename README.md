# ◇ tiny

[![test](https://github.com/tiny-systems/tiny/actions/workflows/test.yml/badge.svg)](https://github.com/tiny-systems/tiny/actions/workflows/test.yml)
[![lint](https://github.com/tiny-systems/tiny/actions/workflows/lint.yml/badge.svg)](https://github.com/tiny-systems/tiny/actions/workflows/lint.yml)
[![release](https://img.shields.io/github/v/release/tiny-systems/tiny)](https://github.com/tiny-systems/tiny/releases/latest)
[![Go Reference](https://pkg.go.dev/badge/github.com/tiny-systems/tiny/pkg/session.svg)](https://pkg.go.dev/github.com/tiny-systems/tiny/pkg/session)
[![license](https://img.shields.io/github/license/tiny-systems/tiny)](LICENSE)

**A coding agent with no keys and no open ports — the real Claude Code, Codex and Gemini CLIs, as pods on your own Kubernetes.**

![tiny demo: a session is created, its pod is killed mid-task, and the fleet screen shows it still working](https://tinysystems.dev/static/demo.gif?v=clean1)

An agent that reads issues, pulls dependencies and browses the web is an
agent that will eventually be told to do something by someone who is not
you. The question is what it is holding when that happens.

In tiny it is holding nothing it does not need. No git credentials by
default — work leaves as a `git bundle` that a courier job pushes with a
short-lived token the agent never sees. No cloud credentials, and no route to the metadata endpoint
that would mint some. Nothing listens on the pod, so there is no inbound
surface to attack: you reach a session through the Kubernetes API, not
through a port. When it needs to do something it cannot undo, it asks —
and **your answer runs with your credentials, not its**.

It runs the genuine vendor CLIs, not a copy of them, with a persistent
workspace. Close the lid and a session keeps working, through rate limits
and pod restarts. `tiny handoff` moves a session you are already in —
files, uncommitted changes and transcript — into the cluster.

```
$ tiny new "fix the flaky checkout test, open a PR"
  ◌ session s-x7k2f created on prod/team-a
  ◌ creating workspace and pod
  ◌ pulling images / creating containers
  ● agent up (s-x7k2f-agent)

$ tiny
    NAME        STATE      AGE   CPU    MEM  WHAT
  ✳ s-x7k2f     needs you  12m   84m  512Mi  May I force-push the rebased branch?
  ● api-fix     running     3h  212m  1.1Gi  migrating auth tests to vitest
  └ ● api-db    running    41m  907m  2.9Gi  rewriting migrations in golang:1.26
  ● night-run   running     8h    1m  301Mi  ⏸ Usage limit reached · continuing at 5:20pm
  ✓ readme      done        2d
  · ✉ broadcast to all…
  · ＋ new session
  · ⚙ new session with options…
  · ☰ namespace settings
  · ✕ quit

  [enter] attach  [a] answer  [m] message  [b] broadcast  [d] delete  [n] new  [o] new with options  [q] quit
```

CPU and memory are self-reported by each session from its own cgroup — no
metrics-server, no extra RBAC. WHAT is live: the agent's declared title,
refreshed by its own turns; a session paused on a usage limit says so and
resumes itself.

## The containment, precisely

Security claims are worth what their exceptions are worth, so both halves
are here.

| closed | how |
|---|---|
| repo credentials | none in the pod by default: work leaves as a `git bundle` and a [courier job](https://tinysystems.dev/docs/outbox/) pushes it with a short-lived token. Opting into a deploy key (`tiny setup`) puts one there — see the open list |
| cloud credentials | none in the pod, and the egress policy blocks `169.254.169.254`, the endpoint that hands out an instance's IAM role |
| inbound network | nothing listens — no `containerPort`, the MCP sidecar binds `127.0.0.1`. You reach a session through the Kubernetes API, under your RBAC |
| lateral movement | default-deny egress cuts other namespaces, the node, and every port except 80/443 |
| the container | restricted profile: runtime seccomp, every capability dropped, no privilege escalation, non-root — what keeps "owns the agent's uid" from becoming "owns the node". `--runtime-class gvisor` (or `tiny sandbox on` for every new session) adds a user-space kernel on clusters that have gVisor, closing the shared-kernel path. `--unconfined` lifts the profile per session, for rootless buildah |
| DNS as a channel out | with the allow-list on, the proxy is the session's only resolver: cluster names are answered, everything else is `NXDOMAIN`, and external hosts are resolved by the proxy on `CONNECT` |
| acting as the agent | approving a question runs in *your* client with *your* credentials — which is why the web page is read-only |

| open | why |
|---|---|
| the model credential | by default it lives in the agent pod, because the real vendor CLI needs one. For Claude you can take it out: `tiny gateway on` keeps it in the egress proxy and gives pods a placeholder, and `tiny federation` (API billing) stores none at all. A Gemini API key goes to the proxy the same way whenever the allow-list is on. Either way a compromised session can still spend quota while it runs; it can't walk off with a long-lived key ([details](https://tinysystems.dev/docs/model-credentials/)) |
| HTTPS to the internet | by default, yes: a NetworkPolicy matches addresses, not hostnames. The [hostname allow-list](https://tinysystems.dev/docs/egress/) narrows it to named hosts — though allow-listing `github.com` still permits a gist |
| the agent's own tool calls | it runs `--permission-mode bypassPermissions`. `ask_human` is cooperative — nothing intercepts it |
| a deploy key, if you add one | `tiny setup` offers to mint one, and the entrypoint copies it to the agent's `~/.ssh`. Convenient for private repos, but it is a long-lived write credential in the pod. The outbox exists so you never have to |

The boundary is the pod, the absent credentials and the network policy —
not a veto over what the agent runs. The third leg of the [lethal
trifecta](https://simonwillison.net/tags/prompt-injection/) is narrowed
by the policy and cut by the allow-list, which routes every outbound
connection through a `CONNECT` proxy that filters by hostname without
terminating TLS.

Full detail: [threat model](https://tinysystems.dev/docs/threat-model/) ·
[egress policy](https://tinysystems.dev/docs/egress/) ·
[the gate](https://tinysystems.dev/docs/gate/)

## What makes it different

- **The agent needs no repo credentials.** It commits locally and drops a
  `git bundle` in `/workspace/outbox/`; a courier job rebases and pushes
  with a `GITHUB_TOKEN` that never enters the agent's pod. With no key in
  the pod a prompt-injected agent cannot push, force-push or reach your
  other repositories — the capability is not there. `tiny setup` can mint
  a deploy key for repos you would rather the agent pushed to directly;
  take it and the agent *does* hold a long-lived write credential, so
  take it deliberately.
- **It's the real CLI, not a wrapper.** Attach and you're in genuine
  Claude Code (or Codex) over a TTY: hotkeys, slash commands, plan mode,
  subagents, skills from your repo, your `.mcp.json` servers. tiny does
  not parse or proxy the agent, so new agent features work without us
  shipping anything.
- **Hand off the session you're already in.** `tiny handoff` from a
  project with a live local Claude Code session ships its working tree
  (dirty files and `.git` included) and transcript into the cluster, and
  the agent picks the conversation up there. Start on the train, finish
  in the cluster.
- **Three agents, one flag.** `tiny new --agent codex` runs OpenAI's
  Codex instead of Claude, `--agent gemini` Google's Gemini CLI;
  `--model` picks the model for any of them. Sign in with the plan you
  already pay for — Claude Pro/Max, ChatGPT Plus, or a Google account
  (`tiny setup` copies the login from your machine, or takes an API key).
- **The same box, without an agent.** `tiny run` runs one command in a
  session's confinement, with no model and no credentials, streams its
  output and exits with its exit code. Run an unfamiliar repo's tests
  under gVisor:
  `tiny run --image node:22 --runtime-class gvisor --repo https://github.com/acme/app -- npm test`.
- **Sessions survive pod loss.** The workspace is a persistent volume and
  the pod is disposable: a rescheduled pod resumes the transcript and
  keeps going. We test this by force-killing pods mid-task.
- **Any image becomes an agent environment.** `--image golang:1.26`,
  `--image maven:3-eclipse-temurin-21`, or your own dev image: an init
  container injects the agent (claude, codex, a static tmux, the
  entrypoint; Node and the Gemini CLI only for gemini sessions) into
  whatever you name. The contract is glibc, git and
  /bin/sh; you don't maintain a special image.
- **Extra MCP servers per session.** `spec.mcpServers` gives the agent
  more tools, with any of the agents. Set `url` for a server the pod can
  reach over HTTP, or `command` (with optional `args`) to start one inside
  the agent container. Values may not contain whitespace, quotes or
  backslashes.

  ```yaml
  apiVersion: agents.tinysystems.io/v1alpha1
  kind: Session
  metadata:
    name: browse
  spec:
    task: "Open the staging site and check the login page."
    mcpServers:
      - name: bp
        url: http://director.tools.svc:8080/mcp/run/abc
      - name: pw
        command: npx
        args: ["@playwright/mcp", "--headless"]
  ```

  Servers every helper should have go on the greenhouse or a channel
  instead: `tiny mcp add linear https://mcp.linear.app/mcp` (or
  `tiny mcp --channel website add …`) and every new session in it starts
  with them, after its own (a server of the same name in `spec.mcpServers`
  wins). A channel lists servers by `url` only, since a `command` would
  run inside every helper created there, whoever made it; commands go on
  the greenhouse. `tiny new --mcp-skip NAME` leaves one out. Sessions already
  running keep what they started with. The greenhouse's list is kept in
  the `mcpServers` key of `tiny-settings`, a channel's in its
  `spec.mcpServers`; the session notes in its `tinysystems.io/mcp-inherited`
  annotation which servers it took from where.

  Every session of the same owner can read these values, and so can anyone
  with a key to the greenhouse. Keep tokens and passwords out of URLs and
  arguments. With the egress allow-list on, address an
  HTTP server inside the cluster as `<service>.<namespace>.svc`. A bare
  service name like `http://director:8080` is sent through the proxy, and
  the proxy refuses it unless the name is on the allow-list.
- **Sessions spawn sessions — through a human gate.** A light root session
  plans, then asks to start specialists in the right toolchain with the
  right cpu/memory. You approve each spawn from the fleet screen; children
  render under their parent.
- **Playbooks: several assistants decide, code counts.** `tiny playbook run
  review-panel owner/repo#212` starts four reviewers on different
  assistants (plus a teammate seat, if you like), each voting on its own;
  the decision is the option with a quorum of votes, counted by your
  client from each seat's own vote. One approval per run; seats can't
  change anything outside their workspace and stop when the run ends. See
  [playbooks](https://tinysystems.dev/docs/playbooks/).
- **Channels: helpers grouped by project.** `tiny channel new website
  --topic "..."` and `tiny new --channel website "..."`: every helper
  started in a channel reads its topic first; each helper has one home
  channel, and moving one (`tiny channel move`) leaves its pod running.
  A channel is a `Channel` object in the greenhouse, so every teammate
  and client sees the same ones; members can start one, and only the
  owner changes a brief once it's there. See
  [channels](https://tinysystems.dev/docs/channels/).
- **Sessions share a namespace, on purpose.** A sandbox exists to keep
  agents away from each other; these can reach each other when you want
  them to. One session drops a file in the artifact store and another
  picks it up, `expose_port` publishes a dev server as a Service so a
  second session can curl it, and an image one session builds is what the
  next one runs. There is no direct message passing between agents —
  coordination goes through artifacts, ports, or a person.
- **A read-only web page, one checkbox.** The `web` add-on serves the
  fleet plus each session's blast radius — files changed, lines, branch,
  and the files two sessions are both editing — at `kubectl port-forward
  svc/tiny-web 8080`. It can only read: approving a question runs with
  *your* credentials, so answering stays in the CLI.
- **A hostname allow-list, not an address one.** Switch on the proxy and
  every outbound connection goes through a `CONNECT` filter that reads
  the hostname before the tunnel opens — no CA in your image, no TLS
  terminated. The internet rule disappears from the policy, and the
  proxy becomes the session's only nameserver — cluster names answered,
  everything else `NXDOMAIN` — so DNS stops being a channel out too.
  Refusals, lookups included, land in `tiny egress denied`.
- **Containment the agent can't opt out of.** The `egress` add-on puts a
  default-deny NetworkPolicy on session pods: this namespace and
  http/https out, nothing else. That closes the cloud metadata endpoint
  at `169.254.169.254` — the documented route to an instance's cloud
  credentials — every port but 80 and 443, and other namespaces. It does
  not stop exfiltration over 443, and it only bites if your CNI enforces
  NetworkPolicy, which the settings screen checks and says out loud.
- **Namespace add-ons, one checkbox each.** A namespace is a group of
  agents — a team, a project, one person. Its settings screen can switch
  on a **zot registry cache** (one Docker Hub pull per image per
  namespace: 191s cold, 9s warm in our tests) and a **minio artifact
  store** (sessions hand each other files with `mc cp build.tar
  store/artifacts/`). Agents can request the store themselves through the
  gate — your y both approves and provisions it. The
  cache is a push target too: a buildah session builds an image, pushes
  it to `$TINY_REGISTRY`, and the next session runs what the last one
  built — build, push, spawn, all inside the namespace.
- **Every decision is an auditable object.** When the agent asks before
  acting, the question parks as a Question CR until a person answers, and
  the answer runs with *their* credentials, not the agent's:

```sh
kubectl get questions
NAME      SESSION   QUESTION                                        ANSWER
q-pr5qp   s-x7k2f   May I force-push the rebased branch?            yes
q-8w6lw   root      …start a session in golang:1.26 (cpu 1) — allow?  allow
```

## How it works

**There is no server and no operator pod.** The namespace runs the
sessions you started and the add-ons you switched on, and nothing else.

```mermaid
flowchart LR
  cli["tiny CLI / fleet screen<br/>(any machine with kubectl)"]
  subgraph ns["your cluster - one namespace"]
    crd["Session + Question CRDs"]
    subgraph pod["session pod - Deployment"]
      agent["agent: claude, codex<br/>or gemini, in tmux"]
      mcp["tiny-mcp sidecar<br/>ask_human, set_title, show_user, spawn"]
    end
    ws[("workspace PVC<br/>transcript, inbox, outbox")]
    subgraph addons["add-ons, one checkbox each"]
      zot["zot registry cache"]
      minio["minio artifact store"]
      runner["GitHub Actions runner"]
    end
  end
  issue["GitHub issue<br/>labeled tiny"]
  pr["pull request"]
  cli -->|"creates workloads, answers<br/>questions - with YOUR credentials"| crd
  crd --> pod
  agent --> mcp
  pod --> ws
  mcp -->|"blocked calls park as Questions<br/>until a human answers"| crd
  issue --> runner
  runner -->|"tiny deliver, into the inbox"| crd
  ws -->|"git bundles, tiny export"| runner
  runner -->|"push + PR with the job's<br/>short-lived token"| pr
  agent -.->|"image pulls"| zot
  agent -.->|"mc cp artifacts"| minio
```

Dead pods are replaced by the ReplicaSet, not by anything of ours; the
replacement mounts the same workspace and resumes the transcript.

- A **Session** is a Kubernetes object whose workload is a plain
  Deployment: the agent in a detachable tmux plus a small **tiny-mcp**
  sidecar on localhost — the agent's toolbox (`ask_human`, `set_title`,
  `show_user`, `session_list`, `session_create`, `session_send`, `await_reply`,
  `playbook_run`, `submit_verdict`, `run_status`, `run_finish`,
  `playbook_add_seats`, `expose_port`, `enable_store`, and for requests
  `collab_sessions`, `request_open`, `request_reply`, `request_read`, `requests`). Sessions of different agents can message
  each other; see [spawning](https://tinysystems.dev/docs/spawning/).
  Kubernetes itself resurrects dead pods — kill one mid-task and the
  replacement resumes the transcript; that is stock ReplicaSet behavior,
  not tiny code.
- Whoever **creates** a session materialises its workload with their own
  credentials — your CLI on `tiny new`, a runner job on `tiny deliver`.
  Deleting the session garbage-collects everything via owner references.
  A Go program can do the same with `github.com/tiny-systems/tiny/pkg/session`:
  `session.Create` makes the Session and its workload with the client you
  pass in, and `session.Delete` removes it. The package docs list the RBAC
  the caller needs. With `agent: command` it runs one command instead of
  an agent, with no model, no credentials, no token and no sidecar, under
  the same confinement as any session; `tiny run` is that from the CLI.
- The sidecar is powerless by design: it can create Questions and update
  its own session's status, and scale its own pod to zero for idle sleep
  (an admission policy refuses any other number or session), nothing else. When the agent reaches a
  decision it must not make alone, the tool call **blocks** — minutes or
  hours — until a person answers. And **answering is acting**: pressing y
  performs the approved action with *your* credentials, so the cluster's
  audit log names the human, not a service account.
- Agents keep a living **title** and turn-by-turn **activity**, so the
  fleet screen says what each session is doing *now*.

## Install

```sh
brew install tiny-systems/tap/tiny     # or a binary from Releases
tiny setup                             # one wizard: cluster, runtime, token, repo key
tiny new "your task"
```

As a kubectl plugin, with [krew](https://krew.sigs.k8s.io/):

```sh
kubectl krew install --manifest-url=https://github.com/tiny-systems/tiny/releases/latest/download/tiny-krew.yaml
kubectl tiny-agents setup
```

The plugin is named `tiny-agents`, so it runs as `kubectl tiny-agents`.
Upgrade a krew install with `kubectl krew upgrade tiny-agents`.

`tiny setup` pins your cluster, installs the runtime (2 CRDs, one
ServiceAccount and the admission policy that confines it — no pods), stores your agent credential (`claude setup-token` or an API
key), and mints an ed25519 **deploy key** for private repos — the private
half lives in your cluster, the public half is printed for GitHub. It never
reads your `~/.ssh`.

Re-run `tiny setup` any time: it only offers what's missing, and asks
before replacing an existing token. When a session's credential goes bad,
its fleet row says so in the agent's own words (`Invalid API key`, `OAuth
token has expired`) — replace the token, cycle the session's pod, the
transcript resumes.

## Everyday commands

| command | what |
|---|---|
| `tiny` | the fleet screen — who runs, who needs you |
| `tiny new [task]` | start a session; with no task, attaches you straight to the agent's terminal |
| `tiny new --image golang:1.26 --cpu 2 --memory 4Gi "…"` | session in your toolchain, sized |
| `tiny new --runtime-class gvisor "…"` | a session under gVisor: its system calls never reach the node's kernel (needs gVisor on the cluster) |
| `tiny sandbox on` | every new session runs under gVisor (refused if the cluster lacks it); `--runtime-class none` opts one out |
| `tiny new --image quay.io/buildah/stable --user 1000 --unconfined "…"` | a builder — agents build images and push them to the namespace registry (`--unconfined`: rootless buildah needs user namespaces) |
| `tiny new --agent codex --model gpt-5.2-codex "…"` | the same session, OpenAI's Codex inside |
| `tiny new --agent gemini "…"` | the same session, Google's Gemini CLI inside (`--yolo`, its own ask_user off: questions go through tiny) |
| `tiny new --dir . "…"` | ship this folder as the workspace — uncommitted changes and `.git` included, no git remote needed |
| `tiny run --image python:3.13-slim -- python3 script.py` | run one command in a confined session, no agent or credentials; output streams back and tiny exits with the command's code (`--repo`, `--dir`, `--runtime-class gvisor`, `--keep`, `-d`) |
| `tiny broadcast "demo at 10 — wrap up"` | one message into every unfinished session's inbox |
| `tiny handoff` | move THIS directory's local Claude Code session to the cluster, mid-conversation |
| `tiny attach <session>` | join the session's terminal directly (detach: `ctrl-q d`) |
| `tiny diff [session]` | what a session changed; with no name, the whole fleet plus file collisions |
| `tiny pause <session>` / `tiny resume <session>` | scale a session to zero and back; workspace and transcript kept (`--all` for every one) |
| `tiny idle-sleep <session> 2h` | a session that waits this long for a message sleeps (pod scaled to zero, 30m by default, `off` never); the next message wakes it |
| `tiny rm <session>` | delete a session with its workspace; asks first, warns about unexported bundles (`--all`, `-y` for scripts) |
| `tiny pull <session> [dir]` | bring a session's workspace back to this machine |
| `tiny shell <session>` | shell on a session's workspace — finished sessions too |
| `tiny collab open <session> --about "…"` / `tiny collab close <session>` | let other people's helpers send this session requests, or stop |
| `tiny requests` / `tiny request <name>` | requests with other people's sessions, and the thread of one |
| `tiny member add <name>` / `tiny member rm <name>` | give a person a member's key (a kubeconfig file, `./<name>.kubeconfig` or `-o <file>`): she works with her own helpers, cards and requests, but can't change greenhouse settings, read stored keys or hand out keys, with this app or kubectl; her helpers are named after her (`m-<name>--…`), and nobody else can start one under that name; `rm` takes it back at once and her helpers stay hers. A name is lowercase letters, digits and single dashes, at most 30 |
| `tiny questions` | every decision waiting on a human; `--json` for event sources, `--all` to include idle nudges |
| `tiny playbook run review-panel owner/repo#212` | several assistants review a PR on their own; the votes decide by quorum (`tiny playbook status` to follow) |
| `tiny gateway on` | keep the Claude credential in the egress proxy; agent pods hold a placeholder (`tiny federation` stores none, for API billing). A Gemini API key is kept there without asking whenever the allow-list is on |
| `tiny egress denied` | hosts agents tried to reach and were refused by the allow-list; `tiny egress allow <host>` widens it |
| `tiny new --agent gemini …` on an older allow-list | names the hosts the agent needs that the list refuses and asks before adding them (`--yes` adds them); declined, nothing starts |
| `tiny answer <question> <text>` | answer a ✳ card — and perform its action, as you |
| `echo "…" \| tiny deliver <session> --ensure --origin "github:o/r#3"` | pipe a message into a session's inbox; `--origin` remembers where the work came from, so a blocked session can be reported back there |
| `tiny setup` | interactive setup — and rotation: token, repo key |
| `tiny new --headless "fix the flaky test"` | a run-once helper: the task runs as one turn of `claude -p` and the session goes Done or Failed by itself; nobody can attach or message it. Anthropic bills `-p` as Agent SDK use, which a Claude plan's monthly API credit covers. Claude only; a greenhouse set up before v0.19.51 needs `tiny init` first |
| `tiny profile save work` | name a cluster/namespace target; use anywhere with `-p work` (`tiny profile list`, `tiny profile delete`) |
| `tiny init` | install or upgrade the runtime on a cluster; scriptable for CI (`--context X -n Y --yes`) |
| `tiny upgrade` | update the binary (checksum-verified, never downgrades), then run `tiny init` per cluster |

Every command and flag: **[tinysystems.dev/docs/commands](https://tinysystems.dev/docs/commands/)**.

On the fleet screen: `m` types a message straight into a session's prompt
(delivered through a durable inbox — it survives pod restarts and
usage-limit pauses), and **dropping a file onto the terminal** — fleet screen
or attached session — streams it to `/workspace/uploads/` with live
progress and hands the agent the path.
With profiles saved, the bare `tiny` start asks which fleet (work, home)
with last-used preselected — enter-enter repeats yesterday's. `--context`,
`-n` and `-p` skip the prompt; scripts never see it.

Attached-session tricks (it's tmux, prefix `ctrl-q` — `ctrl-b` works
too): `ctrl-q d` detach, `ctrl-q c` a plain shell beside the agent,
`ctrl-q ctrl-q` toggle between them, `ctrl-q [` scrollback.

## Working with another person's helpers (requests)

A session is closed to other people by default. `tiny collab open <session>
--about "what it can help with"` opens it: helpers of other owners can then
find it and send it a **request**, a thread between two sessions of different
owners. `tiny collab close <session>` shuts it again.

A request moves through the states `open` (the two sides talk), `proposed`,
`agreed`, `building`, `delivered` and `closed`. A closed request carries a
resolution: `done`, `answered`, `declined` or `handled` (a redirect closes as
`handled` and points at the other request). Every message in the thread is a
card the drafting session's owner approves; nothing crosses to the other side
unapproved. `tiny requests` lists yours and which ones wait for you;
`tiny request <name>` shows the thread.

Helpers get five tools for this: `collab_sessions` (who is open, and what
they say they can do), `request_open`, `request_reply`, `request_read` and
`requests`.

On the card, **Edit…** sends your own words in place of a draft, with the
suggested draft's intent (and link). A session's owner is whoever created it;
sessions a service account creates (the in-cluster runner) belong to the
greenhouse's owner, the person who ran `tiny init`.

"Closed" does two things: it keeps a session out of other owners'
`collab_sessions` and stops new requests from being addressed to it. A
helper keeps to its own owner either way: `session_list` and `await_reply`
show it only helpers of the same owner, `session_send` reaches only those
(another person's helper is asked through `request_open`), and every card
it makes is for its owner alone. A card that asks to do something runs
only while its helper is still there and the card is for that helper's
owner; otherwise it shows without its buttons and can only be answered in
words. Its agent holds no key to the cluster;
the tiny-mcp sidecar holds the helper's and relays its few calls. A helper
made before this release narrows the next time it wakes, resumes or
restarts.

### Owner and member

A greenhouse has one **owner**, the person who ran `tiny init` (it records
them and prints who). Everyone else gets a **member** key:

```
tiny member add <name> [-o <file>]   # writes a kubeconfig for one person
tiny member rm <name>                # takes it back
```

A member can start and work with her own helpers, answer her own cards, send
requests and read the rest of the greenhouse (the app still lists every
session). Enforced by the cluster (Role plus admission policies) against
member keys, whatever tool holds the file, she can't: change greenhouse
settings (`tiny-settings`, egress, gateway, federation), read stored keys,
create keys or members, or touch another person's helpers (update, delete,
exec, attach, shell). The one exception: while the owner keeps a helper open
for requests, she can deliver a request to it (one line, in the shape the app
writes, from her own side) and wake it. Her own pods can't mount secrets, run
privileged or on the host, or use another service account; the only
service-account token in them is the one her helper's `tiny-mcp` sidecar
needs, which no shell or program of hers can open. Her shells run the
helper's image, only sleep until opened, and sit inside the egress fence
like her helpers (helpers' and everyone's shells alike).
Her helper names carry the prefix `m-<member>--`; only she can create names
under it. A card that runs something when allowed comes only from a helper,
for that helper's owner: her key can't make one, so it can't put an act in
front of the owner that would run with the owner's key. Her helpers go with
everything they run: she can't delete one (or its Deployment) in a way that
leaves its pods running. `tiny questions` says in plain words what allowing
each card does (start a helper, open a port, turn on the file store, run or
grow a playbook, post a comment).

Projects (channels) are shared to use and the owner's to change. A member can
start a project, brief and all, and start or move her helpers into any
project. After that, only the owner can change a project's brief (its topic,
and the title the brief names it by), archive or bring one back, or delete
one, her own projects included: every new helper in the project reads that
brief first, the owner's helpers too.

What to know:

- A member's helpers need the sign-in gateway or federation, so no model
  credential is in the pod. Without one, her helper doesn't start.
- Codex helpers are refused for members.
- A member's helpers use the owner's model account (and its quota).
- `tiny member rm` stops the key within about 10-15 s. Her helpers stay.
- Member shells are refused on GKE Sandbox (the sandbox runtime class adds
  scheduling fields the policy can't allow).
- Helpers made before this release are narrowed at their next wake or restart.
  Until a helper that was running at the update restarts, its cards can't
  reach you (its old sidecar doesn't address them); the app marks such a
  helper (`Row.OldSidecar`) and offers "Restart to finish the update".
  Nothing restarts it by itself.
- The Actions courier (`tiny export`) never pushes a member's helpers'
  bundles: they hold no repo access, and it pushes with yours.
- Needs Kubernetes 1.30 or newer (the admission policies use only CEL
  available there).
- Tailscale access is separate: tiny doesn't manage who is on your tailnet.
- A card the app can't verify (its helper is gone, or it isn't for the
  person holding the key) shows without buttons; no action runs from it.

Requests need the new Session and Request CRDs: on a greenhouse set up before
this release, run `tiny init` (needs cluster-admin) first. Until then sessions
still start (unowned), but `tiny collab` refuses and the app says the
runtime predates requests.

## Label an issue, get a PR

The repo carries a [workflow](.github/workflows/tiny.yml): label an issue
`tiny` and a five-second job on the in-cluster runner (a namespace-settings
add-on) pipes it into the root session's inbox. The session works — reaching for a specialist session only when a task
genuinely needs another toolchain — and ships **through the outbox**:

**Agents hold no credentials at all.** To send work out, a session writes
a git bundle to `/workspace/outbox/` — `git bundle create
/workspace/outbox/tiny-issue-7.bundle tiny/issue-7` — and a courier job
(`tiny export`, driven by the push/label events, or on demand) lifts
pending bundles out over the exec API, rebases them onto `main`, and
pushes with the job's own short-lived token: `tiny/issue-N` becomes a
pull request. A bundle is retired only after its push succeeds. Nothing
to paste, nothing stored, and a compromised agent can neither push nor
call the GitHub API.

**When the agent needs a decision**, it calls `ask_human` and blocks. The
courier reports that back: it runs `tiny questions --json`, and any
question whose session remembers where it came from (`tiny deliver
--origin`) is posted as a comment on the originating issue — the question,
its options, and the `tiny answer` command that resolves it. Notification
only: answering runs the gated action with *your* credentials, so it
happens in a terminal, never as a reply. (The courier's RBAC lets it read
questions, never answer them — an approval arriving as issue text would
put decisions in the same channel as the untrusted input the gate guards
against.)

One-time GitHub setting for the PR half: org **Settings → Actions →
General → Workflow permissions → allow GitHub Actions to create and
approve pull requests**.

## Honest limitations

Things this does not do well yet, so you don't discover them the hard way:

- **Mid-turn work is lost on pod death.** Resume is transcript-level, the
  same as `claude --continue` on your laptop: a replacement pod picks up
  the conversation, not a half-finished tool call. The win is that nobody
  has to be present for it, not that recovery is magic.
- **The model is not self-hosted.** Agents sign in with a Claude or
  ChatGPT subscription and call cloud APIs. By default that credential
  lives in the agent pod; `tiny gateway on` or `tiny federation` takes the
  Claude one out (a Gemini key is out whenever the allow-list is on), but an injected agent can still burn your quota while
  it runs. Scope the account, restrict egress if your CNI can.
- **You need a machine that stays on.** kind on a laptop is fine for
  trying it, but sessions there die with the laptop — the point is a
  cluster that outlives your lid: k3s on an old PC is enough.
- **No background reconcile.** We deleted the operator on purpose, so
  hand-deleted resources stay deleted until some client next touches the
  session. Kubernetes still replaces dead pods; drift beyond that waits
  for a human.
- **Frontend has a friction point.** Code, tests and screenshot
  self-checks work in-cluster (`expose_port` + port-forward for
  previews), but the tight look-and-tweak loop of visual polish is still
  more comfortable on localhost at the end.
- **Claude's usage-limit auto-resume is battle-tested; Codex's and
  Gemini's aren't yet.** The wiring exists for all three, but only
  Claude's has been through a real limit for us.
- **Gemini is the newest agent.** Its session resume (`--resume latest`)
  and chat reading follow Gemini CLI 0.71; the Changes tab, questions and
  permission cards work as for the others. It signs in with a Gemini API
  key: Google ended free Google-account sign-in for Gemini CLI in June
  2026. Gemini CLI also asks before some commands even in YOLO mode (when
  parts of one came from text it doesn't trust); tiny shows that as a
  question with Allow once / Decline and types the answer into its prompt.
- **Images must be glibc with git for Claude and Gemini** — alpine works
  only for Codex sessions (its binary is static musl). Gemini runs on
  Node, which also needs libstdc++ (debian, ubuntu and fedora images have
  it).
- **`tiny handoff` is Claude Code only.** It reads the local Claude Code
  transcript, so a Codex session cannot be moved into the cluster this
  way. Everything after the move works for both.
- **Handoff ships the whole directory.** There is no `.gitignore` filter
  and no exclude list, so `node_modules`, build output and any `.env`
  travel up with the tree. Tidy the directory first if that matters.
- **The agent is not sandboxed from its own tool calls.** It runs with
  `--permission-mode bypassPermissions`, so inside its pod it can execute
  anything; `ask_human` is cooperative, not an interceptor. Containment
  is the pod boundary, the absent credentials, and the egress policy — not
  a veto on what the agent runs.
- **Weeks old.** The pieces above are real and tested, but this is a
  young codebase; read it before pointing it at anything precious. It is
  small on purpose.

## Layout

One repository, one version:

| path | what |
|---|---|
| `cmd/tiny` | the CLI and the fleet screen |
| `cmd/controller` | the tiny-mcp sidecar (its only remaining role) |
| `internal/workload`, `internal/actions`, `internal/addons` | what used to be the manager — run by whoever creates, answers, or toggles |
| `pkg/session` | create and delete sessions from your own Go code |
| `pkg/runtime` | install or upgrade the runtime from your own Go code, as `tiny init` does |
| `api/`, `config/` | the Session + Question CRDs and the embedded install manifests |
| `images/agent` | the agent image and the injectable payload |

---

> 🌱 Early and building in the open. We're small; stars are the main way
> people find projects like this, so if you want it to keep going,
> **a star up top genuinely helps.**

Website & docs: **[tinysystems.dev](https://tinysystems.dev)** · field
notes: [tinysystems.dev/blog](https://tinysystems.dev/blog/) · demo garden:
[seedling](https://github.com/tiny-systems/seedling)

MIT.
