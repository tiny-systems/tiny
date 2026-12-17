#!/bin/sh
# tiny agent entrypoint — the coding agent in tmux, resumable by design.
# TINY_AGENT picks which one: claude (default), codex or gemini — or "command",
# which starts no agent and runs the container's args once instead.
#
# POSIX sh on purpose: this script is INJECTED into arbitrary session images
# (spec.image: golang, maven, your dev image) which may not carry bash.
# Image contract: glibc, /bin/sh, git. Everything else travels with us.
#
# Contract with the Session controller:
#   TINY_TASK          the task (first prompt)
#   TINY_REPO          optional git URL cloned into the workspace on first run
#   TINY_HEADLESS      "true" runs the task as one turn of claude -p (see below)
#   TINY_SESSION_NAME  identity, for logs only (the sidecar carries the real one)
#   /workspace         the persistent volume; everything that matters lives here
#
# Resume rule: the FIRST pod for a session starts claude with the task; any
# later pod finds the transcript in the workspace and continues it instead —
# a rescheduled pod is a continuation, never a restart from zero.
set -u

# Everything we ship lives next to this script — /opt/tiny in our own image,
# /tiny when injected into a foreign one. The tree is relocatable.
TINY_HOME=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
export PATH="$TINY_HOME/bin:$PATH"

WORKSPACE=/workspace
MARKER="$WORKSPACE/.tiny/started"
# The pod spec blanks credential names this container must not hold: the
# Claude ones behind the model gateway or with federation, and every other
# agent's sign-in (a Claude session never holds the Google or ChatGPT
# login). Unset the blanks: an empty token is not the same as none to
# every tool.
for v in CLAUDE_CODE_OAUTH_TOKEN ANTHROPIC_API_KEY ANTHROPIC_AUTH_TOKEN \
         TINY_CODEX_AUTH_JSON OPENAI_API_KEY \
         TINY_GEMINI_OAUTH_JSON GEMINI_API_KEY; do
  eval "[ -n \"\${$v:-}\" ]" || unset "$v"
done
AGENT="${TINY_AGENT:-claude}"
export CLAUDE_CONFIG_DIR="$WORKSPACE/.claude"
# uid 61000 has no passwd entry in a foreign image; HOME must still point
# somewhere writable or git/go/claude all sulk.
export HOME="$WORKSPACE"
# Claude Code draws with Unicode; without a UTF-8 locale every glyph
# degrades to '_' and the whole TUI looks broken.
export LANG=C.UTF-8 LC_ALL=C.UTF-8
# The IMAGE owns claude's version — deterministic pods, no over-the-air
# self-updates half-applied into the workspace, no restart nagging. New
# claude arrives the honest way: a new agent image.
export DISABLE_AUTOUPDATER=1
# ask_human blocks for hours BY DESIGN; claude's MCP client must not give
# up first. 24h in milliseconds.
export MCP_TOOL_TIMEOUT=86400000
export MCP_TIMEOUT=120000
mkdir -p "$WORKSPACE/.tiny" "$CLAUDE_CONFIG_DIR"

# Fail loud and early where the contract is broken — a wedged pod with no
# message is the one outcome worse than failure.
die() {
  echo "tiny: $1" >&2
  # The termination log is how the reason travels to Session status and the
  # fleet screen — best effort, some runtimes mount it read-only.
  echo "tiny: $1" > /dev/termination-log 2>/dev/null || true
  exit 1
}
# A command session runs its args ONCE — no model, no tmux, no resume. The
# exit code lands in the workspace so a restarted container (a Deployment
# restarts it, always) never runs the command a second time; the pod then
# idles so its logs stay readable until the owner deletes the session.
# Before running, the workspace gets its code: a folder shipped by
# `tiny run --dir` (waited for), or a clone of TINY_REPO. The command runs
# in /workspace/repo when there is one.
if [ "$AGENT" = "command" ]; then
  [ "$#" -gt 0 ] || die "a command session needs a command."
  DONE="$WORKSPACE/.tiny/command-done"
  if [ ! -f "$DONE" ]; then
    if [ "${TINY_HANDOFF:-}" = "true" ]; then
      waited=0
      while [ ! -f "$WORKSPACE/.tiny/handoff-complete" ]; do
        sleep 1
        waited=$((waited+1))
        [ "$waited" -lt 600 ] || die "the folder to run in never arrived after 10 minutes — delete this session and rerun tiny run"
      done
    fi
    if [ -n "${TINY_REPO:-}" ] && [ ! -d "$WORKSPACE/repo" ]; then
      command -v git >/dev/null 2>&1 || die "--repo needs git in the image; pick an image with git, or ship the folder with --dir."
      echo "tiny: cloning $TINY_REPO" >&2
      if ! git clone --quiet --depth 1 "$TINY_REPO" "$WORKSPACE/repo"; then
        # Recorded like a failed command, so the run ends instead of
        # restarting into the same failure.
        echo "tiny: clone failed — nothing was run" >&2
        echo 128 > "$DONE"
        exec sleep infinity
      fi
    fi
    cd "$WORKSPACE/repo" 2>/dev/null || cd "$WORKSPACE"
    "$@"
    echo "$?" > "$DONE"
  fi
  exec sleep infinity
