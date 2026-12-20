# Greenhouse roles, stage 1 (roles in the greenhouse) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A greenhouse knows its owner, can hand out a member key that cannot change any greenhouse setting or anyone else's helper (enforced by the API server, whatever tool holds the key), and no helper can read other owners' sessions or forge cards; today's key keeps full power with no action.

**Architecture:** Members are per-person ServiceAccounts `tiny-member-<name>` bound to a namespaced Role `tiny-member` that grants work objects and reads only. ValidatingAdmissionPolicies (no webhook: the greenhouse runs no manager) narrow what RBAC can't say: own-only changes, owner fixed by the greenhouse, locked Session fields, member workloads without secrets or privileges. Ownership of pods, Deployments and workspaces is checked by name against every Session, using Sessions as policy params (a policy with params evaluates once per param and all must pass). Helpers lose the token in the agent container: the `tiny-mcp` sidecar alone holds it, relays the agent's five API calls, filters reads to the session's own owner, and every card it creates is addressed to that owner (also enforced by a policy). The owner is the identity that runs `tiny init`, recorded in `tiny-settings`; policies match member identities only, so every other identity (the owner, runners, controllers) is untouched.

**Tech Stack:** Go 1.26, controller-runtime (fake client for unit tests, envtest 1.36 with RBAC and VAP for policy tests), ValidatingAdmissionPolicy v1 with CEL (optionals, `url()`, `strings`), cobra CLI, Wails app (last task only).

**Spec:** `tiny-systems-app/docs/superpowers/specs/2026-12-20-greenhouse-roles-design.md` (stage 1 only), with `tiny/docs/superpowers/specs/2026-12-16-requests-design.md` § "How hard invisible is" (helper rules).

## Global Constraints

- Stage 1 only: no Invite flow, no People tab, no can-I cache, no app UI changes, no "Ask the owner" card (stages 2 and 3).
- Owner's rule, verbatim: "all greenhouse global settings should be not allowed for members."
- Member key writes nothing in: the `tiny-settings` ConfigMap, egress / proxy objects (`tiny-egress*`, `tiny-session-egress`), Secrets (model accounts, gateway, stored keys, repo keys), the runtime (CRDs, policies, Roles), anything outside the namespace.
- Own-only: update/delete of a Session, its status, Deployment, pods, workspace, files/shell/attach (exec, attach, port-forward) only when `spec.owner` is the caller, for members. Non-member identities are never matched by a member policy.
- Owner of a helper: set to the caller on create (members can't send another), immutable once set for everyone; `tiny init` gives every helper with no owner to the greenhouse owner. "First person to open collaboration claims it" goes.
- Member-locked Session fields: `unconfined`, `runtimeClassName` (must be the greenhouse default), `user`, and `mcpServers` whose URL host isn't already on the allow-list. Idle-sleep minutes and model stay hers.
- Member helpers hold no secrets: the model credential stays outside the agent container (gateway; federation also qualifies, see ruling). With neither, a member's New says exactly: "The owner needs to turn on the sign-in gateway before you can start helpers here."
- Existing greenhouses: today's key keeps working as Owner with no action beyond the update the app already runs (`tiny init` / Update runtime).
- No technical words in any text a person sees in the app (CLI help may name kubectl).
- Commits as `Tiny Systems <dev@tinysystems.io>` with the session's `Co-Authored-By` and `Claude-Session` lines; never stage `images/agent/Dockerfile` in `tiny` (someone's uncommitted change).
- Verify `tiny` with `GOTOOLCHAIN=go1.26.0 make test lint`; the app with `scripts/check.sh` ("all checks passed"). Single envtest runs: `KUBEBUILDER_ASSETS="$(bin/setup-envtest use 1.36 --bin-dir bin -p path)" GOTOOLCHAIN=go1.26.0 go test ./pkg/runtime -run <Name> -v`.
- README and website docs in the same round as user-facing changes. Tag/release only when the user says "release".

## Builder's choices (spec "Left to the builder")

