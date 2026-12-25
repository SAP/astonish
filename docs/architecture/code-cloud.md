# Code Cloud (P1–P4a)

Code Cloud is the browser counterpart of `astonish code`: the same code-mode agent, tools, codegraph and Normal / Plan modes (Plan is the TUI's codegraph-guided plan mode, sent as `graphPlanMode`), but every action happens inside an isolated per-session sandbox container instead of the user's machine. P1 covers standalone ("from scratch") sessions inside Studio. P2 adds Publish to GitHub: a session becomes a GitHub repository plus a team-visible Project whose environment is a snapshot of that session, proven in a fresh container and saved as a versioned template (Env vN) that new project sessions boot from. P3 adds importing existing GitHub repositories (connect-only: ready in seconds with no environment), optional and redoable setup steps that run as chat sessions (understand the project, set up the environment, live preview), **Save as environment** from any project session, an environment version history, and garbage collection of old environment templates. There is no environment recipe: an environment is a snapshot of a working session (see [Environments (snapshots)](#environments-snapshots)). P4a adds process runs: in **Factory** mode an Orchestrator agent leads a team of role agents — each in its own persistent session — through one request under rules declared by a process pack (see [Process runs (P4a)](#process-runs-p4a)); approval gates and the rest of P4 are later phases (see [Forward compatibility](#forward-compatibility)).

## Feature flag

Code Cloud is off by default (`config.DefaultCodeCloudEnabled = false`). Enable it per installation with:

```yaml
feature_flags:
  code_cloud: true
```

or `ASTONISH_CODE_CLOUD=1`, then restart the daemon. While the flag is off:
- `/api/code/*` returns 404;
- the refresh and idle-pause loops do not run;
- the Code tab is hidden.

See api-studio.md for the full resolution order. The smoke harness (`tests/codecloudsmoke/run.sh`) enables it for the throwaway daemon.

## Scope (P1–P4a)

| In | Out (later phases) |
|---|---|
| Code area in Studio (`#/code`, `#/code/s/:id`, `#/code/p/:id`, `#/code/import`) | Webhooks / GitHub App (changes are polled) |
| Session = chat session + sandbox container from the base layer chain | Follow-up pushes / PRs from project sessions (P4) |
| Normal and Plan per turn (Plan = codegraph-guided `graphPlanMode`, as in the TUI); plan approval | Multi-layer template chains |
| In-container codegraph, tools, stdio MCP | Approval gates (P4b); Delivery Dossier and Vibe→Factory escalation (P4c); acceptance drills (P4d) |
| Token-gated live previews of any listening port | Standalone (non-Studio) shell |
| Session terminal, files, container browser (KasmVNC) | |
| Pause / resume (restarts the Makefile targets that were running) / delete | |
| P2: GitHub device-flow connection, Publish pipeline, Projects, Env vN templates, project sessions | Cross-session service networking (microservices talking to each other) |
| P3: one pipeline engine (publish / environment), env version history, connect-only repo import with a repo map, setup steps as chat sessions, Save as environment (snapshots; Docker and Kubernetes), refresh loop (records the tip only), env GC. The earlier unattended onboarding turn, onboarding-PR merge gate, environment recipe and Rebuild are removed | Snapshots on OpenShell |
| P4a: process packs as data (`pkg/process`: roles, item kinds, generic rules), the Orchestrator agent, persistent role sessions, Factory mode, the role selector and the Process tab item board | Artifacts in another repository, editing processes (P5) |

## Runtime composition

```
POST /api/studio/chat {appName:"astonish_cloud", planMode|graphPlanMode}
  └─ StudioChatHandler          (pkg/api/chat_handlers.go)
       ├─ validates modes: graphPlanMode only for astonish_cloud; never with planMode (400)
       ├─ always uses the scoped RuntimeFactory for astonish_cloud (error SSE if sandbox disabled)
       ├─ runner.InjectGraphPlanMode / InjectSessionContext(CodeCloudSystemContext(workspace))
       └─ RuntimeFactory          (pkg/launcher/chat_construction.go)
            ├─ cfg.CodeMode = cfg.SandboxedCode = true  (only for astonish_cloud)
            ├─ cfg.WorkspaceDir = CodeCloudWorkspaceFor(backend kind)
            ├─ LazyMCPToolset.SetSandboxPool(pool)  → stdio MCP (incl. codegraph) runs in the container
            ├─ EnsureCodegraphInSandbox(...)        → `npx @colbymchenry/codegraph init` via Backend.Exec
            └─ NewCodeSystemPromptBuilder (plan persistence on, host folder gate off)
```

- **Same agent.** The code-mode system prompt, direct tool exposure, delegation rules and plan runtime are the ones `astonish code` uses. Only the execution surface differs: built-in tools reach the container through the sandbox node client.
- **Folder gate off, approvals on.** The container is the security boundary, so the host folder authorization gate is not installed. Tool approvals still flow through the existing `approval` SSE events unless the user enables Auto-approve.
- **Ordinary Studio chat is unchanged.** Every other app keeps `CodeMode=false`; `requestIsPlatformMode` semantics are untouched. Local `astonish code` keeps host execution (`forceHostExecution`).
- **Codegraph.** `EnsureCodegraph` is split around a small executor interface: the host executor is the original behavior; the sandbox executor works in the container through `Backend.Exec`. An index counts as present when `.codegraph/codegraph.db` exists and no build is running. Otherwise `codegraph init` starts **detached** (`setsid`, pid/exit/log under `/tmp/astonish-codegraph`) and the turn polls its exit status for up to `codeCloudCodegraphTimeout` (3 min). Large repositories take minutes to index, and a deadline on the waiting side must never kill a half-built index: an earlier version ran init in the foreground with a 90 s cap, killed it every turn and reported "init failed" on every turn. If the wait ends first, the notice says the index is still being built (use grep/read meanwhile) and the next turn joins the same build instead of starting another. Only a build that exits non-zero yields the "init failed — call `gplan_gaps`" notice. Notices are `system` events, never a turn error. Role turns run in role sessions whose container is the main session's (an alias), so the check addresses the backend by the session that owns the container (`sandbox.CanonicalSessionID`); without that a role agent was told "init failed" although the main session's index worked. When the check itself cannot run, the model gets only a generic notice; the error is logged, never put in the prompt.
- **Plans.** The PlanRuntime snapshot (`plan_snapshot` within `subtask_progress`) is the single source of truth. The Code UI reduces live events and restored history through the same `planState.ts` helpers, so a reload restores the identical card. Approve sends `approvedPlanExecution: true` with the TUI's approval text. No host `PLAN.md` is written for sandboxed sessions.
- **No new SSE events.** The Code UI consumes the existing vocabulary (`docs/architecture/chat-rendering-pipeline.md`).

## Persistence

P1 added no tables. P2 adds three team-scope Ent tables; P3 adds columns to two of them. Columns and the `code_recipe_revisions` table dropped from the schema before release simply remain unused in dev databases (`Schema.Create` is additive) (`ent/team/schema/code_*.go`, created by the team `Schema.Create` auto-migrate; no SQL files). Projects are team-visible; sessions stay personal.

| Concept | Stored as |
|---|---|
| Cloud session | Chat session with app name `astonish_cloud` in the existing session store (personal store or file store) |
| Container state, exposed ports, base domain | Existing `sandbox_sessions` row (tenant-scoped registry), same ID as the chat session |
| Session metadata | `{"code_cloud":{"target":"scratch","workspace":...}}` — room for P2 `project_id` / `env_version` |
| Runnable tasks | The workspace Makefile (`GNUmakefile`, `makefile` or `Makefile`); a target run is an `astonish-service` service `mk-<slug>` (see [Makefile targets](#makefile-targets)). Pinned targets live in `setup_state.pinnedTargets` |
| Project (P2, P3) | `code_projects`: slug, repo owner/name/URLs, default branch, `current_env`, `status` (publishing/ready/failed; a stray `awaiting_merge` value from unreleased dev builds loads as ready), `source` (publish/import), `remote_sha` + `checked_at` (last default-branch tip seen), `publish_state` (JSON: pipeline `kind`, ordered steps with status, timestamps, log tail ≤ 8 KiB, error; `reason`, `snapshotSessionId` (the session an environment job snapshots), `syncSessionId` (legacy)), `setup_state` (JSON: repo map, `pinnedTargets` (Makefile targets shown as header buttons), per-step `status`/`sessionId`/`startedAt`/`completedAt`/`note`/`branch`/`prNumber`/`prUrl` — branch and PR only for the understand step; legacy `envBranch`/`recipeOnDefault` and the removed `checks`/`refresh` steps still decode and are ignored), `secret_requirements` (JSON declarations, never values; see Project secrets), origin session, creator. Old rows without `kind` read as publish |
| Env version (P2, P3) | `code_env_versions`: (project, version) unique; template slug, layer ID, layer chain (the saved session's lower chain + its snapshot layer), commit SHA (default-branch tip at save time), `reason`, size, status (building/proven/failed/superseded), proof log, proven at; `env_yaml_hash` is legacy |
| Session binding (P2) | `code_session_bindings`: chat session ID → project, env version (0 for the origin session), role `origin`/`project`, user |
| Env template (P2) | Ordinary team-scope `SandboxTemplate` row `code-<project-slug>-env-v<N>` (parent `@base`, top layer = captured layer) persisted with `persistTemplateArtifact`; removed by env GC and when the project is deleted (see [Environment GC](#environment-gc-p3)) |

Wiring: `TeamDataStore.CodeProjects()` → `Services.CodeProjects` in `TenantMiddleware`. Personal mode is platform-mode SQLite with a `general` team, so the same path serves both.

The container image uses the same `resolveBaseLayerChain` selection as Studio chat sessions; the request tenant scope is applied before provisioning.

### Durability across daemon restarts

Ordinary chat sandboxes are destroyed when the daemon's sandbox pool shuts down. Code Cloud sessions are marked retained (in memory, re-applied on the next provision or turn; cleared by Delete via `pool.Remove`) (`sandbox.RetainPoolSession`) when they are provisioned or used by a chat turn, so pool shutdown only drops the in-memory client and keeps the container, its overlay volume and the upper directory. Only Delete (`DestroySessionEverywhere`) removes them. The registry's tenant scope is in memory too, so every `/api/code/sessions/{id}*` request re-binds it from the request tenant before reading state; otherwise a retained session would read as `gone` after a restart.

## Session startup

Creating a session never blocks on provisioning. `POST /api/code/sessions`, `POST /api/code/projects/{id}/sessions` and `POST /api/code/projects/{id}/setup/{step}` persist the chat session and the binding, start `codeStartSessionAsync` and return `201` at once with `status: "starting"` and a `startup` block. The goroutine runs on a clone of the request with a non-cancelling context (tenant scope, stores and the GitHub token lookup still apply), bounded by `codeProvisionTimeout + 2·codeShortStepTimeout`.

Steps (`CodeStartupStepID`), each `pending | running | done | failed | skipped`:

| Step | Work |
|---|---|
| `container` | `codeProvisionContainer`: base/env chain selection, retain, resource limits, readiness, workspace, service helper, `PrepareNestedDocker`; setup sessions also get the understand branch checkout |
| `code` | Project without an env: host bundle checkout of the default branch (`codeSeedCheckout`; errors fail the step). With an env: `codeAlignCheckout` to the default-branch tip (best effort, untracked and ignored files kept). Skipped for standalone sessions |
| `secrets` | `codePushProjectSecrets`; skipped without a project |
| `docker` | `astonish-dockerd-up` when the environment installed it (a non-zero exit is logged, not fatal); skipped when the backend has no nested Docker |
| `ready` | Done; a non-blocking refresh check runs when a token is present |

**Nothing is built or run on start**: no start script and no Makefile target. The process-local `codeStartupTracker` (keyed by session id) holds the steps, the current step, the error (token scrubbed) and the timestamps; `codeSessionView` overlays it, so a run in progress reads `starting` and a failed run reads `error` with `startup.error` and `startup.failedStep`. `POST /api/code/sessions/{id}/startup/retry` re-runs a failed startup (all steps are idempotent; `409` while running or after a successful run on a running container). The tracker is in memory: after a daemon restart mid-startup the session shows its container's real state, and Retry or Resume recovers it. Studio inserts an optimistic `starting` sidebar row when `+` is clicked, polls the session every 1.5 s while starting, shows `SessionStartupOverlay`, keeps the composer disabled and sends a queued first message (pendingTurn) only once the status is `running`.

## Makefile targets

Runnable tasks live in the project's Makefile; there is no start script.

- **Listing** (`GET /api/code/sessions/{id}/make/targets`): the first of `GNUmakefile`, `makefile`, `Makefile` in the workspace; `make -pRrq -f <file> :` and `parseMakeDatabase` keep the `# Files` section entries that are real targets — special targets (`.PHONY` …), pattern rules, variables, `# Not a target` entries, names with `/`, `$` or `%`, the makefile itself, `*.o`/`*.mk` and dot-named file targets without a recipe are dropped. `target: ## description` lines give descriptions. Every remaining target is listed, sorted. Without a `make` binary the targets are read from the file text, `makeAvailable` is false and running them is `409`.
- **Running** (`POST …/make/targets/{target}/run`): only a listed target (`404` otherwise; `409` without a Makefile). It starts `make <target>` (with `-f` for other file names) through the service helper as `mk-<slug>` (lowercase slug, a crc32 suffix when slugging changed the name) with `--target`; a running one is restarted. A target that exits is a **task** (✓/✗, exit code, `finishedAt − startedAt`); one that keeps running is a **service**, whose port is read from the sockets its process tree listens on.
- **Pinning** (`PUT /api/code/projects/{id}/pinned-targets {targets}`): ≤ 20 names matching `^[A-Za-z0-9_.-]{1,64}$`, deduplicated, stored in `setup_state.pinnedTargets`; the project view exposes `pinnedTargets` and the session header shows them as one control (`PinnedTargets`): a button that runs the selected target (remembered per project in local storage, first pin by default) and, with two or more pins, a menu listing every pin; choosing one runs it and makes it the selected target.
- **Resume**: pause runs the helper's `mark-resume` (records running services that have a target in `$ROOT/.resume`) before stopping the container; resume runs `codeProvision`, Docker up, then the helper's `resume`, which relaunches exactly the recorded targets.
- **Agent tools**: `make_targets` and `make_run {target}` (instructions: use the Makefile instead of inventing commands; start servers only when the user asks).
- **No Makefile**: the Services tab says "No Makefile" and points to the environment setup step, whose instructions have the agent read the Makefile or create one in the workspace — never committed; Save as environment keeps it like any other file.

## HTTP surface (`/api/code/*`)

All routes use the standard API middleware, the tenant-scoped sandbox registry and an owner check (`404` for other users' sessions).

| Route | Purpose |
|---|---|
| `POST /api/code/sessions` `{title?}` | Create chat session; `201` at once with `status:"starting"` and `startup` (see Session startup); `503` when the sandbox is disabled |
| `GET /api/code/sessions` | List the caller's sessions (UpdatedAt desc) with container state and `isRunning` |
| `GET /api/code/sessions/{id}` | One session |
| `POST /api/code/sessions/{id}/pause` | Stop container (files kept), unregister preview hosts; `409` while a turn runs. Same path (`codePauseSession`) as the idle pause (see Idle pause) |
| `POST /api/code/sessions/{id}/resume` | Start container, wait ready, start Docker, restart the Makefile targets that were running at pause |
| `DELETE /api/code/sessions/{id}` | Stop runner, destroy container everywhere, delete chat session; `204` |
| `GET /api/code/sessions/{id}/terminal` | WebSocket PTY (`/bin/bash -l` in the workspace); `409` unless running. Shares `bridgeTerminal` with the team terminal |
| `GET /api/code/sessions/{id}/ports` | Scan listening ports and return preview URLs |
| `GET /api/code/sessions/{id}/files?path=` | List one workspace directory (dirs first, `.codegraph` hidden, ≤500 entries) |
| `GET /api/code/sessions/{id}/files/content?path=` | Read a workspace file as text (≤256 KiB). Paths are workspace-relative; `..`/empty segments → `400` |
| `GET /api/code/github/status?host=` | `{configured, connected, host, label, default, kind?, login?, avatarUrl?}` for one GitHub host (default: the server's default host). `configured` means the OAuth device flow is available — only on the default host; a personal access token can always be used. A 401 from GitHub clears that host's stored connection |
| `POST /api/code/github/device/start` | Starts the device flow; returns only `{userCode, verificationUri, expiresIn, interval}` (the device code stays server-side); `412` only for a GitHub Enterprise host without `ASTONISH_GITHUB_CLIENT_ID` |
| `POST /api/code/github/device/poll` | One paced poll: `pending` / `connected` (token saved) / `expired` / `denied` / `failed` (`{status, error}`: GitHub returned an unrecoverable OAuth error such as `device_flow_disabled`; the flow is dropped). `409` when none in progress; a failed token save responds `500` and also drops the flow |
| `GET /api/code/github/owners?host=` · `DELETE /api/code/github?host=` | Accounts the user can publish under on that host (user, then orgs) · disconnect that host |
| `GET /api/code/github/connections` · `POST /api/code/github/connections` `{url?, token}` | The caller's connections `{defaultHost, defaultLabel, oauth, connections:[{host, label, apiUrl, kind, login, default}]}` (never tokens) · connect a host with a personal access token: `url` empty = the default host, else any GitHub server (`https://<host>`, REST API derived as `<url>/api/v3`). The token is checked with `GET /user` first (`400` with the host's message when rejected) and replaces that host's connection |
| `GET /api/code/github/repos?owner=&host=` | Repositories offered for import (first 100, most recently updated): the user's own, collaborator and org-member repos, or one org's; `428` not connected |
| `POST /api/code/sessions/{id}/publish` `{owner, ownerType, name, private}` | Creates the project, binds the session as `origin`, starts the publish job; `202`. Body capped at 64 KiB. `428` not connected, `409` agent working / session paused / already bound / the same owner+name already a project, `400` invalid name or owner (must be a GitHub login) |
| `GET /api/code/projects` · `GET /api/code/projects/{id}` | Team projects with ordered pipeline steps, the caller's own bound sessions, and the current env summary; polled by the UI |
| `POST /api/code/projects/{id}/retry` | Creator only (`403` otherwise; no admin override, since retry pushes the creator's workspace). Resets the first failed step and later ones and restarts the job; `409` while running or when the origin session is gone (then delete and republish) |
| `POST /api/code/projects/{id}/cancel` | Creator or team admin (`403` otherwise). Cancels a running publish (the step fails with `Cancelled`; builder/prover containers are destroyed as the job unwinds). A project left `publishing` with no job (daemon restart) is marked failed |
| `POST /api/code/projects/import` `{owner, name, branch?}` | Synchronous and connect-only: `GetRepo`, host fetch of the branch, repo map; saves the project `ready` with `currentEnv 0` (no session, no job, no PR); `201`. `400` invalid owner/name/branch, `404` not found or no access, `409` already a project, `428` not connected |
| `POST /api/code/projects/{id}/setup/{step}` | Any team member (sessions are personal). Starts — or redoes — a setup step in a new chat session bound to the project and returns `201 {session, kickoff}`; the UI sends `kickoff` as the first turn. `400` unknown step, `409` no repository yet, `428` not connected |
| `POST /api/code/projects/{id}/setup/{step}/complete` `{sessionId}` | Runs the step's completion check for one of the caller's sessions of this project (else `404`); `200 {done, message, project}` |
| `POST /api/code/projects/{id}/environment` `{sessionId, note?}` | Any of the caller's running sessions bound to the project. Starts the environment pipeline that snapshots that session as Env v(max+1) (reason `Saved from session <id8>[: note]`); `202`. `404` foreign session; `409` a job is running, the agent is working or the session is paused; `501` the backend cannot snapshot. Writes nothing to the repository |
| `GET /api/code/projects/{id}/environment/preview?sessionId=` | What Save would capture: `{supported, message?, sizeBytes, excludes, trackedChanges (first 20), totalTrackedChanges, services (running), branch}`. `supported: false` with the message on backends without snapshots |
| `POST /api/code/sessions/{id}/startup/retry` | Re-runs a failed startup; `202` with the session view; `409` while running or when the last run succeeded on a running container |
| `GET /api/code/sessions/{id}/make/targets` | `{hasMakefile, makeAvailable, file, targets:[{name, description, pinned, service}]}` (see Makefile targets) |
| `POST /api/code/sessions/{id}/make/targets/{target}/run` | Runs a listed target as service `mk-<slug>`; `202 {service}`; `404` unknown target; `409` no Makefile or no make |
| `PUT /api/code/projects/{id}/pinned-targets` `{targets}` | Any team member. ≤ 20 valid names; returns the project view with `pinnedTargets`; `400` otherwise |
| `GET /api/code/projects/{id}/recipe` (and the other recipe routes) | Removed: `404` |
| `GET /api/code/projects/{id}/secrets` | Declarations with the caller's `status` (personal/team/missing) and the type's `fields`, plus `missing` (required, unresolved). Never values |
| `PUT /api/code/projects/{id}/secrets` `{requirements}` | Any team member. Replaces the declarations; `400` with the validation message |
| `PUT /api/code/projects/{id}/secrets/{name}/value` `{fields}` | Write-only. Stores the caller's **personal** credential `name` of the declared type from the type's fields and re-pushes it into the caller's sessions of the project. `404` undeclared name, `400` unknown or missing field, `409` no personal store |
| `POST /api/code/sessions/{id}/browser` | Starts (or reuses) the session's container browser — the same Chromium + KasmVNC the agent's browser tools use — and returns the browser status (`view_available`, `proxy_url`). The Browser tab calls it when opened. Code Cloud sessions are unmanaged, so the Docker backend runs the fixed launch script detached in the overlay (`StartSessionService` fallback) and finds the processes again for status/stop; idle release and pause stop it. `409` while paused |
| `POST /api/code/projects/{id}/rebuild` | Removed: `410 Environments are saved from a session now — open a session and click Save as environment` |
| `POST /api/code/projects/{id}/check` | Creator or team admin. For a project with an environment, checks the default branch now (see Refresh). Returns the project |
| `POST /api/code/projects/{id}/sessions` `{title?}` | `412 {error, missingSecrets}` when a required project secret does not resolve for the caller (also on setup start and on resume of a project session; standalone sessions are never gated). New session bound to `currentEnv`. With an env: provisioned from its layer chain, the checkout aligned to the default branch tip and Docker started — nothing is built or run — then a non-blocking refresh check. Returns `201` with `status:"starting"` at once. Without one (imports): provisioned from the normal base selection and the default branch is checked out from a host-fetched bundle (`codeSeedCheckout`); no token → provisioning error `Connect GitHub to check out the repository`. `409 Available once the repository is created` only while a publish has not created the repo. Sessions keep starting on the current env while a save runs |
| `DELETE /api/code/projects/{id}` | Creator or team admin. Stops a running pipeline first. `409` only while live `project` sessions exist; the origin binding and bindings of deleted sessions never block it. The origin binding, agent bindings and any binding holding a process record stay as standalone bindings (no project), in the same transaction, so a session keeps its process history and its agent sessions; only plain bindings of already-deleted sessions are removed. Removes every env template first (`500` `Could not remove environment Env vN; try again` keeps the project). The GitHub repo is not deleted |

Chat turns use the ordinary `POST /api/studio/chat` with `appName: "astonish_cloud"`; history uses `GET /api/studio/sessions/{id}?app=astonish_cloud`. The container browser uses the existing `GET /api/sessions/{id}/browser` KasmVNC endpoint.

## Idle pause

The sandbox container is discardable; the data is not. A Code Cloud session nobody uses gives its compute back.

- **Activity** (`pkg/api/code_idle.go`, `codeTouchActivity`) is real use only. It is recorded durably in the sandbox session's `LastActiveAt` (`SessionRegistry.TouchActivity`), at most once per 30 s per session (or a sixth of a shorter limit). It counts:
  - agent turns: a touch at start, a heartbeat every minute while the turn runs, and a touch at the end;
  - terminal input or output frames, so a long build printing output counts;
  - every proxied preview request;
  - git push, pull, PR create and the Git-tab write operations;
  - explicit Makefile run and service create/start/stop/restart;
  - resume.

  It does **not** count Studio's polling GETs (session, ports, git status, services and make-target lists, logs, files, PR lookup) or services and targets that merely keep running. An open but unused tab therefore does not keep a session alive.
- **Sweep.** `api.CodeCloudIdleSweep` runs per tenant team, with the team's stores on the context, from the daemon loop `runCodeCloudIdle` (`pkg/daemon/code_cloud_idle.go`).
  - It does not run in API mode, and ticks never overlap.
  - The interval is limit/4, clamped to [5 s, 5 min].
  - Candidates are the Code Cloud chat sessions of the team's members and of the owners of the team's running sandbox sessions.
  - A session is paused when its sandbox record is running and `LastActiveAt` (falling back to UpdatedAt or CreatedAt) is older than the limit.
  - It is skipped when an agent turn is running, startup or resume is in progress, or its project has a job running (Save as environment).
- **Limit.** `ASTONISH_CODE_IDLE_PAUSE` (a Go duration; `0` disables) overrides `sandbox.prune.idle_timeout_minutes`, whose default is 60. The daemon logs the effective limit at startup.
- **Effect.** The sweep uses the same path as the Pause button (`codePauseSession`): mark the running Makefile targets, `StopSession`, release the preview hosts and reset the session browser.
  - Kubernetes persists the upper layer and deletes the pod.
  - Docker stops the container and keeps its overlay.
  - Sessions are never deleted automatically, and nothing resumes automatically.
- **Resume** works as for a manual pause: it restarts Docker and the targets that were running.
- **Studio.** The session view reports `pausedReason: "idle"`, `pausedAt` and `idleLimitMinutes`. The paused bar reads "Paused after N min of inactivity…". The record is process-local, so after a daemon restart the session just reads as paused.
- **OpenShell** bumps `LastActiveAt` on every exec, including polling execs, so the sweep rarely triggers there. Its own idle watchdog still applies.

## Session data folder

Every Code Cloud session on a backend that implements `sandbox.SessionDataBackend` (Docker and Kubernetes; not OpenShell) has `/astonish/session-data`, exported as `ASTONISH_SESSION_DATA` by `/etc/profile.d/astonish-session-data.sh`. It is regular storage, not the session's `fuse-overlayfs` root. That root refuses file names that start with `.wh.` (`invalid argument`). Use the folder for anything that stores overlay or image layers (an inner Astonish, buildkit, containers/storage) and for large caches.

- **Storage.** The folder lives in the session's existing storage; no volume is created per session.
  - **Kubernetes:** `<uppers PVC>/<session dir>/session-data`. The pod sees it at `/mnt/astonish-uppers/session-data` through its existing SubPath, next to `upper.tar.zst`.
  - **Docker:** `/var/astonish/overlay/session-data`, in the session's `-overlay` volume next to the upper.
- **Bind.** `codeProvisionContainer` calls `PrepareSessionData` after the container is ready, on create and on every resume. It runs `sandbox.SessionDataBindScript`:
  1. create the folders;
  2. `mount --bind` onto `/sandbox/rootfs/astonish/session-data`, guarded by `/proc/mounts`.

  If the bind fails, the session start fails. There is no silent fallback.
- **Lifetime.**
  - **Pause:** the folder is kept across pause and idle pause (Kubernetes keeps the PVC folder; Docker keeps the volume).
  - **Delete:** it is removed together with the session's PVC folder or overlay volume.
  - **Never in the persisted upper:** the pause tar reads only `/var/astonish/overlay/upper`, and the upper holds only the empty mount point (with fuse-overlayfs's opaque marker `.wh..wh..opq`). So the folder is never in snapshots or environments, and a session started from an environment gets an empty folder.
- **Caveat.** On Docker, `resetUnusableChatOverlay` recreates the overlay volume, which drops the folder's content.
- **Guidance for projects.**
  - Store layer, overlay or image data and caches here.
  - Take the path from configuration, as Astonish does with `ASTONISH_SANDBOX_DIR`.
  - Make the repository (Makefile) able to recreate the content, because environments do not carry it.

  The agent is told about the folder in every Code Cloud turn.
- **Astonish inside a session.**
  - `make daemon` (or any target) in a checkout of this repository exports `ASTONISH_SANDBOX_DIR=/astonish/session-data/astonish` when `/astonish/session-data` exists, so the inner Astonish keeps its layers and uppers there.
  - Without the variable, an inner base-layer build, template build or snapshot fails before any step with a message naming the variable.
  - Environments do not carry the folder, so the inner `@base` is seeded again in each new session. That is a pull and a copy, not a build.
- **Default tools:** `ghcr.io/sap/astonish-sandbox-base` ships the default `@base` tools (see sandbox-backends.md §3.9). An inner Astonish's `@base` is therefore an image pull plus seed, and its default "Build Base Layer" saves without a build.

## Live previews

```
GET /api/code/sessions/{id}/ports
  └─ Backend.Exec: cat /proc/net/tcp /proc/net/tcp6
       └─ LISTEN sockets → drop reserved ports (SSH, VNC/Kasm, CDP, node/browser internals, <1024 except 80)
            └─ per port: registry.ExposePort + SubdomainRouter.RegisterTokenHost(<container>-<port>.<previewDomain>)
                 └─ {port, url, previewUrl = url + "__astonish_preview?t=<HMAC token>"}
```

- **Preview domain.** Loopback Studio hosts (`localhost`, `127.0.0.1`, `::1`) use `*.localhost` (browsers resolve it to loopback; no DNS needed). Other hosts use `*.preview.<host>`, which requires wildcard DNS and TLS in platform deployments.
- **Token gate.** The URL token (HMAC-SHA256 over session, host, user, expiry; process-random key; 10 min) is exchanged at `/__astonish_preview` for a host-only, HttpOnly, SameSite=Lax cookie (12 h, `Secure` on https), followed by a `302 /`. Every other request to a Code preview host must carry a cookie valid for that exact host and session; otherwise `403`. The preview cookie is stripped before proxying. HTTP and WebSockets (HMR) go through the existing subdomain proxy.
- **CSP.** `frame-src` allows the preview origins so the Preview tab can iframe them.
- **Proxied requests look local.** The preview proxy sends no `Forwarded`/`X-Forwarded-*`/`X-Real-Ip` headers upstream: the upstream is the session's own app over a loopback exec tunnel, and apps that trust loopback (an Astonish daemon run inside the session refuses any request carrying forwarding headers in no-auth mode) would otherwise reject the Preview.
- **Same-origin upstream.** The proxy sends `Host: 127.0.0.1:<port>`, so an `Origin` (and `Referer`) equal to the preview host itself is rewritten to `http://127.0.0.1:<port>`. Apps with Origin checks (CSRF guards; an Astonish daemon in the session accepts only local origins in no-auth mode) then accept requests from their own pages. Any other Origin is forwarded unchanged, so the app's cross-site checks still apply.
- **Framing.** Once Studio has listed a preview host (`GET …/ports`), its responses lose `X-Frame-Options` and any CSP `frame-ancestors`, and get `Content-Security-Policy: frame-ancestors <Studio origins>` (the requesting Studio origin; for loopback Studio the `localhost`, `127.0.0.1` and `[::1]` spellings on its port). Other CSP directives are kept. Apps that send `X-Frame-Options: SAMEORIGIN` (Astonish itself, many frameworks) therefore render in the Preview tab, while no other site can frame the preview. Hosts Studio has not listed since the daemon started keep the app's own headers.
- **Lifecycle.** Pause and delete unregister all preview hosts of the container.
- **Dedicated preview domain.** Without it, a non-loopback Studio logs a one-time warning and falls back to `preview.<studio-host>`. `ASTONISH_CODE_PREVIEW_DOMAIN` (for example `astonish-preview.example.com`) moves previews to `<container>-<port>.<domain>`. Use it on every non-loopback deployment: preview pages run untrusted code (agent output, npm dependencies), and `*.preview.<studio-host>` shares a site with Studio, so the browser sends Studio's SameSite cookies to same-site requests from those pages.
- **Terminal origin check.** The terminal WebSockets (`/api/code/sessions/{id}/terminal`, `/api/sandbox/terminal`) accept only upgrades without an `Origin` (CLI) or whose `Origin` host equals the Studio host; preview hosts are always refused. WebSocket upgrades are GET requests and skip the CSRF checks.
- **Revocation.** Tokens carry the issuing user and a per-session generation. Pause bumps the generation and Delete drops it (the hosts are gone); bumping invalidates every outstanding URL token and cookie, and close the pooled upstream connections. The exchange and error pages send `Referrer-Policy: no-referrer`.
- **Upstream connections.** One `http.Transport` per (session, port) pools the exec-tunnel connections with a 30 s idle timeout, so long keep-alive upstreams do not accumulate tunnels. Ports that stop listening are unregistered on the next scan.
- **Preview host classification.** `<label>-<port>.localhost`, `<label>-<port>.<configured domain>`, and `<label>-<port>.preview.<host>` only after this process has issued previews under that domain, so a Studio whose own hostname has that shape stays reachable.
- **Known gap.** Legacy, untokened subdomain registrations created by `SandboxExposePortHandler` keep their existing behavior (no Studio auth). Only Code hosts are token-gated in P1.

## GitHub connection (P2)

- **Device flow on the daemon.** `pkg/githubclient` implements the OAuth device flow plus the few REST calls P2 needs (user, orgs, create/get repo). Endpoints: `ASTONISH_GITHUB_URL` (default `https://github.com`), `ASTONISH_GITHUB_API_URL` (default `https://api.github.com`) for GHE or tests, and `ASTONISH_GITHUB_CLIENT_ID`. github.com works with no configuration: the public client ID of the "Astonish" OAuth App (`githubclient.DefaultClientID`, device flow enabled, no client secret, callback unused) is built in. GitHub Enterprise Server needs its own OAuth App, so a non-github.com host stays unconfigured until `ASTONISH_GITHUB_CLIENT_ID` is set; the variable also overrides the built-in ID. Scopes: `repo read:org`. Organizations that restrict third-party OAuth apps must approve the app before users can publish under them.
- **Token custody.** The token is stored as the bearer credential `astonish-internal:code-cloud-github` in the caller's personal credential store. The team store is used only in single-user (non-platform) mode when no personal store is wired; in platform mode there is no team fallback. Names with the reserved `store.InternalCredentialPrefix` (`astonish-internal:`) are daemon-only: the credential API (list, merged list, get, save, delete, publish, fork) hides or refuses them, the agent's credential tools never list or resolve them, `http_request` treats them as unknown, and placeholder expansion ignores them (the placeholder name pattern excludes `:` as well). The redactor still learns the value. The token is never returned to the browser and never enters a container.
- **Legacy entry.** Earlier builds stored the token as the ordinary credential `code-cloud-github`, which the browser and agent could read. On first read it is deleted, not migrated (a warning is logged), so users reconnect once and should revoke the old token.
- **Outbound only.** The daemon only calls GitHub; nothing calls back. Private deployments that can reach github.com but are not reachable from it work. No webhooks in P2.

### GitHub hosts and personal access tokens

- **Hosts.** A GitHub host is identified by its normalized web URL (`https://github.com`, `https://github.example.com:8443`; lowercase, no path, default ports dropped). The server's default host comes from `ASTONISH_GITHUB_*` and is the only one offering the OAuth device flow. Any other host is GitHub Enterprise Server style: REST API at `<web URL>/api/v3`, connected with a personal access token only.
- **Security.** Hosts must be `https://` (`ASTONISH_CODE_GITHUB_ALLOW_HTTP=1` also allows plain http, for test setups only; an http default host configured by the operator is trusted as is). Connecting a host other than the default one (`POST /api/code/github/connections` with a non-default `url`) is reserved for team/org admins (`RequireTeamAdmin`, `403` otherwise, checked before the host is contacted; personal mode: the owner); connecting the default host with a PAT stays open to everyone. The `clone_url` GitHub reports on import and publish must be on the connection's host, with no credentials in it (`codeValidCloneURL`; otherwise `502 GitHub returned an unexpected repository URL` and nothing is stored). Host-side git (push, fetch bundle, `ls-remote`) runs with `GIT_ALLOW_PROTOCOL=https` and `protocol.file.allow=never` (via `GIT_CONFIG_COUNT`), so no ext::, ssh or local transport can be reached; only the daemon's own bundle files are cloned with file allowed. `ASTONISH_CODE_GIT_ALLOW_FILE=1` allows `file://` clone URLs and remotes — test-only, used by the smoke harness's fake GitHub. The daemon logs a warning at startup when either test-only variable is set. Private and internal addresses are deliberately allowed for GitHub Enterprise hosts (internal GHE servers usually live there); limiting new hosts to admins is the control.
- **One connection per host and user**, each an internal personal credential: the default host keeps `astonish-internal:code-cloud-github` (existing sign-ins stay valid); other hosts use `astonish-internal:code-cloud-github@<web URL>`. Fields: `token`, `auth_url` (web URL), `token_url` (API URL), `username` (login), `scope` (`oauth` | `pat`). A PAT on the default host replaces an OAuth sign-in there and vice versa.
- **Projects remember their host** in `setup_state.gitHost` (set on import and publish; no schema change). Projects without it (created before) use the default host. Every operation on a project — checkout, align, push, pull, setup steps, Save as environment, refresh, publish jobs — resolves the caller's (or, in the refresh loop, the creator's) token for that host (`codeProjectToken`, `CodeGitHubTokenFromHost`); a missing connection is `428 Connect GitHub (<host>) first`. The project view and git status report `gitHost` so Studio connects the right host.
- **Studio.** Import and Publish have a *GitHub server* picker (the default host, connected hosts, "Add GitHub server…"). The connect card offers "Connect GitHub" (device flow, default host only) and "Use a personal access token instead"; for a new server it asks for the server URL and a token. The header's connect dialog uses the project's host.

## Pipelines (P2, P3)

One engine (`pkg/api/code_pipeline.go`) runs every background job; `store.CodePipeline(kind)` gives the step order and `publish_state.kind` the kind. Jobs are detached from the request, one per project via an in-process registry. Every step transition is persisted to `publish_state`; the UI polls `GET /api/code/projects/{id}`, which returns the steps in pipeline order. No new SSE events.

| Kind | Started by | Steps |
|---|---|---|
| `publish` | Publish to GitHub | create_repo → push → snapshot (origin session) → prove → publish |
| `environment` | Save as environment (session header) | snapshot → prove → publish |
| `rebuild` | — (removed) | legacy rows only: fetch → codify → build → capture → prove → publish |

| Step | What it does |
|---|---|
| `create_repo` | `GetRepo` must 404 (an existing repo is refused); `CreateRepo` under the user or org; records URLs and default branch |
| `push` | Container commit + bundle → host push (see Git transport); records the commit SHA |
| `snapshot` | Snapshots the saved session (`snapshotSessionId`, else the origin session for publish) as the target version — see [Environments (snapshots)](#environments-snapshots). Persists template `code-<slug>-env-v<N>` (+ `AliasLayer` on Docker) and writes the `CodeEnvVersion` (status building, chain = session lower chain + layer, commit = default-branch tip). A secret value in a file fails the step with the paths |
| `prove` | `envbuilder.ProveSnapshot` in a fresh session from the chain: Docker (when the backend supports it), project secrets pushed (see Project secrets), then `makefile: N targets` or `no Makefile` in the proof log. No target is run and no ports are scanned. Project problems are warnings; only infrastructure errors fail. Secret values are scrubbed |
| `publish` | Env version → proven; the previous current version → superseded; project `current_env = N`, status ready; then env GC |
| `fetch`, `sync`, `codify`, `build`, `capture` | Legacy: rendered for old rows; running one fails with "this step was removed … save again" |

**Resume.** Outputs that live only in the job's memory are declared per step (`codeStepNeeds`): prove needs the snapshot. A run (or a retry) starts at the first step that is not done and moves back to the earliest producer of any output a later step needs; every step from there runs. So a prove failure snapshots again, a new layer is always proven before it is published, and resuming at `publish` snapshots nothing. Persisted steps (create_repo, publish) never force earlier reruns.

A failed step marks the project failed with the step's log tail and error. **Retry** resets the failed step and the later ones and resumes by the rule above; publish retries need the origin session running; environment retries snapshot the saved session again, so it must still be running.

- **Job registry.** `codeJobStart(id, parent)` creates the job's cancellable context and registers it atomically, before any state is written (Retry and Save register before resetting steps), so a Cancel arriving at job start is never lost. A cancelled job ends with `Cancelled` and no step left `running`.
- **Final writes** (step state, env version failed) use a context that is never cancelled, so cancellation cannot drop them.
- **Authorization.** Retry is creator-only; Cancel, Delete and Check allow the creator or a team admin; Save as environment is allowed for the owner of the saved session; a project without a creator is admin-only.
- **Names.** The owner must be a valid GitHub login and is path-escaped in API calls. The project slug is derived from owner and name; when it collides with a different repository a numeric suffix (`-2` … `-9`) is added (shared by publish and import).

## Import and setup steps (P3)

**Import** is connect-only. `POST /api/code/projects/import` resolves the repository, fetches the requested (else default) branch as a bundle **on the host** and computes a **repo map** from it (`pkg/api/code_repomap.go`, `codeRepoMapFromFiles`): file count; manifests (`package.json`, `go.mod`, `pyproject.toml`/`requirements.txt`/`Pipfile`, `Cargo.toml`, `pom.xml`/`build.gradle(.kts)`, `Gemfile`, `composer.json`, `*.csproj`) with their directories, skipping `node_modules/`, `vendor/`, `.git/`, `dist/`; workspace markers (npm/pnpm workspaces, `go.work`, Cargo members, nx/turbo/lerna); root compose services; CI files; whether `AGENTS.md` and a legacy `.astonish/env.yaml` / start script exist; languages; web hints (packages with `dev`/`start`/`serve` scripts, compose services with ports). Shape: `docs` (no manifests and no source files), `single` (≤ 1 manifest directory per ecosystem, no workspaces) or `multi`. Lists are capped at 200. Nothing is run; a fetch failure records the error on the map and the import still succeeds. Legacy imports left `failed` or orphaned `publishing` by the removed onboarding pipeline are rewritten to `ready` on read (`codeNormalizeLegacyProject`).

**Setup steps** are optional and redoable; each runs in its own personal chat session (`POST …/setup/{step}`), approvals on as usual and with no overall time limit. Only the **understand** step works on its own branch `astonish/understand-<session id prefix>` (AGENTS.md is a code change and travels by pull request). The environment and preview steps stay on the default branch checkout and never change the repository; the agent may create a Makefile in the workspace, which is never committed by Astonish. Starting a step also refreshes the repo map from the default branch tip. The step table is typed (`store.CodeSetupStepID`) so later steps (engineering standards, reviews) can be added.

| Step | Advice | Done when (checked by Astonish) |
|---|---|---|
| `understand` — Understand the project | recommended without `AGENTS.md`, else optional | `AGENTS.md` is tracked and committed in the session checkout |
| `environment` — Set up the environment | optional for docs; else recommended | the environment pipeline proved a new Env from that session's snapshot |
| `preview` — Live preview | not needed for docs; recommended with web hints; else optional | a user port listens in the session (`codeScanPorts`) — typically a Makefile target run with `make_run` |

The former `checks` and `refresh` steps are removed: their stored state decodes, but the view lists only the three steps and starting them is a 400. Without a repo map every step is optional. The view derives `done` for environment (an env exists) without rewriting stored state. A failed check stores its message as the step note and the step stays `in_progress`; a failed environment build leaves the step in progress with the error on the project page.

- **Context.** For a step session the chat handler appends `CodeCloudSetupContext` to `CodeCloudSystemContext`: the step title, the repo map as YAML, step instructions (environment: get the project working the way the user wants — projects differ, some need nothing installed — plan with `setup_checklist`, read the repository's Makefile and summarise its main targets, or — when there is none — create one in the workspace with build, test and dev/run (0.0.0.0, a fixed port) targets each with a `## description`, never committing it and proposing changes to an existing one instead of editing silently; suggest targets to pin; declare needed credentials with `project_secret_declare`, never write secret values into files, and note that uncommitted tracked changes are not kept and Save snapshots the container except /tmp, caches, logs and history) and "ask the user instead of guessing; there is no time limit".
- **Hand-over, not auto-save.** The agent does the work and verifies it, then stops and asks the user to test it and click **Save as environment**. It never commits, pushes or switches branches itself: step sessions get no `git_push` or `git_create_pr` tool (`git_pull` stays) and no save tool. Save snapshots the session; the repository is not changed.
- **Tools.** Daemon-side, only in step sessions: `setup_step_complete` (runs the check), `environment_status` (current env, the last/running pipeline with each step's status, error and log tail) and, in the environment step, `project_secret_declare` (see Project secrets) so the agent can follow a save the user started. The session header's single Save as environment button opens the Save dialog and is replaced by live progress ("Saving snapshot · building Env vM — <step>") while the save runs; a failed save shows the failed step's error (e.g. the file holding a secret) in a one-line notice under the header. Other step sessions get Mark step done in the header ("Step done" once complete); its "not done yet" reason uses the same notice. There is no separate setup banner.
- **Docker.** Opt-in per project, never in `@base`: the engine is ~200 MB, works only on backends with nested-Docker support, and almost no chat, fleet or bot session needs it.
  - The repo map records Docker use (`dockerHints`: Dockerfiles, compose files, Docker SDKs in root manifests). When the backend supports nested Docker (`sandbox.SupportsNestedDocker`, see sandbox-backends §3.7.1) the step context tells the agent to ask the user whether the environment must run containers itself; if yes it calls `enable_docker` (the engine is installed into this session and therefore into its snapshot) and adds Makefile targets that assume Docker is already running — images are not saved, so a target the user runs pulls or builds them. If no, services are installed natively. On other backends the context says Docker is not available.
  - `enable_docker` (every project-bound Code Cloud session; also `POST /api/code/sessions/{id}/docker`, owner only) calls `PrepareNestedDocker`, runs `envbuilder.DockerInstallScript()` (Docker's apt repository only — `docker-ce`, `containerd.io`, `docker-buildx-plugin`, `docker-compose-plugin`; an existing Docker without buildx/compose, e.g. Debian's `docker.io`, is replaced. There is no fallback: if `download.docker.com` is unreachable or the install fails, it fails with "Docker's package repository (download.docker.com) is unreachable from this session. Docker was not installed. …". It ends by checking `docker buildx version` and `docker compose version`) and `astonish-dockerd-up`, then reports `docker info`'s version. It never commits, pushes or saves. On an unsupported backend it returns "this sandbox backend cannot run Docker".
  - Each session's `/var/lib/docker` is its own volume outside the overlay, so **images are never snapshotted**: a Makefile target pulls or builds them in each session, keeping environments small and secret-free.
  - New sessions and proofs run `astonish-dockerd-up` (when the environment installed it) on start; the Docker data volume is outside the overlay, so snapshots never contain images. On unsupported backends the proof skips Docker.
  - Project sessions: `codeProvision` calls `PrepareNestedDocker` on every create/resume, and bootstrap runs `astonish-dockerd-up` (a no-op unless the environment installed it)  as the startup `docker` step and on resume.
- **Environment pipeline.** `snapshot → prove → publish` saves the session as Env v(max+1). Publishing marks the environment step done when its session is the one the job snapshotted.

## Background processes

Each tool call in a Code Cloud session is a one-off `docker exec astonish node` that exits after one reply, so an in-memory process table (and PTY children) cannot outlive it. Inside sandboxes `astonish node` therefore enables a file-backed process manager (`pkg/tools/process_detached.go`, `tools.EnableDetachedProcesses("/tmp/astonish-proc")`; local code mode keeps its in-memory `ProcessManager`):

- A background `shell_command` creates `/tmp/astonish-proc/<id>/` with `meta.json`, `out.log` (stdout+stderr), `stdin` (a FIFO) and, when the command ends, `exit`. It starts an `sh` wrapper with `Setsid` (its own process group, no terminal) that is never waited on, so it survives the node process.
- `process_read`, `process_write`, `process_list` and `process_kill` work on those files from any later tool call. `process_kill` sends TERM to the group, then KILL after 5 s.
- Foreground commands still run in the PTY. The daemon's per-call deadline for `shell_command` is the command's `timeout` + 60 s (capped at 3660 s) when that exceeds the 5-minute default; managed runs take the smaller of that and their run deadline.
- Entries live until the container is removed; environment builds scrub `/tmp/astonish-*`, so they are never captured.

## Services

Long-running processes (servers, web UIs, dev servers, watchers, databases) are named **services**, managed by `/usr/local/bin/astonish-service`, a POSIX shell helper that `codeProvision` pushes into every session (idempotent). State lives in `/tmp/astonish-proc/services/<name>/` (`cmd`, `cwd`, `port`, `started`, `pid`, `exit`, `stopped`, `out.log` capped at 5 MiB).

- Commands: `start <name> [--port N] [--cwd DIR] [--target T] -- <cmd>` (no-op when running; `setsid` process group), `stop <name>` (TERM the group, KILL after 8 s, mark stopped), `restart <name>`, `list --json`, `logs <name> [--tail N]`. Names match `^[a-z0-9][a-z0-9-]{0,31}$`. `mark-resume` / `resume` record and relaunch running make targets across pause/resume; `list --json` reports `target`, `kind: "make"` and `finishedAt`.
- Routes (session owner only): `GET /api/code/sessions/{id}/services`, `POST …/services {name, command, cwd?, port?}`, `POST …/services/{name}/{start|stop|restart}`, `GET …/services/{name}/logs?tail=` (≤ 2000). They run the helper through `Backend.Exec`; output is scrubbed of the GitHub token.
- Agent tools for project sessions: `service_start`, `service_list`, `service_stop`, `service_restart`, `service_logs`. Instructions tell the agent to use `service_start` for every long-running process (never `nohup`/`&`) and to run project tasks through `make_targets` / `make_run`. Save as environment stops the session's running services before the snapshot and restarts them after.
- Studio: the session panel's **Services** tab lists every Makefile target (pin star, name, description, task ✓/✗ with duration or running with uptime and port; Run, or Stop/Restart while running; Logs once run), then "Other services" (helper services without a target) with Restart, Stop/Start and Logs, polling every 3 s. States: loading, load error with Retry, No Makefile, Makefile without targets, populated.

## Project resources

A project's `resources {memoryMiB, cpus}` (team Ent `code_project.resources`, JSON; zero = the daemon default) sizes every session bound to it and its environment builds.

- `PUT /api/code/projects/{id}/resources` (any team member) validates against the host (`SessionResizer.HostCapacity`): memory 1024 MiB … min(host − 512, 65536) MiB in 256 MiB steps, CPUs 1 … host CPUs. It persists the value, then for every bound session sets the pool override (`sandbox.SetPoolSessionLimits`) and, when the backend supports live resize, calls `UpdateSessionLimits`. Response: `{project, applied, failed, liveResize}`.
- `codeProvision` sets the override before creating the client and re-applies it to a resumed container. `envOptions` passes the same limits to builder and prover sessions.
- The project view carries `resources {memoryMiB, cpus, defaultMemoryMiB, defaultCpus, maxMemoryMiB, maxCpus, liveResize}` (host capacity cached for 60 s). Studio's project page has a **Resources** card; without live resize it says changes apply to new sessions.

## Setup checklist

Environment step sessions get a `setup_checklist` tool. The agent calls it with `items` (the concrete steps it plans: toolchain versions, the project's own Make/CLI setup commands such as `make build-all` or `astonish setup`, one item per service with its port), asks the user with `ask_user` whether the list is right, applies corrections, then marks each item `running` and `done`/`failed`/`skipped` with a note.

- The checklist is an `agent.PlanSnapshot` with plan_id `setup-checklist-<session>`, an increasing sequence and `document.lifecycle` `executing` (`completed` when every item is done or skipped), so Studio renders it with the plan checklist widget and hides Approve. It is a progress view, never an execution gate.
- It is stored under its own session state key `astonish_setup_checklist`, never `astonish_plan_snapshot`: the plan runtime never sees it, and `sessionPlanSnapshot`'s history fallback skips `setup-checklist-*` ids.
- Live: each change is emitted as `subtask_progress` with `event_type: plan_snapshot`. Restore: `projectSessionMessages` overlays the latest stored checklist with `overlayPlanSnapshot`. Both come from the same stored snapshot.

Test-only routes for the smoke harness — `POST /api/code/sessions/{id}/_tool` (one node tool call) and `POST …/_checklist` (apply checklist args) — are registered only when `ASTONISH_CODE_TEST_ROUTES=1`.

## Git transport (P2)

- Inside the origin container Astonish (not the agent) runs `git init`/`add`/`commit` with no credentials, writing a default `.gitignore` (node_modules, .codegraph, dist, build, .venv, __pycache__, *.log, .env*, keeping .env.example) when none exists. Publishing is refused if a `.env*` file would be committed.
- It writes `git bundle create /tmp/astonish-publish.bundle HEAD main`; the daemon pulls it with `Backend.PullFile` into a 0700 temp dir.
- The daemon clones the bundle bare into another 0700 temp dir and pushes `main` with an ephemeral `GIT_ASKPASS` script; the token is only in that git child's environment — never in a URL, git config, argv or logs, and it is scrubbed from errors. `git` must be installed on the daemon host.
- This matches the planned secret sidecar/proxy direction: containers never hold credentials.

## Environments (snapshots)

An environment is a snapshot of a working session, not a recipe replayed in a clean container. Real setups (isolated config dirs, signing keys, cgroup quirks, toolchains installed by hand) rarely replay cleanly, and dependencies are already part of the project's own engineering; so whatever the user and the agent got working in a session is what new sessions start from. Nothing about the project type is assumed: text-only repositories save just as well.

- **Capture** (`sandbox.SessionSnapshotter`, optional backend interface; Docker implements it in `pkg/sandbox/docker/snapshot.go`): the session's overlay upper is captured into a content-addressed layer (`captureUpperToHost` with `--exclude` args) while the session keeps running. `sandbox.DefaultSnapshotExcludes` keeps run state and noise out: `tmp`, `var/tmp`, `run`, `root/.cache`, `var/cache/apt`, `var/lib/apt/lists`, `var/log`, shell and REPL histories, and the secrets profile hook. Excludes are validated (`^[A-Za-z0-9._/-]+$`, no `..`). `SaveSessionAsTemplate` is unchanged for its other callers.
- **Secret scan.** Before capture the upper is scanned (fixed-string `grep -rIlF`, `.git` skipped) for every forbidden value: the GitHub token and every project secret value that resolves for the saving user (multi-line values line by line). The patterns travel on stdin into a private temp file, never in argv. A hit fails with `sandbox.SnapshotSecretError` listing up to 5 paths and never the value: "secret value found in: /opt/leak.txt — remove it (secrets are injected at session start)". Keeping data out of the container is the engineer's job; this is a safety net.
- **Size preview.** `SnapshotSize` (`du` of the upper minus the excludes) feeds the Save dialog together with uncommitted tracked changes (`git status --porcelain --untracked-files=no`) and running services.
- **Chain.** The new layer goes on top of the saved session's own lower chain: its bound env version's chain, else the base chain. Saving from a session on Env v1 gives Env v2 = Env v1's chain + layer. Layers are never squashed.
- **Services** managed by `astonish-service` are stopped before the capture and restarted afterwards (the session container itself is never stopped or paused). Nested Docker data lives on a separate volume and is never captured.
- **Commit.** The version records the default-branch tip at save time (`git ls-remote`, falling back to the session's `HEAD`).
- **Proof** (`envbuilder.ProveSnapshot`): fresh session `envp-*` from the chain → nested Docker when supported (`PrepareNestedDocker` + `astonish-dockerd-up`; failures are warnings) → project secrets pushed → `makefile: N targets` (via `make -pRrq`) or `no Makefile` logged → destroy. Nothing is run and no ports are scanned. Only infrastructure errors (cannot boot or exec) fail the proof.
- **No start script.** The start script was removed: Makefile targets are the runnable tasks (see [Makefile targets](#makefile-targets)). Old environment versions that carry a start script in the recipe dir still boot; the file is ignored.
- **Sessions.** New project sessions align their checkout to the default-branch tip (`git checkout -q -f -B <branch> origin/<branch>` from a host-fetched bundle): tracked files are replaced, untracked and ignored files (node_modules, build output) from the snapshot stay. Uncommitted tracked changes in the saved session are therefore not kept. Resume never aligns.
- **Backends.** Docker and Kubernetes. OpenShell returns `sandbox.ErrSnapshotUnsupported` ("saving a session as an environment is not supported on this sandbox backend"); the preview reports `supported: false`.
- **Kubernetes capture** (`pkg/sandbox/k8s/snapshot.go`). Session pods mount the layers PVC read-only, so a session can never write shared layers. The size and secret-scan scripts are the Docker ones (`pkg/sandbox/snapshot_scripts.go`), run in the session pod's outer container. The capture streams `tar` of `/var/astonish/overlay/upper` (minus the excludes) out of the session pod, through the API (which hashes it), into a short-lived `astn-layer-writer-*` pod (`astonish.io/type=layer-writer`, sandbox image, layers PVC read-write, `activeDeadlineSeconds` 2 h, deleted afterwards). The writer extracts into `__staging-<writer pod>-1` and renames it to `/mnt/astonish-layers/<sha256>` (an existing layer with that hash is reused). The GC reconciler skips staging directories of running writer pods. The session keeps running.
- **Legacy.** Environment versions built from recipes keep booting from their chains; their rows keep `env_yaml_hash`. `envbuilder.Build`, the recipe schema, detection, lockfile rebuilds and Rebuild are removed.

## Project sessions (P2)

- `POST /api/code/projects/{id}/sessions` creates the chat session and a `project` binding pinned to `current_env`. `codeSandboxSelection` checks the binding first and uses the proven env's layer chain instead of the team-template/base chain; standalone sessions are unchanged. It fails closed: when a bound session's Env vN is missing, not proven or has an empty chain (or the store errors), session creation/resume fails with `project environment Env vN is not available` instead of booting the default template.
- After provisioning, the daemon fetches the default branch (askpass), bundles it, pushes the bundle into the container and aligns the checkout with `git checkout -f -B` (best effort; untracked and ignored files stay), then starts Docker; nothing else runs. No install step runs: dependencies come from the snapshot.
- Running sessions keep the version they started on. The origin session keeps its own container (binding role `origin`, env version 0).

## Refresh (P3)

The daemon records each project's default-branch tip by polling; nothing calls back from GitHub, and nothing is rebuilt.

- **Loop.** `pkg/daemon/code_cloud_refresh.go` runs every `ASTONISH_CODE_REFRESH_INTERVAL` (Go duration, default `5m`; `0` disables; minimum `5s`; first tick ≤ 20 s after start; ticks never overlap). Not started in API daemon mode. It walks every active org and team like `MultiTenantScheduler`, putting the team's stores and tenant identity on the context, and calls `api.CodeCloudRefreshTeam`.
- **Per project** (idle ones only, using the **creator's** stored GitHub token; projects without one are skipped): projects with an environment (ready, or failed with a current env) → `codeRefreshProject`.
- **`codeRefreshProject`**: `git ls-remote` of the default branch on the host (askpass, token scrubbed) → records `remote_sha` and `checked_at`. It never starts a job. The project view reports `behind` when `remote_sha` differs from the current env's commit; Studio shows "Default branch has moved since Env vN. New sessions use the latest code; save a new environment if dependencies changed." New sessions align their checkout to the tip anyway.
- **Session start** also runs a non-blocking check of the project (2 min budget). `POST …/check` runs one immediately.

## Project secrets (P3)

The code under test often needs credentials (an OAuth service key, an API key, a database password, a credentials file). A project declares them; it never stores values.

- **Declarations** (`code_projects.secret_requirements`): `{name, type, description, required, env: [{var, field}], files: [{path, field, mode}]}`. Validation (`codeValidateSecretRequirements`): name `^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$` and not internal; type api_key, bearer, basic, password, oauth_client_credentials or raw_content; fields must belong to the type (`value`; `token`; `username`/`password`; `client_id`/`client_secret`/`token_url`/`scope`/`auth_url`; `content`); env vars `^[A-Za-z_][A-Za-z0-9_]*$` except PATH, HOME, SHELL, USER, BASH_ENV, ENV, PROMPT_COMMAND, NODE_OPTIONS, PYTHONSTARTUP, PYTHONPATH, PERL5OPT, RUBYOPT and every `LD_*` or `GIT_*` variable (`codeSecretVarDenied`: they change how shells, interpreters, the loader or git start); file paths absolute or `~/…`, no `..`, outside the checkout and `/run/astonish`, `/proc`, `/sys`, `/dev`; mode octal ≤ 0644 (default 0600); at least one target; ≤ 32 requirements; no duplicate vars or paths.
- **Resolution** per user, like every runtime credential: the caller's personal credential of that name overrides the team's; a team credential satisfies the requirement only when no complete personal one exists. A credential missing an injected field counts as missing. Nothing is cached. Code Cloud only reads the team store and never writes to it.
- **Trust model for team credentials.** Any team member may declare a requirement and start a session, so any member can receive (and read inside their own container) the value of a team credential named by a requirement. This is intended and matches every other runtime use of credentials: chat tools, MCP env placeholders and apps resolve personal first, then team, for any member (`effectiveMergedCredentialStore`). Team credentials are a shared resource for the team's work; revealing a value in the Credentials UI stays admin-only, but running code with it is not. Keep credentials that members must not use out of the team store (personal or org-admin–managed services instead).
- **Gate.** Project session create, setup-step start and resume of a project session return `412 {error: "Provide the required secrets in Project settings", missingSecrets}`. Standalone sessions are never gated. Studio disables New session and setup Start with "Provide N required secret(s): …".
- **Provide.** `PUT …/secrets/{name}/value` stores the caller's personal credential of the declared type (the same store as Settings → Credentials; `codeProvideStore` never returns the team store in platform mode — without a personal store the request is `409`; only the single-user local store outside platform mode serves as both) and re-pushes it only into the caller's own sessions of the project: bindings of other users and bindings with no recorded user are skipped. It never returns the value; no route or tool does. Store failures are logged and answered with a generic message ("Could not save the credential", "Could not save the secret requirements"), never the raw error.
- **Push-only delivery** (`codePushSessionSecrets`, at the end of every `codeProvision` of a project session, so resumes and changed values are current): mount tmpfs at `/run/astonish` (mode 0700, 8 MiB) when possible, else warn and use the container filesystem; write `/run/astonish/secrets.env` (0600, `export K='v'` lines); write files under `/run/astonish/files/` and symlink their declared paths; write `/etc/profile.d/zz-astonish-secrets.sh` (login shells source the env file). Values travel only through the backend's file push — never `SessionSpec.Env`, `docker run -e`, an Exec argv or the node tool protocol — so `docker inspect` and session metadata never show them. `astonish node` reloads the env file before every tool call (`tools.SetProjectEnv`, added to foreground and background commands), and `astonish-service` sources it for services. Optional secrets that do not resolve are skipped; with no secrets the files are removed.
- **Snapshots never contain secrets**: every value that resolves for the saving user (and the GitHub token) is on the snapshot's forbidden list, so Save fails naming the files that hold one (see Environments). The secrets profile hook is excluded and `/run/astonish` is run state (`run` is excluded). **Provers** get the secrets the saving user resolves, and their values are scrubbed from proof logs.
- **Redaction.** The pushed values (label `code-secret/<name>/<field>`, multi-line values also per line) are registered on the chat redactor through `StudioChatRuntimeRequest.Secrets`; after a daemon restart the first turn re-pushes to recover them.
- **Audit.** Each injected target is logged with `fleet.LogInjectionAudit` (`plan_key code:<project>`, secret name, `env`/`file`, target) without values.
- **Agent.** `project_secret_declare` (environment step) declares or replaces a requirement; it accepts no values. The instructions tell the agent never to write values into files or the repository (a save fails if one is found) and to ask the user to provide them in Project settings → Required secrets.
- **Limits.** Code running in the container can read the pushed values (they are its environment). Kubernetes and OpenShell may not allow the tmpfs mount; the files then live on the container filesystem, under the excluded `run` directory, so snapshots do not capture them.

## Environment GC (P3)

- **Retention** (after every successful publish, best effort, never fails it): keep the current version, building versions, the 2 newest of the other proven and superseded versions (counted together, so a proven version that was never published is not kept forever), and any version a project session that still exists is pinned to (unknown session state counts as in use). Older proven and superseded versions and failed versions are deleted.
- **Delete order** per version (`codeDeleteEnvTemplate`): template row (`deleteTemplateRowWith`, the generalised core of `deleteTeamTemplateState`) → release the layer reference → remove the layer bytes and row only once nothing references the layer (`reclaimLayerBytes`) → on Docker, remove the `code-…-env-vN` alias symlink (never the content-addressed layer) → delete the env-version row. A layer another template still references is never removed.
- **Project delete** removes every env template the same way before deleting the project; a failure keeps the project so the delete can be retried.
- `deleteTeamTemplateState` (team-default template) keeps its behaviour as a wrapper.

## Git sync (P2)

One repository view is shared by the terminal, the agent and the session header; pushes and pulls are mediated by the daemon (`pkg/api/code_sync.go`) because containers hold no GitHub credentials.

- **Link** (idempotent, on every git status/push/pull): sets `origin` to the project's token-free clone URL, a default commit identity when none is set, a `pre-push` hook refusing raw pushes to `origin`, and `.git/astonish-credential` as the only `credential.helper`. The helper answers every credential request with a hint ("use Push / Pull in the session header, or ask the agent") and `quit=1`, so raw `git push`/`pull`/`fetch` in the terminal stop with that message instead of prompting. Nothing is committed; no secret is written.
- **Push** (`POST /api/code/sessions/{id}/git/push {message?}`, agent tool `git_push`): commit pending changes (refusing `.env*`), bundle the current branch in the container, `PullFile` it, push from the daemon with the askpass helper (no force), then `git update-ref refs/remotes/origin/<branch>` in the container so `git status` in the terminal shows the same ahead/behind.
- **Pull** (`POST …/git/pull`, agent tool `git_pull`): the daemon fetches the branch, bundles it, `PushFile`s it, and the container fetches it into `refs/remotes/origin/<branch>` and fast-forwards. Divergence leaves `origin/<branch>` updated with a hint to merge in the terminal.
- **Status** (`GET …/git`): `{linked, repoUrl, branch, head, ahead, behind, dirty, tracking, message}` computed from the container checkout; the first call on an untracked checkout fetches once to learn the remote state. Sync conflicts return 409 with the status and a message.
- GitHub rejecting the stored token clears it and returns **428** `Connect GitHub first` (not 401, which Studio treats as its own session expiring); the header then opens the device-flow card and retries.
- **Pull request** (`POST /api/code/sessions/{id}/git/pr {title?, body?, base?, draft?}`, agent tool `git_create_pr`; `GET …/git/pr` returns `{pr}` for the current branch, `null` when none): refused (`409`) on the default branch or a detached HEAD; otherwise pushes the branch when it is dirty, ahead or untracked (dirty changes are committed with the title), then returns the open PR whose head is that branch (`200`, `created:false`) or opens one with the caller's token for the project's host (`201`, `created:true`; title defaults to the last commit subject, base to the default branch). GitHub 403/404 → `403` with a message about the token or organization policy; 422 → `409`; 401 drops the stored connection → `428 Connect GitHub`. **Authorization:** only the session owner (`getCodeSessionMeta`; anyone else, including other team members, gets `404` and GitHub is never called); the repository is the bound project's owner/name, never taken from the request; the head is the container's checked-out branch; GitHub applies the caller's own permissions. Standalone sessions get `409 Publish this session to GitHub first`. Setup-step sessions do not get `git_create_pr`. Studio: the header shows **Create PR** next to Push on a non-default branch (dialog: title prefilled from the last commit, description, base, draft) and, once a PR is open, a `#N` link to it (looked up again on every visit).
- `git_push`/`git_pull`/`git_create_pr` are daemon-side native tools added to Code Cloud chat turns (`StudioChatRuntimeRequest.NativeTools`). `CodeCloudSystemContext` tells the agent to use them, never shell `git push`, and to point at Publish to GitHub for unpublished sessions instead of asking for a repository.
- A per-session mutex serialises link/push/pull/status.

## Source control tab

The sandbox panel's **Git** tab (`web/src/code/GitPane.tsx`, `pkg/api/code_scm.go`) is a VS Code–style view of the same checkout the terminal and agent use; it runs plain git in the container with no credentials, so it works for standalone and project sessions alike.

- `GET …/git/changes` (`{repo, branch, head, changes:[{path, origPath?, index, worktree}]}`, porcelain v1 `-z`, untracked files listed individually), `GET …/git/diff?path=&staged=0|1` (unified diff, untracked files against `/dev/null`, 512 KiB cap), `GET …/git/log?limit=`, `GET …/git/show?rev=<hex>`, `GET …/git/branches`.
- `POST …/git/stage|unstage {paths|all}`, `POST …/git/discard {paths}` (tracked → restore from index, untracked → `git clean`; the UI confirms), `POST …/git/commit {message, all?, amend?}` (with nothing staged it commits everything; refuses `.env*`; default identity when none set), `POST …/git/checkout {branch, create?}`, `POST …/git/init`. Writes take the per-session git lock and return the fresh change list; git failures are `409` with git's message.
- Paths go through `codeWorkspacePath` and are quoted after `--`; revisions must be hex; branch names are validated with `git check-ref-format`.
- Push/Pull stay in the header (daemon-mediated, see Git sync); the Git tab and the header refresh each other after changes, after agent turns and every 10–15 s while visible.

## Isolation invariants

- One container per session; a session's terminal, files, ports and previews resolve only through that session ID after the owner check.
- Preview cookies are host-only and bound to one session: session B's cookie is rejected on session A's host.
- File paths are workspace-relative and traversal is rejected before any exec.
- Every registry access is tenant-scoped (never the unscoped registry).
- File browser paths are resolved with `realpath` inside the container; anything that resolves outside the workspace (including through symlinks) is refused.
- MCP servers are routed into the session container with credentials withheld: a server whose env references stored credentials (`{{CREDENTIAL:...}}`) or carries a non-empty value under a secret-looking key (`*TOKEN*`, `*SECRET*`, `*PASSWORD*`, `*API_KEY*`, `*_KEY`, `*AUTH*`, …) refuses to start in Code Cloud, because the container runs agent-written code without per-tool authorization. Servers without credentials (codegraph) are unaffected. The key heuristic is best effort; secrets under innocuous names are not detected.

## Process runs (P4a)

A process run carries one request through a **process pack**: a team of agents (roles), the kinds of work items they own, the rules that govern the board and the Orchestrator's playbook. Everything about the team and the steps is data. No Go or TypeScript code names a role, an item kind, a track or a flag; the engine, the driver, the tools and the UI read them from the run's frozen pack, so later phases can customize the team and the process without code changes.

- **Engine** (`pkg/process`): pure Go, no model. Pack schema and validation (`pack.go`), the run and its board (`machine.go`, `items.go`) and a generic rule evaluator (`rules.go`).
- **Orchestrator**: an AI agent turn in the session the user opened (the *main session*). It acts only through rule-checked tools (`pkg/api/code_process_tools.go`).
- **Roles**: each works in its own hidden, persistent session (`pkg/api/code_process_roles.go`).
- **Driver** (`pkg/api/code_process.go`): starts role turns for pending handoffs, applies their reports and wakes the Orchestrator when there is something to decide. HTTP and the view are in `code_process_http.go`.
- **Engine**: the driver loop, lease, interrupts, progress sampling, recovery helpers and the tool operations live in the shared, domain-neutral `pkg/agentteam` (see [agent-teams.md](agent-teams.md)); `pkg/api/code_team_adapter.go` is the Code Cloud adapter (storage on the binding, role sessions, git progress, PR delivery).

```
user ──▶ Orchestrator turn (main session, process tools)
           │ create items / assign ── checked by the pack rules
           ▼
       driver (lease) ── roles without the exclusive capability run in parallel
           │                       role session (hidden, aliased to the main container)
           │                       … role_report{done|blocked|findings}
           ▼
       board updated → next Orchestrator turn → … → deliver (deliver_requires) → PR
```

### The pack (schema 2)

A pack is YAML parsed with unknown fields rejected. Validation errors name the field path (`rules[2].needs[0]: unknown kind "spec"`).

| Section | Fields |
|---|---|
| Header | `schema: 2`, `id`, `name`, `version`, `description`, `max_loops` (default 3) |
| `roles` | `id`, `name`, `description`, `instructions`, optional `model` (per-request model override), `capabilities` (e.g. `writes_code`), `owns_docs` (bare file names), `tool_groups` (stored for a later phase; empty = the default Code Cloud tools) |
| `kinds` | `id`, `label`, `prefix` (2–6 capitals; item ids are `<prefix>-<n>`), exactly one of `owner` (a role) and `clarification` (owner chosen per item), optional `produces` (a document), `work` (code work), `review` |
| `findings_kind`, `blocked_kind` | The kind created for each review finding, and the clarification kind created for each question of a blocked role |
| `flags` | Request properties the classifier detects, each with a description (e.g. `touches_ui`) |
| `tracks` | Request classes, each with a description |
| `rules` | Entries of the generic rule types below |
| `playbook` | The Orchestrator's guidance; `{{roles}}`, `{{kinds}}` and `{{rules}}` are rendered from the pack |

Generic rule types (`process.CheckAssign`, `process.CheckDeliver`). A refusal is a `RuleError{rule: "rules[<i>].<type>" | "board", reason}`; the reason is the rule's `reason` followed by the generated detail.

| Type | Parameters | Check | Example refusal |
|---|---|---|---|
| `requires` | `kind`, `needs`, `when_flag?`, `unless_kind?`, `satisfied_by_prior` | An item of `kind` cannot be assigned until an item of each needed kind is done in this run (or, with `satisfied_by_prior`, in an earlier delivery). Skipped when `when_flag` is unset, or for items descending from an `unless_kind` item | "No development work without a requirement. (CODE-1 needs Requirements (REQ) done first: there is no REQ item yet)" |
| `owner` | — | An item goes only to its owner role | "REQ-1 belongs to Product Owner, not Developer" |
| `blocked_parent` | — | No assignment while the item has open clarifications | "CODE-1 is waiting on CLAR-2" |
| `exclusive` | `capability` | At most one role with the capability works at a time (checked on assign and on start) | "QA Engineer cannot start while Developer is working (only one writes_code role at a time)" |
| `loop_limit` | `kind`, `max?` | Reviews may send a work item back at most `max` (default `max_loops`) times | "CODE-1 has been sent back 4 times (limit 3); ask the user how to proceed" |
| `interrupt_limit` | `kind?`, `max?` (default 2) | The Orchestrator may interrupt an item's handoffs (`process_interrupt`) at most `max` times; without `kind` it applies to every item | "REQ-1 has been interrupted 2 times (limit 2); let it finish or ask the user" |
| `deliver_requires` | `all_done`, `at_least_one`, `no_blocked`, `review_after_work` | Delivery needs those kinds done, nothing blocked, no handoff running and an approved review after the last change | "no review after the last change (BUG-1)" |

Board checks apply to every assignment: the run is open, the role and items exist, items are open or blocked and listed once, and a review item descends from a work item (so its findings always count against that item's loop limit).

The built-in `software-dev` pack (`pkg/process/builtin/software-dev.yaml`) is today's team as data: Product Owner, Architect, UX Designer, Developer and QA Engineer (the last two have `writes_code`); kinds REQ, ARCH, UX, CODE, BUG, REV and CLAR; flag `touches_ui`; tracks feature, bug and chore; rules: CODE needs REQ, CODE needs UX when `touches_ui`, BUG needs REQ (all satisfied by an earlier delivery), owner, blocked_parent, exclusive `writes_code`, loop_limit CODE, and delivery once every CODE and BUG item is done with an approved review after the last change.

**Pack source.** `process.PackSource` (`Pack(ctx, id)`, `List(ctx)`) resolves ids; `BuiltinSource` serves the embedded packs and `ChainSource` chains sources (earlier ones shadow later ones; only an unknown id falls through, any other source error is returned). Pack validation also requires `findings_kind` to be a kind with an owner, not a clarification kind; a run record from a newer server version is refused. A run's pack is the start request's `packId`, else the project's `process.packId`, else `software-dev`; an unknown id is 400. **Every run freezes a copy of its pack** and its 12-character sha256 digest, so editing or replacing a pack never changes a running or finished run. Store-backed packs (per team or project), a pack editor and approval gates are later phases: they add a source in front of the built-ins (and new rule types) without touching the engine, because the engine only ever reads the frozen pack.

### The Orchestrator

- The user talks only to the Orchestrator, in the main session. Approvals and answers go through it, and it is the only party that talks to the agents. It asks the user through the ordinary ask-user flow.
- Its per-turn system context is the pack's rendered playbook (roles, kinds and rules tables), the request, track, flags, feature folder and board, and "you alone talk to the user and the agents; never do an agent's work".
- Its tools are added by `codeCloudNativeTools` only for a main session whose binding holds an open (running or waiting) run — decided from the store, never from a client field:
  - `process_create_items{items:[{kind, title, detail, owner?, parent?}]}`;
  - `process_assign{role, items, handoff}` — a refusal is a tool result `{ok:false, refused:true, rule, reason}` and is recorded on the run;
  - `process_status{}` — the board (cancelled items with their reason), roles, the handoffs not finished yet (attempt, start time, `interrupted`, `recoveries`), latest reports, `leaseLive`, `recoveredAt` and whether delivery is allowed;
  - `process_cancel_items{items, reason}` — closes items that are no longer needed (a duplicate, dropped work): their open clarifications are cancelled too, pending handoffs lose them (and fail when nothing is left), and an item being worked on is refused (`{ok:false, refused:true, reason}`). Cancelled items count as closed for delivery (`all_done`, `no_blocked`), but `at_least_one` still needs a done item;
  - `process_interrupt{handoff, mode, reason}` — redirect or stop an agent that is working right now (see [Interrupting an agent](#interrupting-an-agent));
  - `process_deliver{summary}` — refused until `deliver_requires` passes.
  Tool descriptions list the pack's role and kind ids, so the model sees the valid values. Every write is a compare-and-set update of the run.
- The driver starts an Orchestrator turn with a `**New request**` message at the start, and with a `**Reports**` message (each finished handoff's summary, questions, findings and created items, the user's messages, driver notices) whenever there is something new.

### Work items and reports

A role ends each turn with `role_report{status, summary, questions?, findings?, verdict?, docs?}` (the only process tool a role turn gets; `topic` must be a pack role id). The report is validated when submitted and applied when the turn ends:

Reports come from a model, so they are checked: document names must be bare file names in the feature folder; a review needs a verdict, and `findings` cannot be `approved`; topics must be pack roles.

- `done` — the items are done (a clarification's summary becomes its answer); documents are recorded (the kind's `produces` by default).
- `blocked` — the items are blocked and each question becomes a `blocked_kind` item owned by its topic role, with the handoff's first item as parent (its other items go back to open). When every clarification is done the parent reopens, and the next handoff to its owner carries the answers.
- a review with `changes_requested` (or status `findings`) — the review is done and each finding becomes a `findings_kind` item for that kind's owner, with the reviewed item as parent; the root work item's loop count goes up.
- a turn that ends without a report (or with an invalid one, one that cannot be applied, or that fails or crashes) fails the handoff: its items are blocked and the Orchestrator is told. A report that cannot be applied leaves the board unchanged.

### Role sessions

- One persistent chat session per role, created on first use and kept for the whole Code session (and carried into later runs of the same pack), so every handoff continues the same conversation: the Developer who fixes QA findings is the same Developer.
- A role session is a hidden child of the main session: it is created with the parent-session state key (session lists skip it) and bound with binding role `agent` and `parent_session_id` (project session lists, env GC and live counts skip it). It shares the main session's project and env version.
- A role turn is a server-started turn in the role session whose tools run in the main session's container: before the turn the role id is leased as an alias of the main session's pool client (`ChildAliasLeaser`, or a plain alias on legacy pools) and the browser session is aliased; the lease is released after the turn. Role ids are never `Remove`d from the pool. Git, Docker and service tools resolve through the main session.
- A browser post into a role session is `403 "This is an agent's session; talk to the Orchestrator"` whatever `appName` it names (the binding decides); only server-started role turns may write there.
- Deleting the main session first cancels its run and stops every turn of it (so the driver cannot open a new role session), deletes the role sessions' chat sessions and then removes the main binding and every agent binding in one statement (`UnbindSessionTree`). If the agent sessions cannot be listed or deleted, the delete fails with `500` and nothing is unbound, so it can be retried. `DELETE /api/studio/sessions/{id}?app=astonish_cloud` takes the same path. A role session whose binding cannot be created is deleted at once, never orphaned.
- When the role has a `model`, its turns use it as a per-request model override.

**Isolation.** A role starts with only what it was handed: the handoff message (`**Orchestrator → {Role}** · {ids}`, the handoff text, item details, the document to write, answers or open findings on rework, the documents available). It never sees the Orchestrator's or the user's conversation, nor another role's reasoning. The documents therefore must stand on their own as the specification, and QA reviews the change without the Developer's reasoning.

### Concurrency and the driver

- The driver holds the run's lease (60 s, renewed every 20 s) and an in-process slot per session. It starts every pending handoff the rules allow now: roles without an `exclusive` capability run in parallel; a role with one waits while another role with the same capability works.
- When no role is running it delivers (when requested), runs an Orchestrator turn (when there is something new) or rests: a delivered run whose board is closed goes back to `delivered`, anything else becomes `waiting_user`. A busy main session (the user's own turn) is retried every 5 s, up to 12 times. After 100 Orchestrator turns in one pass, or 400 over the whole run (the persisted count), the run fails. Pending handoffs that cannot start with nothing running produce a notice for the Orchestrator at most 3 passes in a row; then the run waits for the user.
- **Triggers.** Start, Continue and session Resume start the driver with that request's context. A user's own turn in a session with an open run (and `/process/input`) wakes the run when the turn ends; a message after delivery reopens it (`Reopen`; undone when that chat turn is rejected before it starts), so a follow-up goes to the Orchestrator with every role's history intact — for example a bug straight to the Developer, since requirements exist from the earlier delivery. The one exception to "turns run with a live user request" is the owner-scoped recovery of a run whose pod died (see [Recovery](#recovery)).
- **Leases.** If the driver's pod stops, the lease expires and the run reads as `interrupted` until it is recovered. A driver stops at once when its lease is taken over (or renewal keeps failing until it would expire), so two drivers never run turns for one run. Pause, interrupt, resume, reopen, cancel and fail bump the run's epoch; a result for a superseded attempt is never applied. Pause and cancel stop the Orchestrator's and every role's turn. The idle sweep skips a session whose run is running with a live lease (role turns run under it), and a running run whose lease expired less than two lease periods ago (it is about to be recovered).
- **Delivery.** Project sessions work on branch `astonish/<feature>`; delivery commits and opens (or reuses) the pull request through the same code as `POST /git/pr`; the PR body lists the documents and done items. Standalone sessions finish "Delivered in the sandbox". A failed delivery is a notice for the next Orchestrator turn.
- **Artifacts.** Documents go to `<base>/<feature>/<file>` in the workspace. `<base>` is the project's documents folder (`process.artifactsBase` on the project, default `docs`; standalone sessions always use `docs`), set on the project page's **Factory** card or with `PUT /api/code/projects/{id}/process`. The folder is read when a run starts and frozen into the run's `featureDir`, so changing it affects only later runs. The feature slug comes from the first request and is reused by later runs in the session.

### Recovery

A Factory run is a cloud job: when the pod driving it dies (a deploy, a crash, `kill -9`), another API pod continues it, as its owner, with nothing open in a browser.

- **Owner.** Start records `run.owner {userId, orgSlug, teamSlug}` from the authenticated request (in the run JSON; no schema change). Runs from before this fall back to the binding's `user_id` and the team being scanned.
- **Sweep** (`pkg/daemon/code_cloud_recover.go`). Every process that serves the API (default and `api` modes, not `worker`) runs it every 15 s, after a random start offset of up to half an interval so pods do not sweep in lockstep. Per team it lists the non-agent bindings whose current run is `running` (a JSON-path predicate on `process.run.status`, evaluated in the database, so finished runs never fill the batch of 50; it is not indexed, which is fine at current scale; an indexed status column is the follow-up if it is not. Covered on SQLite by default and on PostgreSQL with `ASTONISH_TEST_POSTGRES_CODE_RECOVERY=1` and a disposable `ASTONISH_TEST_DSN`) and whose lease is free or expired (`ListRecoverableProcesses`): paused, waiting, interrupted, cancelled, failed and delivered runs are never auto-resumed. On every pickup it re-authorizes: the owner must still be a member of the run's team (`IsTeamMember`; a lookup error is logged and the run is left for the next sweep), else the run is interrupted with "recovery refused: the owner is no longer a member of the team". A refusal is written while holding the run's lease (`CodeProcessRefuseRecovery`), so it never races a pod that has just taken the run over. A panic while recovering one run is contained and logged; the sweep continues with the other runs. Lease expiry is compared with each pod's clock (a 60 s TTL tolerates NTP-level skew).
- **Owner-scoped identity.** The sweep builds one in-process request with the owner's tenant context, a `member` platform user and an execution principal with authentication `code_process_recovery`, no roles and no scopes, and passes it through the same `entstore.TenantMiddleware` as a real request, so every store is the owner's. That principal is never accepted on an HTTP route and is used only by `api.CodeProcessRecover` for that run, which again checks that the owner is the request's user and that the chat session still exists and belongs to the owner (else "recovery refused: …"). The driver it starts touches only the run's main session and its role sessions.
- **Takeover.** `CodeProcessRecover` checks authorization and takes the lease (compare-and-set; another pod holding it wins) synchronously. Bringing the container up when it is not running (`codeProvision`, nested Docker), restarting the Makefile services that were running (`codeResumeTargets`, with the lease renewed meanwhile), applying `Run.Recover` and starting the ordinary driver happen in the background, so one slow container never holds up the sweep for other runs and teams. At most 4 recoveries prepare containers at once per process (`codeRecoverSlots`); without a free slot the lease is not taken (outcome `busy`) and the run is left for the next sweep, here or on another pod. The `recovered` outcome therefore means "takeover started". The renewer stops on every exit path, including a panic. If the lease is lost while the container comes back (another pod took it, or renewals failed for a whole TTL), the recovery stops without touching the run; before `Recover` the lease is taken again, so `Recover` never reverts another pod's running turns. A container failure (or a panic) interrupts the run with the reason and releases the lease; a failure to apply `Recover` is logged.
- **`Run.Recover` is exact and bounded.**
  - a running handoff whose role already submitted its report has the report applied — the work is never redone;
  - a handoff cut off mid-turn goes back to pending with `interrupted` set and `recoveries` + 1; its next handoff message starts with "**Note:** your previous attempt at this handoff was interrupted by a server restart. Check the workspace … and continue from there; do not redo finished work.";
  - a handoff with a pending stop request has it applied (not counted as a recovery); if it cannot be resolved the handoff fails, so it never stays running without a driver;
  - a handoff cut off `MaxRecoveries` (2) times fails ("interrupted repeatedly by server restarts"), so the Orchestrator decides;
  - an Orchestrator turn that was running is repeated with the same inputs: a turn records its inputs when it starts (`BeginOrchTurn`) and consumes them only when it ends (`EndOrchTurn`), so reports, user messages and notices it had not acted on stay unseen;
  - a requested delivery runs again (idempotent: the PR is reused);
  - each change is a notice for the Orchestrator, named with the pack's role names (e.g. "H-8 (Developer) had finished before the server restart; its report was applied"), and the run records `recoveredAt` and `recoveries`.
  Pause and interrupt keep a submitted report too, so Continue applies it.
- **Graceful shutdown.** On SIGTERM the daemon calls `api.CodeProcessShutdown`: drivers stop, a turn cut off by shutdown is neither finished nor failed (it stays running for `Recover`), and leases are released at once (a driver pass that starts during shutdown releases the lease it was given too), so the next sweep on another pod continues the run (≈ 15 s; ≈ 75 s after a crash, the lease TTL plus a sweep). The driver wait has its own budget (up to 10 s); the HTTP server's 10 s shutdown timeout starts after it.
- **User messages wake stuck runs.** Before a user's turn in the main session, a running run with a dead lease is recovered (without a driver), so the Orchestrator reads the true board and the recovery notices instead of stale "active" work; after the turn the driver runs with the user's own request. The lease taken for that recovery stays with this process (renewed) for the whole user turn and is handed to that driver, so no pod's sweep starts an Orchestrator turn in the session while the user's turn runs; a turn rejected before it starts, or one after which no driver starts, releases it. `/process/input` does the same, keeping the lease until the driver it starts takes it over. Continue and session Resume recover too (a running run with a dead lease, or a paused or interrupted one after `Resume`). Taking the lease does not change the run's compare-and-set revision, so these paths take the lease first and only then apply `Recover`: a run another pod has just taken over keeps its running turn.
- **UI.** The Process tab shows "Recovered after a server restart · N handoffs restarted" for 10 minutes after a recovery, a "restarted (attempt N)" badge on items whose handoff re-runs, "Interrupted: {reason}" with Continue when recovery was refused or failed, and a collapsed "Cancelled (n)" group. The sidebar shows "Factory · interrupted" for a run interrupted with a reason.
- **Role browser hint.** `browser_navigate` resolves role-session aliases (`browser.Manager.ResolveSessionID`) before comparing the bound container with the tool's session, so a role turn that cannot reach a dev server gets "in-container Chromium could not reach …" instead of a wrong "bound to another session" hint.
- **Test knobs** (only with `ASTONISH_CODE_TEST_ROUTES=1`): `ASTONISH_CODE_PROCESS_LEASE_TTL` (renewal at a third), `ASTONISH_CODE_PROCESS_RECOVER_INTERVAL` (`0` disables the sweep), `ASTONISH_CODE_PROCESS_SCRIPTED_DELAY`, a script step's `delay`, and `ASTONISH_CODE_PROCESS_TEST_CRASH_AFTER_REPORT=<role>` (the process exits with code 3 right after that scripted role's report is saved, before it is applied).

### Interrupting an agent

A role turn can run for many minutes. When its direction is wrong, waiting for the report and adding a fix-up item wastes the whole turn; Pause stops every turn of the run. So the Orchestrator can interrupt one working agent.

- **When.** The pack playbook gives the balance: `redirect` when the direction is wrong (a misread or changed requirement, an approach that contradicts the architecture, superseded work), `stop` when the work is no longer needed; when the work only needs additions or small corrections, let it finish and add a follow-up item. The Orchestrator checks `process_status` first.
- **Progress to judge by.** While a role turn runs, the driver samples it every 20 s into `handoff.progress`: the last 5 tool calls of the role's runner ("tool: first argument") and the workspace changes from `git status --porcelain` (so new, untracked files count): up to 12 entries and an "N files changed" total, clipped from the start so the total line is kept. `process_status` shows each running handoff's `elapsedSeconds`, `actions`, `changes`, `redirects`, `stopRequested` and its reason; the Process tab shows "working · 12 min · edit_file: src/auth.ts · 7 files changed" on the role.
- **Stop request.** `process_interrupt{handoff, mode, reason}` is checked (the handoff is running and not already being stopped, a reason is given, `interrupt_limit`) and stores `handoff.stopRequest{mode, reason}` with a compare-and-set write. The Orchestrator's turn may run on any API pod; nothing touches the agent there.
- **Enforcement.** Next to every role turn, the driver on the pod that holds the run's lease polls the run every 2 s. When the turn's attempt has a stop request, it stops the role session's runner (model turns) or cancels the scripted turn, and the turn's end applies the request (`Run.ApplyInterrupt`) instead of failing the handoff for the cancelled run. This works across pods and needs no channel between them. Other roles and the Orchestrator keep working.
- **Resolution.** A report the role already submitted wins: it is applied and the request dropped. Otherwise every item of the handoff counts an interrupt, and:
  - `redirect` puts the handoff back to pending with the reason as its correction; its next attempt's message starts with "**Orchestrator correction:** your previous attempt at this handoff was stopped: <reason>. The workspace still holds what you changed; check it (git status), keep what fits and continue from there." The role session keeps its history;
  - `stop` fails the handoff with "stopped by the Orchestrator: <reason>" and blocks its items, which the Orchestrator can reassign or cancel.
  The workspace is never rolled back.
- **Restarts.** `Run.Recover` applies a stop request still pending when the pod died instead of restarting the turn (it does not count as a recovery).
- **UI.** Items show "redirected by the Orchestrator" (the correction as tooltip) or "stopping…".
- **Tests.** The test-only route `POST /api/code/sessions/{id}/process/_interrupt` (registered only with `ASTONISH_CODE_TEST_ROUTES=1`) performs the same operation as the tool; the `interrupt` smoke stage redirects a 60 s scripted Developer turn (it re-runs as attempt 2 within seconds with the correction in its history and the run delivers) and stops another; `ui-process` checks the working line and the stop in the Process tab.

### Storage

The run lives on the session's `code_session_bindings` row: `process` (current run, the last 10 runs, the feature slug), `process_rev` (compare-and-set revision) and the lease. Standalone sessions get a binding with a nil project id. **Legacy P4a runs** (the earlier fixed stage list) are shown only in history and are never resumed.

### Scripted mode (tests only)

`scripted: true` on start (or `ASTONISH_CODE_PROCESS_SCRIPTED=1`) replaces model turns with a script — honoured only with `ASTONISH_CODE_TEST_ROUTES=1`, otherwise 400. A script is a list of steps (`create`, `assign` with the role's scripted report, `expect_refusal`, `deliver`, `expect_deliver_refused`, `wait`) naming roles and kinds as data; the scripted Orchestrator calls the same operations as the tools, so every pack rule is exercised. Without a body `script` the pack's built-in script is used (`software-dev.script.json` plays the acceptance scenario). Scripted roles write their documents and persist the handoff and reply into their sessions; with `ASTONISH_CODE_PROCESS_SCRIPTED_STREAM=1` they also stream through a registered runner (UI live-attach check). `ASTONISH_CODE_PROCESS_EXTRA_PACKS=<dir>` adds packs from a directory in front of the built-ins (the smoke uses the test-only two-role pack in `pkg/process/testdata`); also test routes only. Body `flags` and `script` are 400 outside scripted runs.

### HTTP

| Method & path | Behaviour |
|---|---|
| `POST /api/code/sessions/{id}/process` | `{request, track?, packId?, scripted?}` (+ test-only `flags`, `script`) → 202 with the view. 400 for an unknown pack or a track the pack does not declare; 403 for a role session; 409 when a run is open or the agent is working; 412 when the session is not running |
| `GET /api/code/sessions/{id}/process` | `{run, history}`: the frozen pack (`id, name, version, digest, roles, kinds, rules`), status (`waiting_user` too), items (kind, owner, parent, docs with `exists`, loops, answer, verdict), roles (`sessionId`, status, usage, turns), handoffs, `lastRefusal` and the refusal log, usage, PR URL |
| `POST …/process/input` | `{text}` for the Orchestrator; reopens a delivered run and wakes a waiting one; 409 without an open run, 413 over the limits |
| `POST …/process/pause` · `…/continue` · `…/cancel` | Pause stops every turn of the run; Continue needs a running session (412) and restarts the driver with this request; Cancel ends the run |
| `PUT /api/code/projects/{id}/process` | `{artifactsBase}` (project creator or team admin; others `403`) → the project view. The folder is relative to the repository root and is cleaned (`\` → `/`, trailing `/` dropped); 400 for an absolute path, `..`, `.git`, `.github`, the root itself, characters other than letters, digits, `.`, `_`, `-`, `/`, or more than 200 characters. Empty resets to `docs`. The project view carries `process {artifactsBase, effectiveBase, defaultBase}` |
| `GET /api/code/process/packs` | `{packs:[{id, name, version, description, digest, tracks}], defaultPackId}` (the composer's track select) |

`GET /api/code/sessions` and `/{id}` include `process: {status, open, done, total, reason?}` while a run is not finished (the sidebar shows "Factory · N open", "Factory · waiting for you", "Factory · interrupted" or "Factory · paused"). The run view also carries `recoveredAt`, `recoveries` and `interruptReason`, and each handoff `interrupted` and `recoveries`.

### UI

- **Role selector.** Above the transcript: Orchestrator, then the run's pack roles in pack order (`RoleSelector.tsx`). Roles without a session are disabled ("Not involved yet"); a working role has a pulsing dot. Selecting a role shows its session in the same transcript component, read-only (no approval or question actions); the composer is disabled with "Talk to the Orchestrator to give this agent instructions". A role view offers no Stop button (it would stop the Orchestrator's turn). The selection is kept per session in `sessionStorage` and resets when the role's session is gone. Without a run the session behaves as plain Normal/Plan.
- **Live attach.** While a run is open the main session's chat hook watches for server-started turns, and every role view does: it polls the session status every 2 s while not streaming, attaches to the runner's stream when one appears and reloads the persisted history once the stream ends. Each attached stream has a generation, so callbacks of a replaced (aborted) stream are ignored. Live and restored transcripts go through the same `applyCodeEvent` / `historyToCodeMessages`.
- **Orchestrator composer.** During a run it sends ordinary Normal-mode turns whatever mode was last picked (the mode controls are hidden) ("Message the Orchestrator…") and shows a "Factory run · N open items" pill.
- **Process tab** (`ProcessPane.tsx`, `ProcessItemRow.tsx`): request, track, flags, `pack@version`, digest, feature folder, branch, usage; "Waiting for your reply to the Orchestrator"; "Last refused: …"; the roles strip (status, turns, tokens, Open); the recovery row and restarted badges ([Recovery](#recovery)); the item board grouped In progress, Blocked, Open, Done and a collapsed Cancelled group, with kind labels and owner names from the pack, parent, documents and loops; Pause/Cancel, Continue, the delivered/failed/cancelled footers with the PR link and earlier runs. The tab badge is done/total items. The track select lists the default pack's tracks.


### Bot-originated runs

A Bot's Employee can start a Factory run with `code_request` ([bots.md](bots.md#code-cloud-bridge)): a project session is created and a run started through the same internal paths as `POST /api/code/projects/{id}/sessions` and `POST /api/code/sessions/{id}/process`, as the Bot's owner. The Bot is recorded in `Run.Requesters` (set only from a server-side context value); on delivery the Code deliverer posts `**Code Cloud** delivered · PR <url>` to the Bot and closes its board item. Packs per scope (P5) are served by `process.StoreSource` ([agent-teams.md](agent-teams.md)). Routes, payloads and the Code UI are unchanged.

## UI module (`web/src/code/`)

A separable module that only reuses exported chat primitives (`connectChat`, `connectChatStream`, `PlanPanel`, `ToolActivityBlock` + `buildChronologicalActivityRenderIndex`, `planState.ts`, markdown components, `ui/*`). `StudioChat.tsx` is not modified.

| File | Role |
|---|---|
| `CodeApp.tsx` | Layout: sessions sidebar + home or session view; polling while sessions start/run |
| `CodeHome.tsx`, `CodeComposer.tsx`, `codeModes.ts`, `pendingTurn.ts` | Hero composer, Normal/Plan/Factory segmented control (Shift+Tab cycles; Plan sends `graphPlanMode`; Factory only on the home composer, with a Track select and Start instead of Auto-approve), suggestion chips; first-turn and Factory-run hand-off |
| `ProcessPane.tsx`, `ProcessItemRow.tsx` | Process tab: loading/error/empty (Start a Factory run form) states, request, track, flags, pack version and digest, feature folder, branch, usage, waiting-user and last-refusal notes, the roles strip (Open shows a role's session), the item board grouped by status with labels from the run's pack, Pause/Cancel, Continue, failed/cancelled/delivered footers with the PR link, earlier runs; polls every 3 s while active, 15 s otherwise |
| `RoleSelector.tsx` | Orchestrator plus the run's pack roles above the transcript; role views are read-only and the composer says to talk to the Orchestrator |
| `CodeSessionView.tsx` | Header (status, Pause/Resume, two-step Delete, panel toggle), transcript, docked composer, resizable Sandbox panel |
| `useCodeChat.ts` | `applyCodeEvent` pure reducer + `historyToCodeMessages`: one ordered source of truth for live, reconnect and restore; `watch` attaches to server-started turns (status poll every 2 s, history reload when the stream ends); `readOnly` for role views |
| `CodeTranscript.tsx` | User and agent bubbles with Studio `markdown-body` typography, folded tool activity (restore keeps only rendered types so artifact receipts don't split folds), plan card, approvals, notices, errors with Retry |
| `SandboxPanel.tsx`, `PreviewPane.tsx`, `FilesPane.tsx`, `BrowserPane.tsx` | Preview · Terminal · Files · Browser; panes stay mounted; paused → "Container stopped" |
| `../components/SandboxTerminal.tsx` | Shared xterm/WebSocket PTY client (team container terminal is a thin wrapper) |
| `GitHubConnect.tsx` | Device-flow card: not configured, connect, code + verification link with polling, expired/denied with Try again, connected / disconnect |
| `PublishDialog.tsx` | Owner, repository name (validated, prefilled from the title), visibility; inline server errors; navigates to the project page |
| `ProjectView.tsx`, `PublishPipeline.tsx` | `#/code/p/:id`: header with repo link, source and Env badge, the Get started setup steps, the server-ordered pipeline of the current kind (shown once a job has run) with durations, log tails and Retry, sessions list and New session (enabled once the repository exists, with or without an env) |
| `EnvVersionsCard.tsx` | Environment versions table (version, status, commit, size, proven, reason); rows expand to the proof log (legacy rows: test baseline). No Rebuild |
| `SessionStartupOverlay.tsx` | Startup card over the transcript: steps (✓/spinner/dot/✗/skipped), "Nothing is built or run on start"; failure shows the step, `startup.error` (`role=alert`) and Retry; a generic spinner without a startup block |
| `ServicesPane.tsx`, `PinnedTargets.tsx` | Services tab: Makefile targets (Run/Stop/Restart/Logs, task vs service, pin toggles) and other services · header control for pinned targets (run the selected one; menu with every pin) |
| `SaveEnvironmentDialog.tsx` | Save as environment confirmation: snapshot size, exclusions, uncommitted tracked changes that are not kept, services that restart, the secrets note, an optional note; unsupported backends get the message and no Save |
| `ProjectSecrets.tsx`, `ProjectSecretEditor.tsx` | Project settings "Required secrets": rows with targets, Required/optional and Your/Team credential/Missing; Provide (only the needed fields, never pre-filled; saved as a personal credential); add/edit/remove declarations. Missing required secrets disable New session and setup Start with the reason |
| `ImportProjectView.tsx` | `#/code/import`: GitHub connect card or owner select, searchable repo list with an `owner/name` fallback, branch, Import (connect-only explainer) |
| `SetupSteps.tsx` | Project page "Get started": repo summary, the five steps with status, advice badge, reason, note and Start / Continue / Restart / Redo |
| `useSetupStep.ts` | The session's setup step and environment-save state (project polled while a save runs): drives the header's Save as environment / progress, Mark step done, and the failure/note notice in `CodeSessionView` |
| `CodeSidebar.tsx`, `CodeComposer.tsx` | Projects group above Sessions (status dot, header `+` to import, per-project `+` new session once the repository exists, nested sessions); home target picker lists projects with a proven env; the home screen links to import |

## Forward compatibility

| Later phase | Builds on |
|---|---|
| Webhooks / GitHub App | Would only replace the polling trigger that records the tip |
| GitHub App sign-in (deferred) | Each deployment (company/org) registers its own GitHub App: web flow (Authorize and redirect, no code), repository-level access through installations, user tokens with refresh. The admin configures app ID, client ID/secret and callback. Until then: the OAuth device flow on github.com and personal access tokens (any host) |
| Cross-session services | Services stay inside each project container today; connecting sessions of different microservices is deferred |
| Secret sidecar / proxy | Replaces the daemon-side push; containers still never see tokens |
| P4b approval gates | A new generic rule type over the board, and the Orchestrator's ask-user flow for the decision |
| P4c Delivery Dossier, Vibe→Factory escalation | The run record keeps items, handoffs with reports, refusals and per-role usage |
| P4d acceptance drills | A rule type or review kind backed by a drill |
| P5 editing processes, packs per team or project, artifacts in another repository | `PackSource` (a store-backed source in front of the built-ins), the project `packId`, frozen per-run packs, roles' `model` and `tool_groups`, `<base>/<feature>/<file>` paths |
| Standalone shell | `web/src/code` mounted by a second Vite entry; it depends only on `/api/code/*` and `/api/studio/chat` |

## Kubernetes

Code Cloud runs on the Kubernetes backend with the same features as on Docker, except nested Docker (`SupportsNestedDocker` is false: the Docker steps and `enable_docker` are not offered). Kubernetes-specific behavior:

- **Commands run in the session's filesystem.** `kubectl exec` lands in the pod's base image, not in the composed overlay. Ordinary `Backend.Exec`/`ExecStreaming`/`ExecInteractive` commands are therefore wrapped (`overlayExecCommand` in `pkg/sandbox/k8s/exec.go`) to `chroot /sandbox/rootfs` with the requested working directory, like Docker's exec wrapper. Commands that already enter the overlay (`astonish-shell`, the `astonish` wrapper) and trusted outer helpers (`astonish-host`) are unchanged; managed runs keep their own paths. Before the overlay is composed the command runs in the base image (it is never dropped).
- **Pause and resume.** Pause tars the upper to the uppers PVC, deletes the pod without a grace period and waits until it is gone; the registry row then has no pod name (`Put` clears released pod, node and container names), so the session reads as paused and Resume recreates the pod from `upper.tar.zst`. Create never adopts a pod that is being deleted. A pod that becomes ready marks the row `running`. Idle pause uses the same path.
- **Registry identity.** The session pod's name is also recorded as its container name, the handle previews and exposed ports use (as on Docker).
- **Idle pause across replicas.** The sweep runs in the worker; the time is stored on the sandbox session row (`idle_paused_at`, team schema, cleared on resume or manual pause), so the API replicas report `pausedReason: idle`. It is written only to that column (`store.SandboxIdlePauseStore`), never with a whole-row `Put`, so a resume committed on another replica in between is not overwritten; `Put` leaves the column alone. API replicas also apply the idle limit to their activity-write throttle.
- **Preview links across replicas.** Tokens are signed with a key derived from the platform JWT secret, resolved like the auth layer (`storage.auth.jwt_secret`, then `ASTONISH_JWT_SECRET`), so a link from one replica works on the others; without a secret each replica uses a random key and logs a warning. Revocation is durable: pause bumps `preview_generation` on the session row (`store.SandboxPreviewGenerationStore`), and every replica refuses tokens and cookies with a lower generation (each replica caches the row value for up to 3 s), and refuses all tokens of a session whose row is gone (deleted).
- **Pause.** The upper is persisted, a marker in the pod's overlay volume makes the PreStop hook a no-op, and the pod is deleted with a 5 s grace period, not a force delete, so the kubelet stops the old containers before a resume creates the new pod.
- **`@base` versions.** The seed job extracts each new sandbox image into an immutable `@base.d/<version>` and points the `@base` symlink at it with one rename, so `@base` never disappears. The newest `sandbox.seed.keepVersions` (default 3) versions are kept; a running session keeps the version its overlay was composed from. A session resumed after a reseed is composed on the current `@base`, with its saved upper replayed on top.
- **Container browser.** Code Cloud sessions are unmanaged (no run supervisor), so the browser runs detached in the overlay with the same scripts as Docker (`pkg/sandbox/unmanaged_browser.go`) and the KasmVNC view uses the exec tunnel.
- **Services.** `astonish-service` records each process's start time next to its pid; a resumed pod is a new PID namespace, so a stale pid file never reads as a running service.
- **Resources.** No live resize: a changed size is saved and applies to new sessions (pod limits).
- **Save as environment:** see [Environments](#environments-snapshots).
- **Session data folder:** `<uppers PVC>/<session dir>/session-data` (see [Session data folder](#session-data-folder)).
- **Base image.** The Helm seed job copies the sandbox image into `@base`. The API pods do not mount the layers PVC, so the base-configuration marker is read by a short-lived read-only pod (`K8sBackend.BaseImageMarker`, cached per namespace and PVC; a missing marker is re-checked after a minute). With no built delta, the platform base summary reports `image_provided` and Build Base Layer saves without a build, as on Docker.
- **Feature flag.** Helm `config.featureFlags.codeCloud` renders `feature_flags.code_cloud`; `deploy/helm/astonish/values-local.yaml` enables it for the local stack.
- **Verification.** `bash tests/codecloudsmoke/run-k8s.sh <stages>` runs the smoke stages against `make k8s-local-up` (http://localhost:9494); `make k8s-local-images K8S_LOCAL_SKIP_UI=1 k8s-local-deploy` rebuilds both images straight into colima's engine and upgrades the release. The smoke runner starts the fake GitHub on this host with git smart HTTP (`-http-git`, reachable from the cluster at `host.lima.internal`), sets the test-only fake-GitHub variables on the API and worker deployments for the run (removed afterwards), signs in with the dev admin's cookie (renewed every 10 minutes), and inspects session pods with `kubectl exec` (`ASTONISH_CC_K8S_CONTEXT`). All stages except the nested-Docker ones (skipped: no Docker on Kubernetes) and the model-driven browser check pass.

## Verification harness

`tests/codecloudsmoke` drives a freshly started daemon (no model required). Each phase registers its own stage file; `main.go` holds shared helpers.

```bash
bash tests/codecloudsmoke/run.sh all          # every registered stage
ASTONISH_CC_LLM=1 bash tests/codecloudsmoke/run.sh runtime   # adds a real Plan model turn
```

For `all`, `github`, `publish`, `import`, `pr`, `process`, `ui-process`, `setup`, `refresh`, `startup`, `makefile`, `ui-startup`, `ui-makefile`, `secrets` or the Docker stages, `run.sh` also builds and starts `tests/codecloudsmoke/fakegithub` (device flow, REST incl. repos and pulls, `file://` bare remotes, `/__fake/seed` and `/__fake/merge`) and points the daemon at it via the `ASTONISH_GITHUB_*` variables. The `publish` stage publishes a session, waits for every pipeline step, clones the pushed repo on the host, checks that the fake token appears in no API body or repo file, checks the pipeline is create_repo, push, snapshot, prove, publish and the repo has no `.astonish`, boots a project session from Env v1 (the origin session's `/opt` marker came with the snapshot, no env.yaml exists) and loads its preview. `run.sh` builds the binary, starts the throwaway daemon with its own config and data directories (`XDG_CONFIG_HOME`, `ASTONISH_DATA_DIR` under a temporary directory: its own database, sessions and credential store; the user's `config.yaml` is copied without `single_user_email`, the embedding models are linked, and the user's configured `@base` top-layer record is copied so sessions boot from the same base sandbox; removed on exit unless `ASTONISH_CC_KEEP=1`), so smoke runs never replace the user's GitHub connections; it refuses to start when the port (`ASTONISH_CC_PORT`, default 9494) is already in use, starts `astonish daemon run --port`, waits for `/api/sandbox/status`, runs the stages and stops only the daemon it started.

P3 stages: `ghe` (`run.sh` starts a second fake GitHub serving its REST API under `/api/v3` as a GitHub Enterprise stand-in: a wrong PAT is rejected, the right one connects that host; import, a project session checkout and push, and publish all reach that host with its token; disconnecting it makes push ask to connect that host; no API body contains the token); `import` (seed a repo → import returns ready in seconds with `currentEnv 0`, a repo map and no PR → a project session has the checkout → commit in the terminal and push through `git/push` changes the remote); `setup` (a docs repo lists three steps and saves an environment with `no Makefile` in the proof; in a code repo's environment step session the harness writes `/opt/cc-marker`, a gitignored `build/out.txt`, `/tmp/cc-tmp`, shell history and an untracked workspace Makefile with a `serve` target; Save runs snapshot, prove, publish and the proof log has `makefile: `; the remote is unchanged and has no PR; a new session on v1 has `/opt`, the build output and the Makefile but not `/tmp` or the history, is on the default-branch tip, nothing listens until `make/targets/serve/run`, then it serves the page; `/recipe` is 404); `idle` (`ASTONISH_CC_IDLE_PAUSE=30s`, exported only for this run: terminal and preview activity every 8 s keeps a session with a running serve target alive past the limit; once activity stops, the session is paused while its status and ports are polled every 3 s, reports `pausedReason: idle`, and the Docker container is stopped but kept; Resume restores the files, restarts serve and the preview answers); `pr` (on the default branch `git/pr` is `409` and the fake GitHub has no PR; on a feature branch with an uncommitted change it pushes the branch and opens PR #1 (`201`), a second request returns the same PR (`200`, no duplicate), `GET git/pr` reports it, an unknown session is `404`, no API body contains the token; `ghe` also opens a PR on the enterprise host); `ui-pr` (headless Chrome: on a feature branch the header's Create PR opens the dialog with the branch and base `main`, creating it shows the `#1` link, also after a reload); `startup` (create answers in < 2 s with `starting`, the steps reach ready, no make process and no start-services log, HEAD is the seeded tip); `makefile` (targets with descriptions; a finishing target exits 0 with its log; a failing one exits non-zero; a serving one listens and previews; a pin round-trips; pause/resume restarts only the running target; a repo without a Makefile reports `hasMakefile: false`); `ui-startup` (headless Chrome: `+` shows a starting row within 1 s, the overlay, then an enabled composer); `ui-makefile` (headless Chrome: Services lists the targets, Run shows ✓ done, a pin adds a header button that starts the serving target on its port); `refresh` (`ASTONISH_CODE_REFRESH_INTERVAL=5s`: a host commit only updates `remoteSha` and sets `behind`, no job starts, and a new session on Env v1 is on the new tip); `secrets` (an api_key secret → `SMOKE_API_KEY` and a raw_content secret → `~/.config/smoke/creds.json`: session create is 412 listing both, providing the values stores personal credentials, a new session's tool call sees the variable and the file (0600 env file), `docker inspect` contains neither, a team credential satisfies the requirement for a new session, a provided value written to `/opt/leak.txt` makes Save fail at the snapshot step naming the file and not the value, and after removing it Save succeeds; no API body contains a value). Docker stages (Docker backend; SKIP elsewhere): `docker-session` (import a repo with a Dockerfile → environment step → `POST /sessions/{id}/docker` → `docker run --rm busybox` works, `docker buildx build --load` of a small Dockerfile and `docker compose version` work, `/var/lib/docker` is a separate mount and the overlay upper holds no Docker data); `docker-env` (a session with Docker enabled and a Makefile target `web` that runs a busybox httpd container (run after the session is ready) saves and proves Env v1 — the proof prepares Docker and sees the port — a new session on v1 serves the container's page, the env layer has `dockerd` but no image data). `docker` runs both. `session-data` (Docker backend: `/astonish/session-data` is bind-mounted in the outer container; `.wh.probe` and `.wh..wh..opq` can be created there while `/root/.wh.probe` fails with `Invalid argument`; a file written there survives pause and resume; the overlay upper holds only the empty mount point (an opaque marker at most) while the file is in `/var/astonish/overlay/session-data`; the repository Makefile, run inside the session, exports `ASTONISH_SANDBOX_DIR=/astonish/session-data/astonish`). Process and environment stages (they rebuild the sandbox image first unless `ASTONISH_CC_SKIP_IMAGE=1`, and export `ASTONISH_CODE_TEST_ROUTES=1`): `procs` (a background `shell_command` is read, written and killed from later tool calls; a 330 s foreground command completes); `services` (a `web` service runs on its port and serves the preview, restarts with a new pid, stops, starts and has logs); `resources` (a 4 GiB / 3 CPU project resizes its running container per `docker inspect`, a new session starts with the same limits, over-capacity values get 400); `browser` (`POST /api/code/sessions/{id}/browser` starts the container browser without a tool call, the status reports it viewable and the KasmVNC viewer is served; a second call reuses it; with `ASTONISH_CC_LLM=1` a model turn's `browser_navigate` drives the same Chromium — one main browser process — and the tab still shows it); `checklist` (an environment step session's checklist is restored from history as one plan message with plan_id `setup-checklist-<id>` and its statuses).

P4a stages: `process` (scripted runs on a project session: start is 202, an unknown pack is 400, a second start or input without a run is 409; the Product Owner, Architect and UX Designer each work in their own role session in parallel (overlapping handoffs) and their documents are in the main container; role sessions are not listed; assigning code before the requirements is refused with the rule's reason; a Developer "blocked" report becomes CLAR items for the Product Owner and UX Designer whose answers are handed back to the same Developer session; QA's finding becomes BUG-1 for the Developer, whose one session holds all three handoffs; delivery is refused until an approved review follows the last change, then opens PR #1 from `astonish/<feature>`; no role history contains the Orchestrator's conversation; a follow-up message after delivery routes a bug straight to the Developer, reusing its session; a run paused through session Pause continues on Resume with the same feature folder and role sessions; a standalone session's run is delivered in the sandbox; `process-custom-pack` runs the test-only two-role pack from `ASTONISH_CODE_PROCESS_EXTRA_PACKS` with its own rules; with `ASTONISH_CC_LLM=1` one unscripted request runs through the real Orchestrator and roles); `ui-process` (headless Chrome, with scripted and streaming turns: Factory on the home composer starts a run, the role selector lists Orchestrator and the five roles, the Developer tab shows its handoff read-only with the composer disabled, a running role turn streams into the open view without a reload, the Process tab shows the item board and roles, the run is delivered in the sandbox, after a `kill -9` of the daemon mid-run the Process tab shows "Recovered after a server restart", a two-role pack run shows exactly Orchestrator, Writer and Reviewer, and on a project session the Process tab's start form runs to the PR link); `restart` (`run.sh` runs a watcher that kills the daemon with `kill -9` and restarts it on request, with a 6 s lease and a 2 s recovery sweep: a run killed in the middle of the first role turn is delivered with only GET requests, the cut-off handoff on attempt 2 with the "interrupted by a server restart" note in the role's history and a notice for the Orchestrator; a daemon started with `ASTONISH_CODE_PROCESS_TEST_CRASH_AFTER_REPORT=dev` exits right after the Developer's report is saved, and after a restart the run is delivered with that handoff still on attempt 1 and "its report was applied"; with the sweep disabled after a `kill -9`, the run stays interrupted until a user message, which recovers it — the Orchestrator turn carries the message and the restart notice — and the run is delivered).