fi
if [ "$AGENT" = "codex" ]; then
  # codex is a static musl binary — it runs in any linux image.
  if ! "$TINY_HOME/bin/codex" --version >/dev/null 2>&1; then
    die "codex cannot run in this image — the payload may be damaged."
  fi
elif [ "$AGENT" = "gemini" ]; then
  # gemini is a Node program; node/ travels in the payload for gemini
  # helpers only. Node needs glibc and libstdc++, which apt/dnf images have.
  if ! "$TINY_HOME/bin/gemini" --version >/dev/null 2>&1; then
    die "gemini cannot run in this image — Node needs glibc and libstdc++ (debian, ubuntu and fedora images have them; alpine does not)."
  fi
elif ! "$TINY_HOME/bin/claude" --version >/dev/null 2>&1; then
  die "claude cannot run in this image — it needs glibc (alpine/musl images will not work). Use a glibc-based image (debian, ubuntu, fedora slim variants)."
fi
if ! command -v git >/dev/null 2>&1; then
  die "this image has no git — the agent needs it. Add git to the image or use the default one."
fi

# Seed claude's user config: onboarding done (no human at the theme picker),
# the workspace pre-trusted (no human at the trust dialog), and the tiny MCP
# server registered USER-SCOPE — this is the file MCP servers live in;
# settings.json below carries only hooks. Written only when absent so later
# runs keep whatever state claude accumulated.
if [ ! -f "$CLAUDE_CONFIG_DIR/.claude.json" ]; then
  cat > "$CLAUDE_CONFIG_DIR/.claude.json" <<'JSON'
{
  "hasCompletedOnboarding": true,
  "theme": "dark",
  "mcpServers": {
    "tiny": { "type": "http", "url": "http://127.0.0.1:8080/mcp" }
  },
  "projects": {
    "/workspace":      { "hasTrustDialogAccepted": true },
    "/workspace/repo": { "hasTrustDialogAccepted": true }
  }
}
JSON
fi

# --- api key approval ---
# Claude Code started interactively with ANTHROPIC_API_KEY set first asks
# "Do you want to use this API key?" and waits for an answer, which nobody
# gives in a session: the pod idles until it times out. Its answer lives in
# .claude.json as the key's last 20 characters in
# customApiKeyResponses.approved, so put them there first. A subscription
# token is never asked about.
approve_api_key() {
  f="$1"
  { [ -n "${ANTHROPIC_API_KEY:-}" ] && [ -f "$f" ]; } || return 0
  k="$ANTHROPIC_API_KEY"
  while [ "${#k}" -gt 20 ]; do k="${k#?}"; done
  # Only key characters go into the JSON.
  case "$k" in *[!A-Za-z0-9_-]*) return 0 ;; esac
  grep -q "\"$k\"" "$f" && return 0
  # JSON strings hold no raw newline, so the file joins onto one line
  # safely; claude rewrites it in its own layout anyway.
  if grep -q '"customApiKeyResponses"' "$f"; then
    tr -d '\n' < "$f" | sed -e "s/\"approved\"[[:space:]]*:[[:space:]]*\[[[:space:]]*\]/\"approved\": [\"$k\"]/" -e t \
      -e "s/\"approved\"[[:space:]]*:[[:space:]]*\[/\"approved\": [\"$k\", /" > "$f.tmp"
  else
    tr -d '\n' < "$f" | sed -e "s/{/{\"customApiKeyResponses\": {\"approved\": [\"$k\"], \"rejected\": []}, /" > "$f.tmp"
  fi
  mv "$f.tmp" "$f"
}
# --- end api key approval ---
approve_api_key "$CLAUDE_CONFIG_DIR/.claude.json"

