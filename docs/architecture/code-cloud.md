# Code Cloud (P1–P3)

Code Cloud is the browser counterpart of `astonish code`: the same code-mode agent, tools, codegraph and Normal / Plan modes (Plan is the TUI's codegraph-guided plan mode, sent as `graphPlanMode`), but every action happens inside an isolated per-session sandbox container instead of the user's machine. P1 covers standalone ("from scratch") sessions inside Studio. P2 adds Publish to GitHub: a session becomes a GitHub repository plus a team-visible Project whose environment is rebuilt in a clean container, proven in a fresh one and saved as a versioned template (Env vN) that new project sessions boot from. P3 adds importing existing GitHub repositories (with an onboarding agent and a required onboarding PR), manual and automatic rebuilds of the environment, an environment version history, and garbage collection of old environment templates. The process engine is a later phase (see [Forward compatibility](#forward-compatibility)).

## Scope (P1–P3)

| In | Out (later phases) |
|---|---|
| Code area in Studio (`#/code`, `#/code/s/:id`, `#/code/p/:id`, `#/code/import`) | Webhooks / GitHub App (changes are polled) |
| Session = chat session + sandbox container from the base layer chain | Follow-up pushes / PRs from project sessions (P4) |
| Normal and Plan per turn (Plan = codegraph-guided `graphPlanMode`, as in the TUI); plan approval | Multi-layer template chains |
| In-container codegraph, tools, stdio MCP | Factory mode / process engine / Orchestrator (P4) |
| Token-gated live previews of any listening port | Standalone (non-Studio) shell |
| Session terminal, files, container browser (KasmVNC) | |
| Pause / resume (replays `.astonish/start-services.sh`) / delete | |
| P2: GitHub device-flow connection, Publish pipeline, Projects, Env vN templates, project sessions | Cross-session service networking (microservices talking to each other) |
| P3: one pipeline engine (publish / rebuild / import), env version history, Rebuild, repo import with onboarding agent and required PR merge, refresh loop, env GC | Browser drill files in the recipe |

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
- **Codegraph.** `EnsureCodegraph` is split around a small executor interface: the host executor is the original behavior; the sandbox executor runs the same existence check and `init` with `Backend.Exec` in the workspace. Failures surface as an existing `system` event notice, never a turn error.
- **Plans.** The PlanRuntime snapshot (`plan_snapshot` within `subtask_progress`) is the single source of truth. The Code UI reduces live events and restored history through the same `planState.ts` helpers, so a reload restores the identical card. Approve sends `approvedPlanExecution: true` with the TUI's approval text. No host `PLAN.md` is written for sandboxed sessions.
- **No new SSE events.** The Code UI consumes the existing vocabulary (`docs/architecture/chat-rendering-pipeline.md`).

## Persistence

P1 added no tables. P2 adds three team-scope Ent tables; P3 adds columns to two of them (`ent/team/schema/code_*.go`, created by the team `Schema.Create` auto-migrate; no SQL files). Projects are team-visible; sessions stay personal.

| Concept | Stored as |
|---|---|
| Cloud session | Chat session with app name `astonish_cloud` in the existing session store (personal store or file store) |
| Container state, exposed ports, base domain | Existing `sandbox_sessions` row (tenant-scoped registry), same ID as the chat session |
| Session metadata | `{"code_cloud":{"target":"scratch","workspace":...}}` — room for P2 `project_id` / `env_version` |
| Run contract | `<workspace>/.astonish/start-services.sh` inside the container |
| Project (P2, P3) | `code_projects`: slug, repo owner/name/URLs, default branch, `current_env`, `status` (publishing/ready/failed/awaiting_merge), `source` (publish/import), `remote_sha` + `checked_at` (last default-branch tip seen), `publish_state` (JSON: pipeline `kind`, ordered steps with status, timestamps, log tail ≤ 8 KiB, error; `reason`, `sourceSha`, onboarding `prNumber`/`prUrl`/`prBranch`, `repairAttempts`, `onboardNote`), origin session, creator. Old rows without `kind` read as publish |
| Env version (P2, P3) | `code_env_versions`: (project, version) unique; template slug, layer ID, layer chain, commit SHA, `env.yaml` (recipe) hash, `lock_hash`, `reason`, size, status (building/proven/failed/superseded), proof log, `test_baseline`, proven at |
| Session binding (P2) | `code_session_bindings`: chat session ID → project, env version (0 for the origin session), role `origin`/`project`, user |
| Env template (P2) | Ordinary team-scope `SandboxTemplate` row `code-<project-slug>-env-v<N>` (parent `@base`, top layer = captured layer) persisted with `persistTemplateArtifact`; removed by env GC and when the project is deleted (see [Environment GC](#environment-gc-p3)) |

Wiring: `TeamDataStore.CodeProjects()` → `Services.CodeProjects` in `TenantMiddleware`. Personal mode is platform-mode SQLite with a `general` team, so the same path serves both.

The container image uses the same `resolveBaseLayerChain` selection as Studio chat sessions; the request tenant scope is applied before provisioning.

### Durability across daemon restarts

Ordinary chat sandboxes are destroyed when the daemon's sandbox pool shuts down. Code Cloud sessions are marked retained (in memory, re-applied on the next provision or turn; cleared by Delete via `pool.Remove`) (`sandbox.RetainPoolSession`) when they are provisioned or used by a chat turn, so pool shutdown only drops the in-memory client and keeps the container, its overlay volume and the upper directory. Only Delete (`DestroySessionEverywhere`) removes them. The registry's tenant scope is in memory too, so every `/api/code/sessions/{id}*` request re-binds it from the request tenant before reading state; otherwise a retained session would read as `gone` after a restart.

### Run contract

The agent is instructed (`CodeCloudSystemContext`) to bind dev servers to `0.0.0.0`, keep them in the background, and record idempotent start commands in `.astonish/start-services.sh`. On resume, if the file exists, Astonish runs it detached (`nohup sh .astonish/start-services.sh > /tmp/astonish-start-services.log 2>&1 &`) and reports `bootstrap: ran | absent | failed`. The same file name is the P2 template bootstrap file.

## HTTP surface (`/api/code/*`)

All routes use the standard API middleware, the tenant-scoped sandbox registry and an owner check (`404` for other users' sessions).

| Route | Purpose |
|---|---|
| `POST /api/code/sessions` `{title?}` | Create chat session + provision container; `201` with `status:"error"` on provisioning failure; `503` when the sandbox is disabled |
| `GET /api/code/sessions` | List the caller's sessions (UpdatedAt desc) with container state and `isRunning` |
| `GET /api/code/sessions/{id}` | One session |
| `POST /api/code/sessions/{id}/pause` | Stop container (files kept), unregister preview hosts; `409` while a turn runs |
| `POST /api/code/sessions/{id}/resume` | Start container, wait ready, replay `start-services.sh` |
| `DELETE /api/code/sessions/{id}` | Stop runner, destroy container everywhere, delete chat session; `204` |
| `GET /api/code/sessions/{id}/terminal` | WebSocket PTY (`/bin/bash -l` in the workspace); `409` unless running. Shares `bridgeTerminal` with the team terminal |
| `GET /api/code/sessions/{id}/ports` | Scan listening ports and return preview URLs |
| `GET /api/code/sessions/{id}/files?path=` | List one workspace directory (dirs first, `.codegraph` hidden, ≤500 entries) |
| `GET /api/code/sessions/{id}/files/content?path=` | Read a workspace file as text (≤256 KiB). Paths are workspace-relative; `..`/empty segments → `400` |
| `GET /api/code/github/status` | `{configured, connected, login?, avatarUrl?}`; a 401 from GitHub clears the stored token |
| `POST /api/code/github/device/start` | Starts the device flow; returns only `{userCode, verificationUri, expiresIn, interval}` (the device code stays server-side); `412` only for a GitHub Enterprise host without `ASTONISH_GITHUB_CLIENT_ID` |
| `POST /api/code/github/device/poll` | One paced poll: `pending` / `connected` (token saved) / `expired` / `denied` / `failed` (`{status, error}`: GitHub returned an unrecoverable OAuth error such as `device_flow_disabled`; the flow is dropped). `409` when none in progress; a failed token save responds `500` and also drops the flow |
| `GET /api/code/github/owners` · `DELETE /api/code/github` | Accounts the user can publish under (user, then orgs) · disconnect |
| `GET /api/code/github/repos?owner=` | Repositories offered for import (first 100, most recently updated): the user's own, collaborator and org-member repos, or one org's; `428` not connected |
| `POST /api/code/sessions/{id}/publish` `{owner, ownerType, name, private}` | Creates the project, binds the session as `origin`, starts the publish job; `202`. Body capped at 64 KiB. `428` not connected, `409` agent working / session paused / already bound / the same owner+name already a project, `400` invalid name or owner (must be a GitHub login) |
| `GET /api/code/projects` · `GET /api/code/projects/{id}` | Team projects with ordered pipeline steps, the caller's own bound sessions, and the current env summary; polled by the UI |
| `POST /api/code/projects/{id}/retry` | Creator only (`403` otherwise; no admin override, since retry pushes the creator's workspace). Resets the first failed step and later ones and restarts the job; `409` while running or when the origin session is gone (then delete and republish) |
| `POST /api/code/projects/{id}/cancel` | Creator or team admin (`403` otherwise). Cancels a running publish (the step fails with `Cancelled`; builder/prover containers are destroyed as the job unwinds). A project left `publishing` with no job (daemon restart) is marked failed |
| `POST /api/code/projects/import` `{owner, name, branch?}` | Creates an imported project and its onboarding session (bound as `origin`) and starts the import pipeline; `202`. `400` invalid owner/name/branch, `409` the repo is already a project, `428` not connected |
| `POST /api/code/projects/{id}/rebuild` | Creator or team admin. Builds Env v(max+1) from the default branch tip (reason `Manual rebuild`); `202`. `409` while a pipeline runs or without a published env, `428` not connected |
| `POST /api/code/projects/{id}/check` | Creator or team admin. Awaiting merge: checks the onboarding PR now (merged → resume, closed → fail). Published: checks the default branch now (see Refresh). Returns the project |
| `POST /api/code/projects/{id}/sessions` `{title?}` | New session bound to `currentEnv`, provisioned from the env layer chain, fast-forwarded, `start-services.sh` replayed, then a non-blocking refresh check; `409` before an env is proven and `409` `Available after the onboarding PR is merged` while awaiting merge. Sessions keep starting on the current env during a rebuild |
| `DELETE /api/code/projects/{id}` | Creator or team admin. Stops a running pipeline first. `409` only while live `project` sessions exist; the origin binding and bindings of deleted sessions never block it (the origin session becomes standalone). Removes every env template first (`500` `Could not remove environment Env vN; try again` keeps the project). The GitHub repo is not deleted |

Chat turns use the ordinary `POST /api/studio/chat` with `appName: "astonish_cloud"`; history uses `GET /api/studio/sessions/{id}?app=astonish_cloud`. The container browser uses the existing `GET /api/sessions/{id}/browser` KasmVNC endpoint.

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

## Pipelines (P2, P3)

One engine (`pkg/api/code_pipeline.go`) runs every background job; `store.CodePipeline(kind)` gives the step order and `publish_state.kind` the kind. Jobs are detached from the request, one per project via an in-process registry. Every step transition is persisted to `publish_state`; the UI polls `GET /api/code/projects/{id}`, which returns the steps in pipeline order. No new SSE events.

| Kind | Started by | Steps |
|---|---|---|
| `publish` | Publish to GitHub | create_repo → push → codify → build → capture → prove → publish |
| `rebuild` | Rebuild button, refresh loop | fetch → codify → build → capture → prove → publish |
| `import` | Import page | connect → clone → onboard → branch → codify → build → capture → prove → pr → merge → publish |

| Step | What it does |
|---|---|
| `create_repo` | `GetRepo` must 404 (an existing repo is refused); `CreateRepo` under the user or org; records URLs and default branch |
| `push` | Container commit + bundle → host push (see Git transport); records the commit SHA |
| `fetch` | Host fetch of the default branch tip as a bundle; records the commit SHA |
| `connect` / `clone` / `onboard` / `branch` / `pr` / `merge` | Import steps (see [Import and onboarding](#import-and-onboarding-p3)) |
| `codify` | Reads `.astonish/env.yaml` **from the commit bundle that will be built** (host `git ls-tree` / `git show`, files ≤ 1 MiB), never from a container; when absent, `envbuilder.Detect` derives a recipe from the commit's files; an invalid recipe fails the step. Records the recipe hash and the lockfile hash |
| `build` | `envbuilder.Build` in a clean builder session from the base chain (see Environment recipe) |
| `capture` | Persists the captured layer as template `code-<slug>-env-v<N>` and writes the `CodeEnvVersion` (status building, reason, lock hash) |
| `prove` | `envbuilder.ProveWith` in a fresh session from base + layer: start script, ready ports, smoke checks, test baseline |
| `publish` | Env version → proven; the previous current version → superseded; project `current_env = N`, status ready; then env GC |

**Resume.** Outputs that live only in the job's memory are declared per step (`codeStepNeeds`): codify needs the bundle (push / fetch / branch), build needs the bundle and the recipe, capture needs the build artifact, prove needs the recipe. A run (retry, or resume after the merge gate) starts at the first step that is not done and moves back to the earliest producer of any output a later step needs; every step from there runs. So a prove failure re-runs from the bundle producer, a recaptured layer is always proven again before it is published, and resuming at `publish` or `merge` rebuilds nothing. Persisted steps (create_repo, connect, clone, onboard, pr, merge, publish) never force earlier reruns.

**Merge gate.** A step may park the job with `errCodeAwaitingMerge`: the step becomes `waiting`, the project `awaiting_merge`, and the job ends without failing.

A failed step marks the project failed with the step's log tail and error. **Retry** resets the failed step and the later ones and resumes by the rule above; publish retries need the origin session running only when they resume at `push`.

- **Job registry.** `codeJobStart(id, parent)` creates the job's cancellable context and registers it atomically, before any state is written (Retry and Rebuild register before resetting steps), so a Cancel arriving at job start is never lost. A cancelled job ends with `Cancelled` and no step left `running`.
- **Final writes** (step state, env version failed) use a context that is never cancelled, so cancellation cannot drop them.
- **Authorization.** Retry is creator-only; Cancel, Delete, Rebuild and Check allow the creator or a team admin; a project without a creator is admin-only.
- **Names.** The owner must be a valid GitHub login and is path-escaped in API calls. The project slug is derived from owner and name; when it collides with a different repository a numeric suffix (`-2` … `-9`) is added (shared by publish and import).

## Import and onboarding (P3)

`POST /api/code/projects/import` creates the project (`source: import`) and a Code Cloud chat session titled `Onboard owner/name`, bound as the project's `origin` session, so the user can open it and watch or help the agent. The default branch is the one requested, else the repository's.

| Step | What it does |
|---|---|
| `connect` | `GetRepo`; a 404 fails with `repository owner/name not found or no access`; records URLs, visibility and default branch |
| `clone` | Provisions the onboarding session from `@base`, fetches the default branch as a bundle **on the host**, pushes the bundle into the container, checks it out and links `origin` (token-free URL). The token never enters the container |
| `onboard` | In order: a valid `.astonish/env.yaml` plus its start script → used as is; only `.astonish/start-services.sh` → `envbuilder.Detect` on the checkout writes `env.yaml` (no AI); otherwise one agent turn in the onboarding session (`CodeCloudOnboardingPrompt`): inspect the repo, install toolchains, packages and the services it needs (Postgres, Redis, …) **inside the container**, write `env.yaml` and an idempotent `start-services.sh`, run it, never write secrets. The step fails unless a valid recipe and start script exist afterwards; the reply tail is kept as `onboardNote` |
| `branch` | Commits **only `.astonish/`** in the container onto `astonish/onboarding` (refusing `.env*`), bundles that commit (named after the base branch, so the env checkout sits on it and later fast-forwards to the merge) and force-pushes the branch from the host — force only on the branch Astonish owns. A repository that already had everything builds the default branch as is and opens no PR |
| `pr` | Opens `Astonish: onboard environment` from `astonish/onboarding` into the default branch, idempotent (a 422 falls back to listing the open PR for that head) |
| `merge` | Required gate: merged → done; closed without merging → fails (`Reopen it or delete the project`); open → `waiting` / `awaiting_merge` |

- **Agent turn.** `codeRunAgentTurn` runs the ordinary `StudioChatHandler` in-process for the onboarding session as the importing user, with `AutoApprove` for that turn only; the turn executes inside the isolated onboarding container (the security boundary). It is bounded by a 20 min budget and stopped on cancel.
- **Bounded repair.** When `build` or `prove` of an import fails with a build/proof step error, the failure is handed back to the agent (`CodeCloudOnboardingRepairPrompt`) up to 3 times; each attempt resets from `branch`. When attempts run out the step fails with the error plus `Open the onboarding session to fix .astonish/env.yaml, then Retry.` Retry resets the counter.
- **Merge checks.** Resuming happens when a check finds the PR merged: the creator's project-page poll (at most every 15 s), `POST …/check` ("Check now"), and the refresh loop. Only `merge` and `publish` run on resume.
- **Sessions wait.** Project session creation returns `409` while the project is `awaiting_merge`.

## Git transport (P2)

- Inside the origin container Astonish (not the agent) runs `git init`/`add`/`commit` with no credentials, writing a default `.gitignore` (node_modules, .codegraph, dist, build, .venv, __pycache__, *.log, .env*, keeping .env.example) when none exists. Publishing is refused if a `.env*` file would be committed.
- It writes `git bundle create /tmp/astonish-publish.bundle HEAD main`; the daemon pulls it with `Backend.PullFile` into a 0700 temp dir.
- The daemon clones the bundle bare into another 0700 temp dir and pushes `main` with an ephemeral `GIT_ASKPASS` script; the token is only in that git child's environment — never in a URL, git config, argv or logs, and it is scrubbed from errors. `git` must be installed on the daemon host.
- The same bundle seeds the builder. This matches the planned secret sidecar/proxy direction: containers never hold credentials.

## Environment recipe (P2)

- `.astonish/env.yaml` (version 1) is the source; the template is the built artifact. Fields: `packages` (apt), `install`, `build`, `start` (default `.astonish/start-services.sh`), `ready` (`port`, `path`, `timeout_sec`), `toolchains`, `env` (non-secret only; secret-looking keys are rejected). `CodeCloudSystemContext` asks the agent to keep it current.
- **Clean build** (`pkg/envbuilder.Build`): builder session `envb-*` from the base chain (tenant-scoped) → clone the bundle into the workspace, set `origin` to the token-free URL → apt packages, install, build → **secret scan** (fails closed on `.env*` files or any token substring in the workspace, `/root`, `/etc`, `/tmp`; the pattern is pushed as a file and never echoed) → cleanup → `SaveSessionAsTemplate` (+ `AliasLayer` on Docker) → destroy the builder.
- **Prove** (`envbuilder.ProveWith`): fresh session `envp-*` from `base chain + layer`, run the start script, wait for every ready port (or, with no ready ports, require a git checkout), then run the smoke checks and the test command, destroy. Only then is the version marked proven.
- **Smoke checks** (P3, `smoke: [{port, path, expect}]`): HTTP GET in the fresh container must answer < 400 and contain `expect` when set; any failure fails the proof.
- **Test baseline** (P3, `test: "<command>"`): runs once in the workspace; the exit code and output tail are stored as the version's `test_baseline` and never fail the proof.
- **Lockfile hash** (P3): sha256 over the commit's lockfiles (`package-lock.json`, `pnpm-lock.yaml`, `yarn.lock`, `go.sum`, `uv.lock`, `poetry.lock`, `requirements.txt`, `Pipfile.lock`, `Gemfile.lock`, `Cargo.lock`, `composer.lock`, `.tool-versions`, `.nvmrc`, `.python-version`, `mise.toml`); with the recipe hash it decides whether a new commit needs a rebuild.

## Project sessions (P2)

- `POST /api/code/projects/{id}/sessions` creates the chat session and a `project` binding pinned to `current_env`. `codeSandboxSelection` checks the binding first and uses the proven env's layer chain instead of the team-template/base chain; standalone sessions are unchanged. It fails closed: when a bound session's Env vN is missing, not proven or has an empty chain (or the store errors), session creation/resume fails with `project environment Env vN is not available` instead of booting the default template.
- After provisioning, the daemon fetches the default branch (askpass), bundles it, pushes the bundle into the container and runs `git merge --ff-only` (best effort), then replays `start-services.sh`. No install step runs: dependencies come from the template.
- Running sessions keep the version they started on. The origin session keeps its own container (binding role `origin`, env version 0).

## Refresh (P3)

The daemon keeps environments in step with the default branch by polling; nothing calls back from GitHub.

- **Loop.** `pkg/daemon/code_cloud_refresh.go` runs every `ASTONISH_CODE_REFRESH_INTERVAL` (Go duration, default `5m`; `0` disables; minimum `5s`; first tick ≤ 20 s after start; ticks never overlap). Not started in API daemon mode. It walks every active org and team like `MultiTenantScheduler`, putting the team's stores and tenant identity on the context, and calls `api.CodeCloudRefreshTeam`.
- **Per project** (idle ones only, using the **creator's** stored GitHub token; projects without one are skipped): awaiting merge → the merge check above; published (ready, or failed with a current env) → `codeRefreshProject`.
- **`codeRefreshProject`**: `git ls-remote` of the default branch on the host (askpass, token scrubbed) → records `remote_sha` and `checked_at`. When the tip differs from the current env's commit and was not evaluated yet, it fetches the commit, reads its recipe and lockfiles, and starts a rebuild with reason `env.yaml changed` (recipe hash differs) or `lockfile changed` (lock hash differs). App-only commits just update `remote_sha`; sessions fast-forward on boot as before. A rebuild that failed for a commit is not retried for that same commit (`publish_state.sourceSha`); a newer commit is tried again. An invalid recipe in a commit is left to a manual rebuild.
- **Session start** also runs a non-blocking check of the project (2 min budget). `POST …/check` runs one immediately.

## Environment GC (P3)

- **Retention** (after every successful publish, best effort, never fails it): keep the current version, the 2 newest superseded versions, building versions, and any version a project session that still exists is pinned to (unknown session state counts as in use). Older superseded and failed versions are deleted.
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
- `git_push`/`git_pull` are daemon-side native tools added to Code Cloud chat turns (`StudioChatRuntimeRequest.NativeTools`). `CodeCloudSystemContext` tells the agent to use them, never shell `git push`, and to point at Publish to GitHub for unpublished sessions instead of asking for a repository.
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

## UI module (`web/src/code/`)

A separable module that only reuses exported chat primitives (`connectChat`, `connectChatStream`, `PlanPanel`, `ToolActivityBlock` + `buildChronologicalActivityRenderIndex`, `planState.ts`, markdown components, `ui/*`). `StudioChat.tsx` is not modified.

| File | Role |
|---|---|
| `CodeApp.tsx` | Layout: sessions sidebar + home or session view; polling while sessions start/run |
| `CodeHome.tsx`, `CodeComposer.tsx`, `codeModes.ts`, `pendingTurn.ts` | Hero composer, Normal/Plan segmented control (Shift+Tab toggles; Plan sends `graphPlanMode`), Auto-approve, suggestion chips; first-turn hand-off |
| `CodeSessionView.tsx` | Header (status, Pause/Resume, two-step Delete, panel toggle), transcript, docked composer, resizable Sandbox panel |
| `useCodeChat.ts` | `applyCodeEvent` pure reducer + `historyToCodeMessages`: one ordered source of truth for live, reconnect and restore |
| `CodeTranscript.tsx` | User and agent bubbles with Studio `markdown-body` typography, folded tool activity (restore keeps only rendered types so artifact receipts don't split folds), plan card, approvals, notices, errors with Retry |
| `SandboxPanel.tsx`, `PreviewPane.tsx`, `FilesPane.tsx`, `BrowserPane.tsx` | Preview · Terminal · Files · Browser; panes stay mounted; paused → "Container stopped" |
| `../components/SandboxTerminal.tsx` | Shared xterm/WebSocket PTY client (team container terminal is a thin wrapper) |
| `GitHubConnect.tsx` | Device-flow card: not configured, connect, code + verification link with polling, expired/denied with Try again, connected / disconnect |
| `PublishDialog.tsx` | Owner, repository name (validated, prefilled from the title), visibility; inline server errors; navigates to the project page |
| `ProjectView.tsx`, `PublishPipeline.tsx` | `#/code/p/:id`: header with repo link, source and Env badge, the server-ordered pipeline of the current kind with durations, log tails and Retry, the awaiting-merge banner (PR link, Check now), sessions list and New session (disabled while awaiting merge) |
| `EnvVersionsCard.tsx` | Environment versions table (version, status, commit, size, proven, reason, expandable test baseline) and Rebuild |
| `ImportProjectView.tsx` | `#/code/import`: GitHub connect card or owner select, searchable repo list with an `owner/name` fallback, branch, Import and onboard |
| `CodeSidebar.tsx`, `CodeComposer.tsx` | Projects group above Sessions (status dot, lock while awaiting merge, header `+` to import, per-project `+` new session, nested sessions); home target picker lists projects with a proven env; the home screen links to import |

## Forward compatibility

| Later phase | Builds on |
|---|---|
| Webhooks / GitHub App | Would only replace the polling trigger; the rebuild pipeline and the merge gate stay the same |
| Cross-session services | Services stay inside each project container today; connecting sessions of different microservices is deferred |
| Secret sidecar / proxy | Replaces the daemon-side push; containers still never see tokens |
| P4 process engine | PlanRuntime snapshots are the base for `pkg/process`; mode selector gains Factory |
| Standalone shell | `web/src/code` mounted by a second Vite entry; it depends only on `/api/code/*` and `/api/studio/chat` |

## Verification harness

`tests/codecloudsmoke` drives a freshly started daemon (no model required). Each phase registers its own stage file; `main.go` holds shared helpers.

```bash
bash tests/codecloudsmoke/run.sh all          # github, import, lifecycle, preview, publish, rebuild, refresh, runtime, ui, ui-projects, ui-session
ASTONISH_CC_LLM=1 bash tests/codecloudsmoke/run.sh runtime,import-agent   # adds a real Plan model turn and agent onboarding
```

For `all`, `github`, `publish`, `rebuild`, `import`, `import-agent` or `refresh`, `run.sh` also builds and starts `tests/codecloudsmoke/fakegithub` (device flow, REST incl. repos and pulls, `file://` bare remotes, `/__fake/seed` and `/__fake/merge`) and points the daemon at it via the `ASTONISH_GITHUB_*` variables. The `publish` stage publishes a session, waits for every pipeline step, clones the pushed repo on the host, checks that the fake token appears in no API body or repo file, boots a project session from Env v1 (install marker present without reinstall) and loads its preview. `run.sh` builds the binary, refuses to start when the port (`ASTONISH_CC_PORT`, default 9494) is already in use, starts `astonish daemon run --port`, waits for `/api/sandbox/status`, runs the stages and stops only the daemon it started.

P3 stages: `rebuild` (publish → Rebuild → Env v2 proven, v1 superseded, a session on v2 serves the new page, project delete removes it); `import` (seed a repo with only `start-services.sh` → import → awaiting merge with a PR and blocked sessions → fake merge → Env v1, main contains `.astonish/env.yaml`, a session serves the page); `refresh` (`ASTONISH_CODE_REFRESH_INTERVAL=5s`: an app-only host commit only updates `remoteSha`; an `env.yaml` commit produces Env v2 `env.yaml changed` with no API call); `import-agent` runs the onboarding agent and is skipped unless `ASTONISH_CC_LLM=1`.