- **Member key:** a ServiceAccount `tiny-member-<name>` per person, a RoleBinding to `tiny-member`, and a TokenRequest token (10 years) in a kubeconfig; taking it back deletes the ServiceAccount, which kills its bound tokens at once. Reason: per person and instantly revocable on any cluster (client certificates can't be revoked; k3s users need files on the host).
- **Admission:** ValidatingAdmissionPolicies in `config/install/install.yaml`, like `tiny-session-sleep`. Reason: they run inside the API server, so a manager-less greenhouse needs no pod to enforce them; Session params give the ownership lookup a webhook would.
- **Helper tokens:** no token in the agent container; the sidecar holds a projected token, relays `tiny-notify`'s calls, filters by owner; a policy pins a helper's cards to its owner. Reason: RBAC can't filter reads by owner, so any token in the agent container (shared or per-owner) could read everything.
- **"Can I" (stage 3, decided now so stage 1 doesn't block it):** SelfSubjectAccessReview per action group plus the client's own `spec.owner == me` check for own-only. Reason: no endpoint to run, and own-only is already known from the object.

## Rulings where the spec was silent or pulled two ways

- **Federation counts as "outside the agent container"** (spec names only the gateway): it stores no credential in the greenhouse at all.
- **Requests from a member still reach another person's helper**: appending to its inbox and waking it (replicas to 1, pod template unchanged) is allowed only while that helper is open for collaboration; everything else on it stays own-only. Otherwise the shipped requests feature would stop delivering for members.
- **Members are recognised by their key's name** (`tiny-member-*`), not by "not the recorded owner": every other identity (other admins, runner service accounts, Kubernetes controllers) keeps today's behaviour, so nobody can be locked out by the recorded owner being wrong.
- **No secrets at all in a member's helper** also means no repo deploy key and no artifact-store credentials there.
- **Old helpers are narrowed at their next wake, resume or restart**, not at update: the update must not restart live helpers.
- `SetCollaboration` keeps refusing people who don't own the helper (a request card belongs to the helper's owner); only the claiming goes.

## Review Focus

- An owner's helper created before the update still has the shared token in its agent container. Expect it to come back narrowed the next time it wakes, resumes or restarts (no forced restart of live helpers at update). Pinned in Task 6 (`TestWakeNarrowsOldHelper`).
- The owner changes the sandbox default after a member's helpers exist. Expect her to still message, stop, wake and delete her old helpers (runtime class unchanged is allowed); only a new value other than the default is refused. Pinned in Task 3 and Task 5.
- Cards created before the update carry no `for` and anyone could answer them. Expect `tiny init` to address every unanswered card from a session to that session's owner. Pinned in Task 1.
- A member's approved request reply goes to the owner's helper. Expect delivery (inbox append plus wake) to work while that helper is open for collaboration and to be refused, with nothing else changed, once it is closed. Pinned in Task 3 and Task 5.
- The owner takes a key back while the member's app is open. Expect her next call to fail as unauthorized and her helpers to stay, owned by her. Pinned in Task 2.

---

### Task 1: The greenhouse records its owner

**Files:**
- Create: `internal/roles/roles.go`, `internal/roles/roles_test.go`
- Create: `internal/sessions/owner.go`, `internal/sessions/owner_test.go`
- Modify: `internal/settings/settings.go` (`KeyOwner`, `Settings.Owner`)
- Modify: `internal/sessions/store.go` (`Create` owner rules), `internal/sessions/requests.go` (`SetCollaboration` no longer claims)
- Modify: `pkg/runtime/runtime.go` (`Init`), `internal/cli/root.go` (`newInitCmd`), `internal/cli/sessions_cmd.go` (`ensureRuntime` after a first install)
- Test: `pkg/runtime/runtime_test.go` (extend `TestInitInstallsAFencedRuntime`)

**Interfaces:**
- Produces:
  - `package roles`: `const MemberPrefix = "tiny-member-"`; `const MemberRole = "tiny-member"`; `const MemberLabel = "tinysystems.io/member"`; `func MemberUsername(namespace, name string) string` (`system:serviceaccount:<ns>:tiny-member-<name>`); `func IsMember(username string) bool`; `func MemberName(username string) (string, bool)`; `func ValidMemberName(name string) error` (`^[a-z][a-z0-9-]{0,29}$`, message "a person's name here is lowercase letters, digits and dashes, at most 30").
  - `settings.KeyOwner = "owner"`; `Settings.Owner string` read by `settings.Load`.
  - `func (s *Store) GreenhouseOwner(ctx context.Context) (string, error)` — `tiny-settings` `owner`, "" when unrecorded.
  - `func (s *Store) EnsureOwner(ctx context.Context) (string, error)` — records `Me().Username` under `owner` when absent (never overwrites; refuses a member caller: "only the greenhouse's owner can update it"); sets `spec.owner` on every Session with none; sets `spec.for = [owner of its session]` on every unanswered Question whose `for` is empty and whose `spec.session.name` names an owned Session. Returns the recorded owner.
  - `Create` owner: `o.Owner` if set; else member caller → caller; else a non-member service account → `GreenhouseOwner`; else caller. (Replaces "a service account is no person".)
- Consumes: nothing new.

- [ ] **Step 1: Write the failing tests**
  - `roles_test.go`: `TestIsMember` — true for `system:serviceaccount:bp:tiny-member-yuliya`; false for `system:admin`, `system:serviceaccount:bp:tiny-session`, `system:serviceaccount:bp:tiny-memberx`, `tiny-member-yuliya`. `TestMemberNameRoundTrip`.
  - `owner_test.go` (fake client, `SetIdentity`): `TestEnsureOwnerRecordsCaller` (no `owner` key → `system:admin` written, other keys kept); `TestEnsureOwnerKeepsExisting` (`owner: maksym` stays when caller is `system:admin`); `TestEnsureOwnerAssignsUnowned` (two Sessions, one owned by `yuliya`, one unowned → unowned gets the greenhouse owner, `yuliya` kept); `TestEnsureOwnerAddressesOldCards` (unanswered Question of session `s-a` with no `for` → `for == ["system:admin"]`; an answered one untouched; one with `for` set untouched); `TestEnsureOwnerRefusesMember`.
  - `TestCreateOwnerRules` in `owner_test.go`: member caller → owner is the member; runner SA `system:serviceaccount:bp:tiny-runner` → greenhouse owner; `system:admin` → `system:admin`.
  - `TestSetCollaborationKeepsUnowned` replaces the claim case in `requests_test.go`: opening an unowned session leaves `spec.owner` empty.
  - Extend `TestInitInstallsAFencedRuntime`: after `Init`, `tiny-settings` `owner` equals the admin's SelfSubjectReview username; a Session created unowned before the second `Init` is owned after it.
- [ ] **Step 2: Run, expect FAIL** — `GOTOOLCHAIN=go1.26.0 go test ./internal/roles/ ./internal/sessions/ -run 'Member|Owner|Collaboration'` (undefined `roles`, `EnsureOwner`).
- [ ] **Step 3: Implement** the above. `Init` calls `store.EnsureOwner` after `EnsureNamespaceDefaults` and returns its error; `tiny init` prints `  ✓ owner: <name>` or `  ! owner not recorded: <err>`; `ensureRuntime` calls it only on the branch that just installed.
- [ ] **Step 4: Run, expect PASS**, then `GOTOOLCHAIN=go1.26.0 make test lint`.
- [ ] **Step 5: Commit** `roles: the greenhouse records its owner; unowned helpers and cards go to it`.

---

### Task 2: Member key and the member Role

**Files:**
- Modify: `config/install/install.yaml` (Role `tiny-member`, header comment)
- Create: `internal/sessions/members.go`, `internal/sessions/members_test.go`
- Create: `internal/cli/member.go`, `internal/cli/member_test.go`; Modify: `internal/cli/root.go` (register)
- Create: `pkg/runtime/greenhouse_test.go` (envtest fixture), `pkg/runtime/member_test.go` (the key-file acceptance test, grown by later tasks)

**Interfaces:**
- Consumes: `roles.*` (Task 1).
- Produces:
  - Role `tiny-member` (namespaced), exactly:
    - `agents.tinysystems.io`: `sessions` get list watch create update patch delete; `sessions/status` get update patch; `questions` get list watch create; `questions/status` get update patch; `requests` get list watch create update patch; `requests/status` get update patch; `channels` get list watch create update patch.
    - `""`: `pods` get list watch create delete; `pods/exec`, `pods/attach`, `pods/portforward` get create; `pods/log` get; `persistentvolumeclaims` get list watch create; `configmaps`, `services`, `events` get list watch.
    - `apps`: `deployments` get list watch create update patch delete; `deployments/scale` get update patch; `replicasets` get list watch.
    - Nothing else (no secrets, networkpolicies, rbac, jobs, statefulsets, daemonsets, cronjobs, ephemeral containers).
  - `type MemberKey struct { Name, Username string; Kubeconfig []byte; Expires time.Time }`
  - `func (s *Store) AddMember(ctx context.Context, name string) (MemberKey, error)` — ServiceAccount `tiny-member-<name>` (label `MemberLabel: <name>`), RoleBinding `tiny-member-<name>` → Role `tiny-member`, TokenRequest `expirationSeconds: 315360000` via `s.Kube.Client.SubResource("token").Create`; `Expires` from the returned status (the API server may cap it). Existing name → error "<name> already has a key; take it back first".
  - `func (s *Store) RemoveMember(ctx context.Context, name string) error` — deletes the RoleBinding and the ServiceAccount; NotFound on both → "no one named <name> here".
  - `func MemberKubeconfig(cfg *rest.Config, namespace, username, token string) ([]byte, error)` — one cluster (server and CA from `cfg`: `CAData`, else read `CAFile`), one user (token), one context `<namespace>-<name>` with `namespace`, current.
  - CLI: `tiny member add <name> [-o <file>]` (default `./<name>.kubeconfig`, written 0600, prints path and expiry and "kubectl with this file can't change settings or anyone else's helpers"); `tiny member rm <name>`.
  - Test fixture (`greenhouse_test.go`): `type greenhouse struct { cfg *rest.Config; admin client.Client; ns string }`; `func startGreenhouse(t *testing.T) *greenhouse` (envtest; `Init(ctx, cfg, "bp", Options{EgressProxy: true})`; ServiceAccount `default` in `bp`, since envtest runs no controller-manager; `tiny-settings` `modelGateway: oauth`); `func (g *greenhouse) memberKey(t *testing.T, name string) (path string, c client.Client, cs kubernetes.Interface)` (calls `AddMember` as admin, writes the file under `t.TempDir()`, loads it with `clientcmd.BuildConfigFromFlags("", path)`); `func eventually(t *testing.T, try func() error, want string)` (retries 30 s until the error contains `want`; policies load a moment after install).
  - `member_test.go`: `TestMemberKeyFile` table `[]struct{ name string; do func(context.Context, *memberRig) error; want string }` where `memberRig` holds the member's `client.Client`, `kubernetes.Interface`, `*sessions.Store`, and the admin's; each row must fail with `want` in the error. `TestOwnerKeyKeepsWorking` — the same rig's admin performs the allowed counterpart of every row and succeeds.

- [ ] **Step 1: Write the failing tests**
  - `members_test.go`: `TestMemberKubeconfig` — parses back with `clientcmd.Load`; server and CA equal `cfg`'s; token set; context namespace `bp`; `TestAddMemberRefusesBadName` (`Yuliya`, `a_b`, 31 chars).
  - `member_test.go` rows (RBAC part), each with `want` "forbidden": update `tiny-settings`; create ConfigMap `x`; update `tiny-egress-allow`; get Secret `tiny-agent-env`; list Secrets; create Secret; delete NetworkPolicy `tiny-session-egress`; create Role, RoleBinding, ServiceAccount; patch Namespace `bp`; list Sessions in namespace `other`; get CRD `sessions.agents.tinysystems.io`; delete VAP `tiny-session-sleep`; create Job; member `AddMember("x")`.
  - `TestMemberKeyIdentity`: the file's SelfSubjectReview username is `roles.MemberUsername("bp","yuliya")`.
  - `TestTakingBackAKey`: after `RemoveMember("yuliya")` the same file's `List(sessions)` returns Unauthorized; a Session she owned still exists with `spec.owner` unchanged.
  - `member_test.go` `TestOwnerKeyKeepsWorking` (RBAC part): admin updates `tiny-settings`, reads `tiny-agent-env`.
  - `TestMemberAddNeedsName` (CLI).
- [ ] **Step 2: Run, expect FAIL** — `KUBEBUILDER_ASSETS=... go test ./pkg/runtime -run 'TestMember|TestTakingBack|TestOwnerKey' -v` and `go test ./internal/sessions ./internal/cli -run Member`.
- [ ] **Step 3: Implement** the Role, `AddMember`/`RemoveMember`/`MemberKubeconfig`, the CLI and the fixture.
- [ ] **Step 4: Run, expect PASS**, then `make test lint`.
- [ ] **Step 5: Commit** `roles: member keys (tiny member add/rm) and the member Role`.

---

### Task 3: Session policies: own-only, owner fixed, locked fields

**Files:**
- Modify: `config/install/install.yaml` (policies and bindings below)
- Test: `pkg/runtime/member_test.go` (rows), `pkg/runtime/policyfields_test.go`

**Interfaces:**
- Consumes: Task 2 fixture and rig.
- Produces (every member policy has `matchConditions` `request.userInfo.username.startsWith('system:serviceaccount:' + request.namespace + ':tiny-member-')`, `failurePolicy: Fail`, binding `validationActions: ["Deny"]`):
  - `tiny-session-owner` (everyone; sessions UPDATE): `oldObject.spec.?owner.orValue('') == '' || object.spec.?owner.orValue('') == oldObject.spec.owner` — message "a helper's owner can't be changed".
  - `tiny-member-sessions` (member; no params):
    - sessions CREATE: `object.spec.?owner.orValue('') == request.userInfo.username` ("a helper you start is yours"); `!object.spec.?unconfined.orValue(false)`; `!has(object.spec.user)` ("only the owner can change this").
    - sessions UPDATE: `variables.mine || variables.collabInbox`; locked fields unchanged-or-allowed: unconfined unchanged or false, user unchanged.
    - sessions DELETE, sessions/status UPDATE: `oldObject.spec.?owner.orValue('') == request.userInfo.username` ("this is someone else's helper").
    - `variables.mine`: `oldObject.spec.?owner.orValue('') == request.userInfo.username`.
    - `variables.collabInbox`: `oldObject.spec.?collaboration.?open.orValue(false)` and every SessionSpec field except `inbox` equal as `object.spec.?<f> == oldObject.spec.?<f>` (task repo image agent command headless model workspaceSize resources user unconfined runtimeClassName idleSleepMinutes schedules mcpServers nodeSelector tolerations playbook owner collaboration), plus `metadata.?labels` and `metadata.?annotations` equal. (Requests delivery to an open helper.)
    - requests CREATE/UPDATE, requests/status UPDATE: `[object.spec.from.owner, object.spec.to.owner].exists(o, o == request.userInfo.username)` ("this request isn't yours").
  - `tiny-member-sandbox` (member; `paramKind: v1 ConfigMap`; binding `paramRef: {name: tiny-settings, parameterNotFoundAction: Deny}`): sessions CREATE: `object.spec.?runtimeClassName.orValue('') == params.data.?runtimeClass.orValue('')`; sessions UPDATE: that, or unchanged from `oldObject`. Message "only the owner can change this".
  - `tiny-member-mcp` (member; `paramKind: v1 ConfigMap`; `paramRef: {name: tiny-egress-allow, parameterNotFoundAction: Allow}`): sessions CREATE/UPDATE: on UPDATE unchanged `mcpServers` pass; otherwise every server with a `url` has `url(s.url).getHostname()` equal to a trimmed line of `params.data.hosts`, or ending with a line that starts with `.`; command servers pass. Message "that address isn't allowed in this greenhouse; only the owner can allow it".

- [ ] **Step 1: Write the failing tests** (`TestMemberKeyFile` rows; the admin first creates Session `owners` owned by the admin's username and Session `hers` owned by the member, both raw objects, `tiny-settings` `runtimeClass: gvisor`, allow-list holding `api.anthropic.com`):
  - update `owners` task → "someone else's helper"; delete `owners`; status update of `owners`; set `owners` owner to the member → "can't be changed"; append to `owners` inbox while closed → refused.
  - create Session with `owner` = admin → "is yours"; with `unconfined: true`; with `user: 1000`; with `runtimeClassName: ""` while default is `gvisor`; with MCP url `https://evil.example/mcp` → "isn't allowed".
  - update a Request between two other owners' sessions → "isn't yours".
  - Allowed (each must succeed in `TestMemberCanWorkOnHers`): create `hers2` with owner self, `runtimeClassName: gvisor`, MCP url `https://api.anthropic.com/mcp`; update `hers` task and `idleSleepMinutes`; status update of `hers`; delete `hers2`; with `owners` open for collaboration, append one inbox message to it (only `spec.inbox` changes) and succeed; after admin sets default to `""`, member updates `hers` (still `gvisor`) task and succeeds.
  - `TestOwnerKeyKeepsWorking`: admin updates `hers` task, deletes `hers`, sets unconfined on its own Session.
  - `policyfields_test.go` `TestCollabInboxRuleCoversEverySpecField`: reads the Session CRD's spec properties from `config/crd/bases/agents.tinysystems.io_sessions.yaml`; for each one except `inbox`, `install.yaml` contains `object.spec.?<f> == oldObject.spec.?<f>`.
- [ ] **Step 2: Run, expect FAIL** (`-run 'TestMemberKeyFile|TestMemberCanWork|TestOwnerKey|TestCollabInbox'`).
- [ ] **Step 3: Implement** the four policies and bindings. If a CEL optional comparison doesn't type-check on 1.36, use `has()` guards with the same meaning; keep each message as above.
- [ ] **Step 4: Run, expect PASS**, `make test lint`.
- [ ] **Step 5: Commit** `policies: members change only their own helpers; owner fixed; locked fields`.

---

### Task 4: Member-shaped helpers in the client

**Files:**
- Modify: `internal/workload/workload.go` (`buildPodSpec`), `internal/sessions/shell.go` (`ensureShellPod`), `internal/sessions/store.go` (`Create`, `scaleWorkload`/`Wake`), `internal/sessions/requests.go` (`deliver` path through `SendText`)
- Create: `internal/sessions/memberstart.go`
- Test: `internal/workload/member_test.go`, `internal/sessions/memberstart_test.go`

**Interfaces:**
- Consumes: `roles.IsMember`, `GreenhouseOwner`.
- Produces:
  - In `buildPodSpec`, when `roles.IsMember(s.Spec.Owner)`: no `EnvFrom` at all, no `repo-keys` volume or mount, no `env-secret` volume (annotation ignored, `verifiedEnvSecret` not called). Everything else as today (confinement, gateway or federation env).
  - Shell pods for everyone: `AutomountServiceAccountToken: false`, pod `SeccompProfile: RuntimeDefault`, container `AllowPrivilegeEscalation: false`, `Capabilities.Drop: [ALL]`, `RunAsNonRoot: true`, and `RuntimeClassName` = the session's.
  - `var ErrNeedsGateway = errors.New("The owner needs to turn on the sign-in gateway before you can start helpers here.")`; `var ErrCodexOwnerOnly = errors.New("Codex helpers keep their sign-in inside the helper, so only the owner can start them here.")` (UI copy, `//nolint:staticcheck`).
  - `func memberCanStart(cfg settings.Settings, agent string) error` — Claude (or ""): `cfg.ModelGateway != "" || cfg.Federation.On()` else `ErrNeedsGateway`; Gemini: `cfg.GeminiGateway` else `ErrNeedsGateway`; Codex: `ErrCodexOwnerOnly`; command: nil.
  - `Create` for a member caller: calls `memberCanStart` first; never writes settings or secrets (`AllowHosts` forced false; `keepGeminiKeyOut` skipped); `User`, `Unconfined` and an explicit `RuntimeClass` other than the default refused client-side with "only the owner can change this".
  - Waking someone else's helper (member caller, session owner ≠ me): `scaleWorkload` sets `replicas` only and does not refresh images, egress or token shape (the policy allows a template-preserving wake of open helpers only).
- [ ] **Step 1: Write the failing tests**
  - `TestMemberPodHoldsNoSecrets`: Session owned by `roles.MemberUsername("bp","y")`, settings gateway `oauth` and a proxy Service → no container has `EnvFrom`, no volume has `Secret`, no `env-secret`, `ANTHROPIC_BASE_URL` set; the same Session owned by `system:admin` still has `tiny-agent-env` in `EnvFrom` and the `repo-keys` volume.
  - `TestShellPodConfined` (fake client): created shell pod has the fields above.
  - `TestMemberStartNeedsGateway`: table of settings × agent → nil / `ErrNeedsGateway` / `ErrCodexOwnerOnly`; `Create` as member with gateway off returns `ErrNeedsGateway` and creates nothing.
  - `TestMemberCreateWritesNoSettings`: member `Create` with `AllowHosts: true` and missing hosts returns `*MissingHostsError` and leaves `tiny-egress-allow` unchanged.
  - `TestMemberWakesOpenHelperReplicasOnly`: member wakes owner's asleep helper → Deployment replicas 1, template byte-equal to before.
- [ ] **Step 2: Run, expect FAIL** — `go test ./internal/workload ./internal/sessions -run 'Member|ShellPodConfined'`.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run, expect PASS**, `make test lint`.
- [ ] **Step 5: Commit** `sessions: a member's helper starts with no secrets, only behind the gateway`.

---

### Task 5: Workload policies: shape and ownership of pods, Deployments, workspaces

**Files:**
- Modify: `config/install/install.yaml`
- Test: `pkg/runtime/member_test.go` (rows), `pkg/runtime/memberstart_test.go`

**Interfaces:**
- Consumes: Task 4 pod shape (the policy must accept exactly what `buildPodSpec` and `ensureShellPod` produce for a member).
- Produces:
  - `tiny-member-workload` (member; no params). Matches deployments CREATE/UPDATE/DELETE, pods CREATE/DELETE, `pods/exec|attach|portforward` CONNECT, persistentvolumeclaims CREATE. Name rules: deployments `request.name.endsWith('-agent')`; pods CREATE `endsWith('-shell')`; pods DELETE and CONNECT `request.name.endsWith('-shell') || request.name.matches('^[a-z0-9.-]+-agent-[a-z0-9]+-[a-z0-9]+$')`; PVC `endsWith('-workspace')` — message "this isn't part of one of your helpers". Pod spec rules on CREATE/UPDATE (pod spec = `object.spec.template.spec` for deployments, `object.spec` for pods; split into two policies with the same rules if CEL typing refuses one variable): no `hostNetwork`/`hostPID`/`hostIPC`; `serviceAccountName` absent, `default` or `tiny-session`; every volume is one of `emptyDir`, `persistentVolumeClaim` (claim ends `-workspace`), `configMap`, `downwardAPI`, `projected` without `secret` sources; every container, init container: no `envFrom[].secretRef`, no `env[].valueFrom.secretKeyRef`, `securityContext.allowPrivilegeEscalation == false`, not `privileged`, `capabilities.drop` contains `ALL`, `capabilities.add` ⊆ `[CHOWN]`, no `hostPort`, seccomp not `Unconfined`; regular containers `runAsNonRoot == true`; pod `securityContext.seccompProfile.type == 'RuntimeDefault'`. Message "only the owner can start helpers with that".
  - `tiny-member-sandbox` gains deployments CREATE/UPDATE and pods CREATE: pod spec `runtimeClassName` equals `params.data.?runtimeClass.orValue('')`, or on UPDATE unchanged.
  - `tiny-member-own` (member; `paramKind: agents.tinysystems.io/v1alpha1 Session`; binding `paramRef: {selector: {}, parameterNotFoundAction: Allow}`; evaluated once per Session `P`). Variables: `mine = params.spec.?owner.orValue('') == request.userInfo.username`; `agentPod = request.name.startsWith(params.metadata.name + '-agent-') && request.name.substring(size(params.metadata.name) + 7).matches('^[a-z0-9]+-[a-z0-9]+$')` (sound because of `tiny-session-name`). Rules:
    - pods (CREATE, DELETE, CONNECT): `!(variables.agentPod || request.name == params.metadata.name + '-shell') || variables.mine`.
    - deployments (all ops) and `deployments/scale`: `request.name != params.metadata.name + '-agent' || variables.mine || (request.operation == 'UPDATE' && request.subResource == '' && params.spec.?collaboration.?open.orValue(false) && object.spec.template == oldObject.spec.template && object.spec.replicas == 1)`.
    - persistentvolumeclaims: `request.name != params.metadata.name + '-workspace' || variables.mine`; deployments/pods CREATE/UPDATE: every PVC claim in the pod spec equal to `params.metadata.name + '-workspace'` needs `variables.mine`.
    - Message "this is someone else's helper".
- [ ] **Step 1: Write the failing tests** (the admin creates, as raw objects, Deployment `owners-agent`, pod `owners-agent-6d4f9c7b8-x2k9p` (SA `tiny-session`), pod `tiny-egress-7c9d8-abcde`, PVC `owners-workspace`; exec in envtest has no kubelet, so an allowed exec fails later with "does not have a host assigned", and the test only asserts the refusal text is absent):
  - Rows in `TestMemberKeyFile`: scale `owners-agent` (Deployment update of replicas) → "someone else's"; delete `owners-agent`; delete pod `owners-agent-…`; exec, attach, port-forward into it; exec into `tiny-egress-…` → "isn't part of one of your helpers"; create shell pod `owners-shell`; create Deployment `x-agent` with: a Secret volume, `envFrom` `tiny-agent-env`, `privileged`, `hostPath`, `serviceAccountName: tiny-egress`, `runtimeClassName` other than default, claim `owners-workspace` → each refused; create Pod `foo` → refused; update Deployment `tiny-egress` → refused.
  - `TestMemberStartsAHelper` (`memberstart_test.go`): as the member, `sessions.Store.Create` (gateway on) succeeds; Session, PVC and Deployment exist owned by her; `Pause`, `Resume`, `Restart`, `EnsureShellPod`, exec into her pod (refusal text absent), `Delete` all succeed; then admin turns `runtimeClass` default to `""` and her `Resume` still succeeds. With `owners` open for collaboration and asleep, her `SendText("owners", …)` succeeds (inbox appended, replicas 1); after the admin closes it, `SendText` fails and the inbox is unchanged.
  - `TestOwnerKeyKeepsWorking`: admin scales/deletes `owners-agent`, admission passes exec into her pod, `Store.Create` as admin with gateway off still succeeds.
- [ ] **Step 2: Run, expect FAIL.**
- [ ] **Step 3: Implement** the policies and bindings; keep Task 4's shapes and these rules in step (fix the pod builder, not the rule, if a member's own helper is refused).
- [ ] **Step 4: Run, expect PASS**, `make test lint`.
- [ ] **Step 5: Commit** `policies: a member's workloads carry no secrets or privileges and touch only her helpers`.

---

### Task 6: Helpers: token only in the sidecar, cards to their owner, reads by owner

**Files:**
- Modify: `internal/workload/workload.go` (token shape), `internal/sessions/store.go` (`scaleWorkload`, `Restart` refresh), `internal/sessions/resize.go`
- Create: `internal/tools/relay.go`, `internal/tools/relay_test.go`
- Modify: `internal/tools/server.go` (`Handler` mounts `/kube/`; `createQuestion` sets `For`), `internal/tools/sessions.go` (`sessionList`), `internal/tools/peers.go` (`sessionSend`, `awaitReply`), `internal/tools/server.go` (`await`)
- Modify: `images/agent/notify.go` (`newKubeAPI`), `images/agent/sleep.go`, `images/agent/run.go` only if they bypass `newKubeAPI` (do **not** stage `images/agent/Dockerfile`)
- Modify: `config/install/install.yaml` (`tiny-session-question`, header comment)
- Test: `internal/workload/token_test.go`, `internal/tools/owner_test.go`, `images/agent/relay_test.go`, `pkg/runtime/helpers_test.go`

**Interfaces:**
- Produces:
  - `const KubeRelayEnv = "TINY_KUBE_RELAY"`, `const KubeRelayURL = "http://127.0.0.1:8080/kube"`, `const APITokenVolume = "tiny-api-token"`.
  - `func NarrowToken(pod *corev1.PodSpec) bool` (workload): pod `AutomountServiceAccountToken: false`; volume `tiny-api-token` projected from `serviceAccountToken` (path `token`, 3607 s), ConfigMap `kube-root-ca.crt` (`ca.crt`) and downwardAPI `namespace`; mounted read-only at `/var/run/secrets/kubernetes.io/serviceaccount` in `tiny-mcp` only; agent container env `TINY_KUBE_RELAY=KubeRelayURL` and `TINY_NAMESPACE` (fieldRef `metadata.namespace`). Idempotent; reports a change. Called by `buildPodSpec` for every non-command session and by `scaleWorkload` (wake, resume) and `Restart` on the owner's own refresh path.
  - `func (s *Server) relay() http.Handler` on `/kube/`, path shapes identical to the API server's so `tiny-notify` only swaps its base: GET `…/sessions/<name>` (self, or a session with the same owner); GET `…/sessions` (items with the same owner only); PATCH `…/sessions/<self>/status` (merge patch, forwarded); PATCH `/apis/apps/v1/namespaces/<ns>/deployments/<self>-agent/scale` (forwarded). Any other method, path, namespace or name → 403 with a JSON `Status`. "Same owner": `spec.owner` equal to self's (an empty owner matches only empty).
  - `newKubeAPI`: with `TINY_KUBE_RELAY` set → base = that URL, no token, namespace from `TINY_NAMESPACE`, plain `http.Client`; without it, today's behaviour (old pod templates).
  - `createQuestion`: when `spec.For` is empty and self has an owner, `For = [owner]`.
  - Tools: `session_list` lists same-owner sessions only; `session_send` to a different owner refuses "<to> belongs to someone else; use request_open to ask it"; `await_reply` reads only same-owner peers; `await_answer` refuses a question whose `spec.session.name` isn't this session.
  - `tiny-session-question` (matchConditions: the `tiny-session` identity as in `tiny-session-sleep`; questions CREATE; `paramKind` Session, `paramRef: {selector: {}, parameterNotFoundAction: Deny}`): `'authentication.kubernetes.io/pod-name' in request.userInfo.extra` and, for each `P` whose agent pod the caller's pod name is (same `agentPod` test as Task 5 on the extra's value): `object.spec.?session.?name.orValue('') == params.metadata.name && (params.spec.?owner.orValue('') == '' || object.spec.?for.orValue([]) == [params.spec.owner])`. Message "a helper's cards go to its own owner".