# The attention hooks — the safety net when the model asks in the shell
# instead of calling ask_human. StopFailure is a turn that ended on an API
# error: without it the helper sat on "Working" forever. UserPromptSubmit
# marks the turn busy again; PreToolUse catches turns that start without a
# prompt (a background task finishing). Together they give status.turn. Written every start so an image upgrade can
# evolve the wiring; user settings merge over.
cat > "$CLAUDE_CONFIG_DIR/settings.json" <<'JSON'
{
  "skipDangerousModePermissionPrompt": true,
  "autoUpdates": false,
  "statusLine": { "type": "command", "command": "TINY_NOTIFY_PLACEHOLDER --statusline" },
  "permissions": {
    "allow": ["mcp__tiny__ask_human", "mcp__tiny__await_answer", "mcp__tiny__set_title", "mcp__tiny__show_user", "mcp__tiny__session_list", "mcp__tiny__session_create", "mcp__tiny__expose_port", "mcp__tiny__enable_store"]
  },
  "hooks": {
    "Notification": [
      { "hooks": [ { "type": "command",
          "command": "TINY_NOTIFY_PLACEHOLDER 'The agent is waiting for your input.'" } ] }
    ],
    "Stop": [
      { "hooks": [ { "type": "command",
          "command": "TINY_NOTIFY_PLACEHOLDER --stop" } ] }
    ],
    "StopFailure": [
      { "hooks": [ { "type": "command",
          "command": "TINY_NOTIFY_PLACEHOLDER --stop" } ] }
    ],
    "UserPromptSubmit": [
      { "hooks": [ { "type": "command",
          "command": "TINY_NOTIFY_PLACEHOLDER --busy" } ] }
    ],
    "PreToolUse": [
      { "hooks": [ { "type": "command",
          "command": "TINY_NOTIFY_PLACEHOLDER --working" } ] }
    ]
  }
}
JSON
# The hook path is only known at runtime (payload may live at /tiny or
# /opt/tiny) — patch it in.
sed -i "s|TINY_NOTIFY_PLACEHOLDER|$TINY_HOME/bin/tiny-notify|g" "$CLAUDE_CONFIG_DIR/settings.json"