- [ ] **Step 1: Write the failing tests**
  - `TestAgentContainerHasNoToken`: built pod has `AutomountServiceAccountToken=false`; `tiny-mcp` mounts `tiny-api-token` at the standard path; the agent container mounts no volume with a `serviceAccountToken` source at that path and has `TINY_KUBE_RELAY`; a federation pod still mounts the Anthropic-audience token in the agent container.
  - `TestWakeNarrowsOldHelper`: an owner's Deployment built without `NarrowToken` (automount unset) → `Wake` → template narrowed.
  - `relay_test.go`: fake client with `me` (owner `m`), `peer` (owner `m`), `other` (owner `y`): list returns `me`, `peer`; GET `other` → 403; PATCH `me/status` applies; PATCH `peer/status` → 403; DELETE anything → 403; scale of `peer-agent` → 403.
  - `owner_test.go` (tools): `TestQuestionsGoToOwner` (ask_human from a session owned by `m` → `For == ["m"]`); `TestSessionListOnlyMine`; `TestSessionSendRefusesOtherOwner`; `TestAwaitAnswerOnlyOwnQuestions`.
  - `images/agent/relay_test.go`: `TestKubeAPIUsesRelay` (env set → base is relay, no Authorization header sent to an `httptest` server).
  - `helpers_test.go` (envtest, impersonating `system:serviceaccount:bp:tiny-session` with pod-name extra `s-a-agent-6d4f9c7b8-x2k9p`, `s-a` owned by `system:admin`): creating a Question with `for: [yuliya's username]` → refused; with `session.name: s-b` → refused; with `for: [system:admin]` and session `s-a` → allowed.
- [ ] **Step 2: Run, expect FAIL** — `go test ./internal/workload ./internal/tools ./images/agent -run 'Token|Relay|Owner|Questions|SessionList|SessionSend|AwaitAnswer'` and the envtest run.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run, expect PASS**, `make test lint`.
- [ ] **Step 5: Commit** `helpers: token only in the sidecar; cards go to the helper's owner; reads stay with its owner` (stage `images/agent/notify.go` and friends by path, never `images/agent/Dockerfile`).

---

### Task 7: Docs, then a live check (tiny)

**Files:**
- Modify: `README.md` (§ around line 398, "In this version everyone with access to the greenhouse is trusted" → Owner and Member, `tiny member add/rm`, what a member key can't do, member helpers need the gateway), `internal/cli/collab.go` (the same trust paragraph in its Long help), `internal/cli/root.go` (`init` Long: records the owner)
- Modify (website repo, separate commit): `website/content/docs/threat-model.md` (members, helper tokens), `website/content/docs/model-credentials.md` (members need the gateway), `website/content/docs/commands.md` (`tiny member`)

- [ ] **Step 1: Write the docs** in plain words; state the limits: Tailscale access is separate; old helpers are narrowed at their next wake or restart; a member's helpers use the owner's model account.
- [ ] **Step 2: `GOTOOLCHAIN=go1.26.0 make test lint`, expect PASS.**
- [ ] **Step 3: Commit** `docs: owner and member` (tiny) and `docs: greenhouse roles` (website).
- [ ] **Step 4: Live check on garden2, only after the user says go** (dev images through the `agentImage`/`sidecarImage` keys of `tiny-settings`, live helpers untouched): `tiny init -y` prints the owner; `tiny member add test-member -o /tmp/m.kubeconfig`; with that file: `kubectl get cm tiny-settings` works, `kubectl edit cm tiny-settings`, `kubectl delete session <an owner's helper>`, `kubectl exec <an owner's pod>` all refused; `tiny --kubeconfig /tmp/m.kubeconfig new "say hi"` starts a helper that answers; a new owner helper's agent container has no `/var/run/secrets/kubernetes.io/serviceaccount/token`, its title, inbox and idle sleep still work; `tiny member rm test-member`; the file is refused. Record the outcome.

---

### Task 8: The desktop app keeps working as owner

Depends on a `tiny` release with Tasks 1–7 (new agent and sidecar images carry the relay; the app pins images to its tiny version). Release only when the user says "release".

**Files (tiny-systems-app):**
- Modify: `go.mod`, `go.sum` (`github.com/tiny-systems/tiny` to that tag)
- Test: `requests_test.go`, `wake_test.go` (only if they relied on claiming unowned helpers or on cards without `for`)

What changes for the app, none of it needing new UI in stage 1:
- `UpgradeRuntime` (Settings → Advanced → Update runtime) and install now record the owner and give unowned helpers to it; nothing to call.
- Helper cards now carry `for = [owner]`; the owner's key (`system:admin` on k3s) matches, so the waiting list, notifications and the phone relay behave as before. A card from a helper owned by someone else no longer shows to the owner as answerable (correct per the spec).
- `SetCollaboration` no longer claims an unowned helper.
- New helpers' agent containers have no API token; the app never execs anything that needs it (checked: only `federation_setup.go` names the `tiny-session` subject, unchanged).

- [ ] **Step 1: Bump** `go get github.com/tiny-systems/tiny@<tag> && go mod tidy`.
- [ ] **Step 2: `scripts/check.sh`, expect "all checks passed"**; fix any test that expected claiming or unaddressed cards.
- [ ] **Step 3: Live as owner** (`LIVE_CONTEXT=garden2 LIVE_NAMESPACE=tiny go test -tags live -run 'TestGardenSettingsLive' -v .`, then by hand in the app after Update runtime): new helper starts and answers, its card is answerable, files and shell open, sleep and wake work, Internet tab and sign-ins save.
- [ ] **Step 4: Commit** `deps: tiny <tag> (greenhouse roles, stage 1)`; CHANGELOG line "Greenhouses now know their owner; nothing changes for you."