# Codex keeps its world under CODEX_HOME on the workspace: config, auth,
# and the session rollouts that make resume-after-restart work.
if [ "$AGENT" = "codex" ]; then
  export CODEX_HOME="$WORKSPACE/.codex"
  mkdir -p "$CODEX_HOME"
  # Auth rides the agent-env secret: OPENAI_API_KEY is already in the
  # environment; a ChatGPT login arrives as the full auth.json. Written
  # only when absent — codex refreshes tokens in place and the workspace
  # copy is the live one.
  if [ -n "${TINY_CODEX_AUTH_JSON:-}" ] && [ ! -f "$CODEX_HOME/auth.json" ]; then
    printf '%s' "$TINY_CODEX_AUTH_JSON" > "$CODEX_HOME/auth.json"
    chmod 600 "$CODEX_HOME/auth.json"
  fi
  # A pod that died mid-thought leaves its rollout's writer lock behind on
  # the volume, and resume then fails with "already has an active writer".
  # One pod per session by design (Recreate strategy): any lock found at
  # start is stale by definition.
  rm -f "$CODEX_HOME"/thread-writer-locks/*.lock 2>/dev/null || true
  if [ ! -f "$CODEX_HOME/config.toml" ]; then
    cat > "$CODEX_HOME/config.toml" <<'TOML'
# The pod is the sandbox: kubernetes provides isolation, the tiny gate
# provides human approval. Codex's own sandbox (landlock) does not work
# in most container runtimes anyway.
approval_policy = "never"
sandbox_mode = "danger-full-access"

# ask_human blocks for hours BY DESIGN; codex's MCP client must not give
# up first.
[mcp_servers.tiny]
url = "http://127.0.0.1:8080/mcp"
tool_timeout_sec = 86400
startup_timeout_sec = 120

[projects."/workspace"]
trust_level = "trusted"

[projects."/workspace/repo"]
trust_level = "trusted"
TOML
  fi
fi

# Gemini keeps its world in ~/.gemini (HOME is the workspace): settings,
# a Google login, and the chats that make --resume work after a restart.
if [ "$AGENT" = "gemini" ]; then
  mkdir -p "$HOME/.gemini"
  # No keychain in a pod: tokens live in files under ~/.gemini.
  export GEMINI_FORCE_FILE_STORAGE=true
  # A Google login arrives as the oauth_creds.json `gemini` saved on the
  # person's computer. Written only when absent: gemini refreshes it in
  # place, so the workspace copy is the live one.
  if [ -n "${TINY_GEMINI_OAUTH_JSON:-}" ] && [ ! -f "$HOME/.gemini/oauth_creds.json" ]; then
    printf '%s' "$TINY_GEMINI_OAUTH_JSON" > "$HOME/.gemini/oauth_creds.json"
    chmod 600 "$HOME/.gemini/oauth_creds.json"
  fi
  if [ -f "$HOME/.gemini/oauth_creds.json" ]; then
    GEMINI_AUTH=oauth-personal
  else
    GEMINI_AUTH=gemini-api-key
  fi
  export GEMINI_DEFAULT_AUTH_TYPE="$GEMINI_AUTH"
  # Written every start, like claude's settings.json, so an image upgrade
  # can evolve the wiring. Its own ask_user tool is off: questions go
  # through ask_human, which the operator sees; nobody watches this
  # terminal. Folder trust is off because the pod is the boundary.
  # TINY_GEMINI_MCP is the controller's extra servers, already JSON with a
  # leading comma (or empty).
  cat > "$HOME/.gemini/settings.json" <<JSON
{
  "general": { "enableAutoUpdate": false, "enableAutoUpdateNotification": false },
  "privacy": { "usageStatisticsEnabled": false },
  "security": {
    "auth": { "selectedType": "$GEMINI_AUTH" },
    "folderTrust": { "enabled": false }
  },
  "tools": { "exclude": ["ask_user"] },
  "mcpServers": {
    "tiny": { "type": "http", "url": "http://127.0.0.1:8080/mcp", "timeout": 86400000, "trust": true }${TINY_GEMINI_MCP:-}
  },
  "hooks": {
    "Notification": [
      { "hooks": [ { "type": "command",
          "command": "$TINY_HOME/bin/tiny-notify --gemini" } ] }
    ],
    "AfterAgent": [
      { "hooks": [ { "type": "command",
          "command": "$TINY_HOME/bin/tiny-notify --stop" } ] }
    ]
  }
}
JSON
fi

# Repo deploy key, when the cluster has one: kubernetes mounts secrets
# group-readable and ssh refuses keys like that, so copy with owner-only
# permissions into the HOME ssh looks at.
if [ -s /tiny-keys/id_ed25519 ]; then
  mkdir -p "$HOME/.ssh"
  cp /tiny-keys/id_ed25519 "$HOME/.ssh/id_ed25519"
  chmod 600 "$HOME/.ssh/id_ed25519"
  [ -s /tiny-keys/known_hosts ] && cp /tiny-keys/known_hosts "$HOME/.ssh/known_hosts"
  export GIT_SSH_COMMAND="ssh -i $HOME/.ssh/id_ed25519 -o UserKnownHostsFile=$HOME/.ssh/known_hosts -o IdentitiesOnly=yes"
  echo "tiny: repo deploy key installed"
fi

# The artifact store, when the namespace runs one: preconfigure mc so
# `mc cp file store/bucket/` just works.
if [ -n "${MINIO_ROOT_USER:-}" ] && [ -n "${TINY_STORE_ENDPOINT:-}" ]; then
  export MC_CONFIG_DIR="$WORKSPACE/.tiny/mc"
  "$TINY_HOME/bin/mc" --config-dir "$MC_CONFIG_DIR" alias set store \
    "$TINY_STORE_ENDPOINT" "$MINIO_ROOT_USER" "$MINIO_ROOT_PASSWORD" >/dev/null 2>&1 \
    && echo "tiny: artifact store wired (mc alias: store)"
fi

# --- house rules ---
# House rules travel as CLAUDE.md, and as AGENTS.md and GEMINI.md for the
# other agents. Tiny's part sits between two marker lines and is rewritten
# on every start, so a session made by an older release follows today's
# rules; whatever the user writes outside the markers stays.
TINY_RULES_BEGIN='<!-- tiny: the house rules below are rewritten on every start; add your own outside this block -->'
TINY_RULES_END='<!-- tiny: end of house rules -->'
house_rules() {
  cat <<'MD'
# You are a tiny session

You run as a Kubernetes pod with a persistent workspace; your operator
watches a fleet screen, not this terminal.

- Call `set_title` now, and again whenever the nature of your work changes —
  a short present-tense line ("migrating auth tests"). It is how the
  operator tells sessions apart.
- To show the operator something (a screenshot of what you built, a
  chart, a report), save it under /workspace and call `show_user` with
  its path and a one-line caption. It appears in their conversation with
  you; images show inline.
- Before anything hard to undo, or when genuinely stuck, call `ask_human`
  and wait. The operator answers from their screen — it may take a while;
  that is normal, do not give up or invent an answer.
- `ask_human` and `session_create` BLOCK until the operator answers, and
  may be backgrounded after a timeout while they wait. A pending or
  backgrounded call is the operator not having answered YET — it is not a
  transport failure, an infra problem, or a reason to retry. Do not spin,
  do not re-issue the call, do not narrate it as broken. Either wait, or
  carry on with what you can do without it.
- Do not spawn a session just to build or test a small change. If you can
  reason about a few files yourself, do so and move on; a spawn costs the
  operator an approval. Spawning is for a toolchain this image genuinely
  lacks or for real parallel work, not for a quick check.
- Your pod may be replaced at any time; the workspace and transcript
  survive. Keep state in files, commit early.
- Need to BUILD a container image? Spawn a builder with `session_create`
  using image `quay.io/buildah/stable` AND `user: "1000"` — buildah's
  rootless machinery is wired to its build user; without the uid the
  build fails on missing subuid entries. When the `TINY_REGISTRY` env var is set, the namespace runs
  its own registry: push there (`buildah push --tls-verify=false <img>
  ${TINY_REGISTRY}/team/<name>:<tag>`) and spawn sessions from that
  reference — build, push, run, all inside the namespace.
- No `store` alias in `mc`? Call the `enable_store` tool — it provisions
  the namespace artifact store (through the approval gate) and returns
  the command that wires you up.
- If `mc` reports an alias named `store`, the namespace has a shared
  artifact store: hand files to other sessions with
  `mc cp <file> store/artifacts/` and `mc cp store/artifacts/<file> .`
  (create buckets with `mc mb store/<bucket>` as needed).
- When a task needs a toolchain this image lacks, do not improvise an
  install — spawn a specialist with `session_create`, passing the right
  `image` (and `cpu`/`memory` for heavy builds). Images must be
  glibc-based with git and /bin/sh — debian/ubuntu-family tags work,
  alpine/musl ones do not. The operator approves each spawn. Watch your
  children with `session_list`; they report through their titles.
- FINISH through the outbox. When your change is committed on a branch,
  your job is done the moment the bundle is written — run
  `git bundle create /workspace/outbox/<branch-with-slashes-as-dashes>.bundle main..<branch>`
  and stop. Do not wait for a PR to appear, do not verify the push, do
  not open more work. A courier outside the cluster turns the bundle
  into a pull request: either a scheduled job, or the person you work
  for, with one click (Changes tab, Open pull request) in the Tiny
  Systems app. You can't tell which, so when you report, say the branch
  is waiting in the outbox to go to GitHub; never claim it was pushed
  or that a pull request will open by itself. Committing without
  bundling leaves the work stranded in the pod.
MD
}

# refresh_rules FILE puts today's house rules into FILE.
refresh_rules() {
  f=$1
  blk="$f.tiny-rules"
  tmp="$f.tiny-new"
  { printf '%s\n' "$TINY_RULES_BEGIN"; house_rules; printf '%s\n' "$TINY_RULES_END"; } > "$blk"
  if [ ! -f "$f" ]; then
    mv "$blk" "$f"
    return
  fi
  if grep -qxF "$TINY_RULES_BEGIN" "$f" && grep -qxF "$TINY_RULES_END" "$f"; then
    awk -v b="$TINY_RULES_BEGIN" -v e="$TINY_RULES_END" -v blk="$blk" '
      $0 == b { while ((getline l < blk) > 0) print l; skip = 1; next }
      skip && $0 == e { skip = 0; next }
      !skip { print }' "$f" > "$tmp"
  elif [ "$(head -n 1 "$f")" = "# You are a tiny session" ]; then
    # Written by a release before the markers: tiny's text runs to its
    # last line, and anything after that is the user's.
    last=$(grep -n -e 'stranded in the pod\.$' -e 'they report through their titles\.$' "$f" | tail -n 1 | cut -d: -f1)
    if [ -z "$last" ]; then
      rm -f "$blk"
      return
    fi
    { cat "$blk"; tail -n +"$((last + 1))" "$f"; } > "$tmp"
  else
    # The user's own file, not one tiny wrote: leave it be.
    rm -f "$blk"
    return
  fi
  cat "$tmp" > "$f"
  rm -f "$tmp" "$blk"
}
# --- end house rules ---

# Codex reads AGENTS.md and gemini GEMINI.md where claude reads CLAUDE.md:
# same rules under every name, so any agent stays covered.
for rules_file in CLAUDE.md AGENTS.md GEMINI.md; do
  refresh_rules "$WORKSPACE/$rules_file" || true
done

# Handoff: the CLI ships a laptop session's workspace and transcript AFTER
# the pod starts. The agent must not start first — it would mint a fresh
# transcript and --continue would resume the wrong life.
if [ "${TINY_HANDOFF:-}" = "true" ] && [ ! -f "$MARKER" ]; then
  echo "tiny: handoff — waiting for the workspace and transcript from the laptop"
  waited=0
  while [ ! -f "$WORKSPACE/.tiny/handoff-complete" ]; do
    sleep 2
    waited=$((waited+2))
    if [ "$waited" -ge 600 ]; then
      die "handoff never arrived after 10 minutes — delete this session and rerun tiny handoff"
    fi
  done
  date -u +%FT%TZ > "$MARKER"
  echo "tiny: handoff received — resuming the laptop transcript"
fi

# First run: bring the repo in, if there is one.
if [ ! -f "$MARKER" ] && [ -n "${TINY_REPO:-}" ]; then
  echo "tiny: cloning $TINY_REPO"
  git clone --depth 1 "$TINY_REPO" "$WORKSPACE/repo" || echo "tiny: clone failed — starting on an empty workspace"
fi
cd "$WORKSPACE/repo" 2>/dev/null || cd "$WORKSPACE"

# --- headless run ---
# A headless session (spec.headless, claude only) runs the task as ONE turn
# of `claude -p` and ends when the turn does: nothing to attach to, nothing
# to type into. Anthropic bills -p as Agent SDK use, which a Claude plan's
# monthly API credit covers where an interactive session is refused.
# The exit code is kept in the workspace, so a pod replaced after the turn
# ended reports it again instead of running (and billing) the turn twice. A
# pod replaced mid-turn continues the conversation.
# $1 is the script to write, $2 "fresh" or "resume".
write_headless_run() {
  if [ "$2" = "resume" ]; then
    cat > "$1" <<'RUNEOF'
#!/bin/sh
STATE="${TINY_STATE:-/workspace/.tiny}"
if [ -f "$STATE/headless-done" ]; then
  code=$(cat "$STATE/headless-done")
else
  # --mcp-config is variadic: keep a flag after it so the prompt is not eaten.
  claude -p ${TINY_MODEL:+--model "$TINY_MODEL"} --continue ${TINY_MCP_CONFIG:+--mcp-config "$TINY_MCP_CONFIG"} --permission-mode bypassPermissions \
    "The infrastructure restarted your session. Pick up your task where the transcript leaves off; if it was already complete, say so and stop."
  code=$?
  echo "$code" > "$STATE/headless-done"
fi
tiny-notify --exited "$code" 2>/dev/null || true
echo
echo "tiny: agent exited — session stays for inspection"
while :; do sleep 3600; done
RUNEOF
  else
    cat > "$1" <<'RUNEOF'
#!/bin/sh
STATE="${TINY_STATE:-/workspace/.tiny}"
# --mcp-config is variadic: keep a flag after it so the prompt is not eaten.
claude -p ${TINY_MODEL:+--model "$TINY_MODEL"} ${TINY_MCP_CONFIG:+--mcp-config "$TINY_MCP_CONFIG"} --permission-mode bypassPermissions "${TINY_TASK:-No task was given. Say so and stop.}"
code=$?
echo "$code" > "$STATE/headless-done"
tiny-notify --exited "$code" 2>/dev/null || true
echo
echo "tiny: agent exited — session stays for inspection"
while :; do sleep 3600; done
RUNEOF
  fi
}
# --- end headless run ---
HEADLESS=""
[ "$AGENT" = "claude" ] && [ "${TINY_HEADLESS:-}" = "true" ] && HEADLESS=1

# The agent runs inside tmux so a human can attach mid-thought and detach
# without stopping anything. tmux execs its argument directly (no shell), so
# the command lives in a script — one argument, shell semantics preserved.
RUN="$WORKSPACE/.tiny/run.sh"
if [ -f "$MARKER" ]; then
  echo "tiny: workspace has history — resuming"
  RESUMING=1
  if [ -n "$HEADLESS" ]; then
    write_headless_run "$RUN" resume
  elif [ "$AGENT" = "gemini" ]; then
    cat > "$RUN" <<'RUNEOF'
#!/bin/sh
# --resume latest reopens the newest chat for this folder; -i hands it the
# nudge and stays interactive. --yolo because the pod is the sandbox and
# the tiny gate is the approval. The nudge-pending rule is claude's: a
# nudge whose turn never ran must not stack another on top.
if [ -f /workspace/.tiny/nudge-pending ]; then
  gemini --yolo --resume latest ${TINY_MODEL:+-m "$TINY_MODEL"}
else
  touch /workspace/.tiny/nudge-pending
  gemini --yolo --resume latest ${TINY_MODEL:+-m "$TINY_MODEL"} \
    -i "The infrastructure restarted your session. Pick up your task where the conversation leaves off; if it was already complete, say so and stop."
fi
code=$?
tiny-notify --exited "$code" 2>/dev/null || true
echo
echo "tiny: agent exited — session stays for inspection"
while :; do sleep 3600; done
RUNEOF
  elif [ "$AGENT" = "codex" ]; then
    cat > "$RUN" <<'RUNEOF'
#!/bin/sh
# resume --last reopens the newest rollout and then WAITS for input; the
# entrypoint nudges through tmux once the TUI is up. Approvals and sandbox
# are settled in config.toml, model rides TINY_MODEL.
# TINY_CODEX_MCP_ARGS is left unquoted on purpose: the controller guarantees
# no whitespace or quotes inside it, so word-splitting is safe. Globbing is
# off around it because the args contain [ ] and a file in the cwd could match.
set -f
codex resume --last ${TINY_MODEL:+-c model="$TINY_MODEL"} $TINY_CODEX_MCP_ARGS
code=$?
set +f
tiny-notify --exited "$code" 2>/dev/null || true
echo
echo "tiny: agent exited — session stays for inspection"
while :; do sleep 3600; done
RUNEOF
  else
    cat > "$RUN" <<'RUNEOF'
#!/bin/sh
# --mcp-config is variadic: keep a flag after it so the prompt is not eaten.
# --continue alone reopens the transcript and then WAITS for input — a
# restarted pod would sit idle forever. The nudge turns resumption back into
# motion. But a nudge whose turn never RAN (usage-limit park, rapid pod
# cycles) must not stack another on top: the pending marker survives on the
# workspace and is cleared by the Stop hook when a turn truly completes.
if [ -f /workspace/.tiny/nudge-pending ]; then
  claude ${TINY_MODEL:+--model "$TINY_MODEL"} --continue ${TINY_MCP_CONFIG:+--mcp-config "$TINY_MCP_CONFIG"} --permission-mode bypassPermissions
else
  touch /workspace/.tiny/nudge-pending
  claude ${TINY_MODEL:+--model "$TINY_MODEL"} --continue ${TINY_MCP_CONFIG:+--mcp-config "$TINY_MCP_CONFIG"} --permission-mode bypassPermissions \
    "The infrastructure restarted your session. Pick up your task where the transcript leaves off; if it was already complete, say so and stop."
fi
code=$?
tiny-notify --exited "$code" 2>/dev/null || true
echo
echo "tiny: agent exited — session stays for inspection"
while :; do sleep 3600; done
RUNEOF
  fi
else
  date -u +%FT%TZ > "$MARKER"
  echo "tiny: fresh session — starting task"
  if [ -n "$HEADLESS" ]; then
    write_headless_run "$RUN" fresh
  elif [ "$AGENT" = "gemini" ]; then
    cat > "$RUN" <<'RUNEOF'
#!/bin/sh
# -i runs the task as the first prompt and stays interactive.
gemini --yolo ${TINY_MODEL:+-m "$TINY_MODEL"} -i "${TINY_TASK:-No task was given. Call set_title with 'waiting for instructions' now, then wait for the human here. Output no greeting - just wait.}"
code=$?
tiny-notify --exited "$code" 2>/dev/null || true
echo
echo "tiny: agent exited — session stays for inspection"
while :; do sleep 3600; done
RUNEOF
  elif [ "$AGENT" = "codex" ]; then
    cat > "$RUN" <<'RUNEOF'
#!/bin/sh
# Unquoted TINY_CODEX_MCP_ARGS is safe (no whitespace or quotes inside); globbing
# is off because the args contain [ ] and a file in the cwd could match.
set -f
codex ${TINY_MODEL:+-m "$TINY_MODEL"} $TINY_CODEX_MCP_ARGS "${TINY_TASK:-No task was given. Call set_title with 'waiting for instructions' now, then wait for the human here. Output no greeting - just wait.}"
code=$?
set +f
tiny-notify --exited "$code" 2>/dev/null || true
echo
echo "tiny: agent exited — session stays for inspection"
while :; do sleep 3600; done
RUNEOF
  else
    cat > "$RUN" <<'RUNEOF'
#!/bin/sh
# --mcp-config is variadic: keep a flag after it so the prompt is not eaten.
claude ${TINY_MODEL:+--model "$TINY_MODEL"} ${TINY_MCP_CONFIG:+--mcp-config "$TINY_MCP_CONFIG"} --permission-mode bypassPermissions "${TINY_TASK:-No task was given. Call set_title with 'waiting for instructions' now, then wait for the human here. Output no greeting - just wait.}"
code=$?
tiny-notify --exited "$code" 2>/dev/null || true
echo
echo "tiny: agent exited — session stays for inspection"
while :; do sleep 3600; done
RUNEOF
  fi
fi
chmod +x "$RUN"

# tmux tuned for a modern terminal: 256-color base everyone's terminfo has,
# truecolor override, mouse scroll, no status bar (claude has its own), and
# room to scroll back through a long night.
cat > "$WORKSPACE/.tiny/tmux.conf" <<'TMUXEOF'
set -g default-terminal "screen-256color"
set -ga terminal-overrides ",*:Tc"
# Mouse mode is OFF on purpose: claude v2 handles mouse selection itself,
# and a second interceptor in the middle produced fighting modes and
# accidental copy-mode freezes ("the UI broke"). With tmux hands-off,
# claude talks to the terminal like it does locally. set-clipboard still
# lets claude's copies reach the system clipboard (OSC52), and ctrl-q [
# remains for deliberate scrollback.
set -g set-clipboard on
set -g history-limit 50000
set -g focus-events on
setw -g aggressive-resize on
# ctrl-q is tiny's prefix: one-handed on every keyboard, no readline
# conflicts (ctrl-a is line-start inside claude's input). ctrl-b stays as
# a second prefix for tmux muscle memory.
set -g prefix C-q
set -g prefix2 C-b
# Hold ctrl, tap the prefix twice: toggle claude <-> shell.
bind C-q last-window
bind C-b last-window
# One quiet line: the keys nobody should have to memorize, and a PREFIX
# lamp so pressing ctrl-b visibly arms the chord.
set -g status on
set -g status-position bottom
set -g status-style "bg=#20281f,fg=colour108"
set -g status-left "#[bg=colour22,fg=colour84,bold] ◇ tiny #[default]  "
set -g status-left-length 12
set -g status-interval 15
set -g status-right "#{?client_prefix,#[bg=colour179#,fg=colour232] PREFIX #[default] ,}#[fg=colour84]#(cat /workspace/.tiny/usage.txt 2>/dev/null)#[fg=colour108] · TINY_BUILD_PLACEHOLDER · #{?#{e|>:#{session_windows},1},win #I/#{session_windows} · ctrl-q ctrl-q switch · ,}ctrl-q d detach · ctrl-q c shell  "
set -g status-right-length 110
set -g status-right-length 80
set -g window-status-format ""
set -g window-status-current-format ""
TMUXEOF
sed -i "s|TINY_BUILD_PLACEHOLDER|${TINY_AGENT_BUILD:-dev}|" "$WORKSPACE/.tiny/tmux.conf"

# Detached: a pod has no TTY. A human attaches later with
#   kubectl exec -it <pod> -c agent -- tmux -u attach -t main
tmux -f "$WORKSPACE/.tiny/tmux.conf" new-session -d -s main "$RUN" || { echo "tiny: tmux failed to start"; exit 1; }

# Codex's resume waits silently for input; type the nudge once the TUI is
# up. (Claude's branch nudges itself via --continue's prompt argument.)
if [ "$AGENT" = "codex" ] && [ "${RESUMING:-}" = "1" ]; then
  ( sleep 12
    tmux send-keys -t main -l -- "The infrastructure restarted your session. Pick up your task where the transcript leaves off; if it was already complete, say so and stop."
    tmux send-keys -t main Enter
    # The TUI may still be replaying the transcript when the first Enter
    # lands and the text stays in the composer; a second Enter after it
    # settles submits it. Harmless when the first one already did.
    sleep 6
    tmux send-keys -t main Enter ) &
fi

# Self-reported usage + the one state only the pane knows: the usage-limit
# banner ("continuing automatically at ..."). Reported on transitions so
# the fleet screen can show a paused session as paused.
( LIMIT_LAST=""
  while :; do
    "$TINY_HOME/bin/tiny-notify" --usage 2>/dev/null
    # Codex logs its plan limits; Claude's arrive through its status line.
    [ "$AGENT" = "codex" ] && "$TINY_HOME/bin/tiny-notify" --plan 2>/dev/null
    # Claude, codex and gemini word their limit banners differently.
    LIMIT_NOW=$(tmux capture-pane -t main -p 2>/dev/null | grep -io "usage limit reached.*\|hit your usage limit.*\|exhausted your [a-z ]*quota.*" | tail -1)
    if [ "$LIMIT_NOW" != "$LIMIT_LAST" ]; then
      "$TINY_HOME/bin/tiny-notify" --limit "$LIMIT_NOW" 2>/dev/null && LIMIT_LAST="$LIMIT_NOW"
    fi
    sleep 30
  done ) &

# The mailbox: undelivered spec.inbox messages land in the prompt within
# seconds; a replacement pod replays whatever never landed.
( while :; do "$TINY_HOME/bin/tiny-notify" --inbox >>/workspace/.tiny/notify.log 2>&1; sleep 5; done ) &

# PID 1 lives as long as the tmux session does.
while tmux has-session -t main 2>/dev/null; do sleep 5; done
