# Code Cloud (P1–P2)

Code Cloud is the browser counterpart of `astonish code`: the same code-mode agent, tools, codegraph and Normal / Plan modes (Plan is the TUI's codegraph-guided plan mode, sent as `graphPlanMode`), but every action happens inside an isolated per-session sandbox container instead of the user's machine. P1 covers standalone ("from scratch") sessions inside Studio. P2 adds Publish to GitHub: a session becomes a GitHub repository plus a team-visible Project whose environment is rebuilt in a clean container, proven in a fresh one and saved as a versioned template (Env vN) that new project sessions boot from. Importing existing repos and the process engine are later phases (see [Forward compatibility](#forward-compatibility)).

## Scope (P1–P2)

| In | Out (later phases) |
|---|---|
| Code area in Studio (`#/code`, `#/code/s/:id`, `#/code/p/:id`) | Import existing repos, template refresh / webhooks (P3) |
| Session = chat session + sandbox container from the base layer chain | Follow-up pushes / PRs from project sessions (P4) |
| Normal and Plan per turn (Plan = codegraph-guided `graphPlanMode`, as in the TUI); plan approval | Multi-layer template chains, template GC (P3+) |
| In-container codegraph, tools, stdio MCP | Factory mode / process engine / Orchestrator (P4) |
| Token-gated live previews of any listening port | Standalone (non-Studio) shell |
| Session terminal, files, container browser (KasmVNC) | |
| Pause / resume (replays `.astonish/start-services.sh`) / delete | |
| P2: GitHub device-flow connection, Publish pipeline, Projects, Env vN templates, project sessions | |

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

P1 added no tables. P2 adds three team-scope Ent tables (`ent/team/schema/code_*.go`, created by the team `Schema.Create` auto-migrate; no SQL files). Projects are team-visible; sessions stay personal.

| Concept | Stored as |
|---|---|
| Cloud session | Chat session with app name `astonish_cloud` in the existing session store (personal store or file store) |
| Container state, exposed ports, base domain | Existing `sandbox_sessions` row (tenant-scoped registry), same ID as the chat session |
| Session metadata | `{"code_cloud":{"target":"scratch","workspace":...}}` — room for P2 `project_id` / `env_version` |
| Run contract | `<workspace>/.astonish/start-services.sh` inside the container |
| Project (P2) | `code_projects`: slug, repo owner/name/URLs, default branch, `current_env`, `status` (publishing/ready/failed), `publish_state` (ordered steps with status, timestamps, log tail ≤ 8 KiB, error), origin session, creator |
| Env version (P2) | `code_env_versions`: (project, version) unique; template slug, layer ID, layer chain, commit SHA, `env.yaml` hash, size, status (building/proven/failed), proof log, proven at |
| Session binding (P2) | `code_session_bindings`: chat session ID → project, env version (0 for the origin session), role `origin`/`project`, user |
| Env template (P2) | Ordinary team-scope `SandboxTemplate` row `code-<project-slug>-env-v<N>` (parent `@base`, top layer = captured layer) persisted with `persistTemplateArtifact`; kept when a project is deleted (no template GC in P2) |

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
| `POST /api/code/sessions/{id}/publish` `{owner, ownerType, name, private}` | Creates the project, binds the session as `origin`, starts the publish job; `202`. Body capped at 64 KiB. `428` not connected, `409` agent working / session paused / already bound / the same owner+name already a project, `400` invalid name or owner (must be a GitHub login) |
| `GET /api/code/projects` · `GET /api/code/projects/{id}` | Team projects with ordered pipeline steps, the caller's own bound sessions, and the current env summary; polled by the UI |
| `POST /api/code/projects/{id}/retry` | Creator only (`403` otherwise; no admin override, since retry pushes the creator's workspace). Resets the first failed step and later ones and restarts the job; `409` while running or when the origin session is gone (then delete and republish) |
| `POST /api/code/projects/{id}/cancel` | Creator or team admin (`403` otherwise). Cancels a running publish (the step fails with `Cancelled`; builder/prover containers are destroyed as the job unwinds). A project left `publishing` with no job (daemon restart) is marked failed |
| `POST /api/code/projects/{id}/sessions` `{title?}` | New session bound to `currentEnv`, provisioned from the env layer chain, fast-forwarded, `start-services.sh` replayed; `409` before an env is proven |
| `DELETE /api/code/projects/{id}` | Creator or team admin. Stops a running publish first. `409` only while live `project` sessions exist; the origin binding and bindings of deleted sessions never block it (the origin session becomes standalone). The GitHub repo is not deleted |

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

## Publish pipeline (P2)

`POST /api/code/sessions/{id}/publish` runs a background job (detached from the request; one job per project via an in-process registry). Every step transition is persisted to `publish_state`; the UI polls `GET /api/code/projects/{id}`. No new SSE events.

| Step | What it does |
|---|---|
| `create_repo` | `GetRepo` must 404 (an existing repo is refused); `CreateRepo` under the user or org; records URLs and default branch |
| `push` | Container commit + bundle → host push (see Git transport); records the commit SHA |
| `codify` | Reads `.astonish/env.yaml`; when absent, `envbuilder.Detect` derives a recipe from the workspace root (lockfiles, start script ports); invalid YAML fails the step |
| `build` | `envbuilder.Build` in a clean builder session from the base chain (see Environment recipe) |
| `capture` | Persists the captured layer as template `code-<slug>-env-v<N>` and writes the `CodeEnvVersion` (status building) |
| `prove` | `envbuilder.Prove` in a fresh session from base + layer: runs `start-services.sh`, waits for every ready port (HTTP < 500) |
| `publish` | Env version → proven; project `current_env = N`, status ready |

A failed step marks the project failed with the step's log tail and error. **Retry** resets the failed step and the later ones; done steps are skipped except `push`/`codify`/`build`, whose outputs (bundle, recipe, layer) live only in the job's memory — the push is skipped when the commit is unchanged. Once any step runs, every later step runs too, so a recaptured layer is always proven again before it is published.

- **Job registry.** `codeJobStart(id, parent)` creates the job's cancellable context and registers it atomically, before any state is written (Retry registers before resetting steps), so a Cancel arriving at job start is never lost. A cancelled job ends with `Cancelled` and no step left `running`.
- **Final writes** (step state, env version failed) use a context that is never cancelled, so cancellation cannot drop them.
- **Authorization.** Retry is creator-only; Cancel and Delete allow the creator or a team admin.
- **Names.** The owner must be a valid GitHub login and is path-escaped in API calls. The project slug is derived from owner and name; when it collides with a different repository a numeric suffix (`-2` … `-9`) is added.

## Git transport (P2)

- Inside the origin container Astonish (not the agent) runs `git init`/`add`/`commit` with no credentials, writing a default `.gitignore` (node_modules, .codegraph, dist, build, .venv, __pycache__, *.log, .env*, keeping .env.example) when none exists. Publishing is refused if a `.env*` file would be committed.
- It writes `git bundle create /tmp/astonish-publish.bundle HEAD main`; the daemon pulls it with `Backend.PullFile` into a 0700 temp dir.
- The daemon clones the bundle bare into another 0700 temp dir and pushes `main` with an ephemeral `GIT_ASKPASS` script; the token is only in that git child's environment — never in a URL, git config, argv or logs, and it is scrubbed from errors. `git` must be installed on the daemon host.
- The same bundle seeds the builder. This matches the planned secret sidecar/proxy direction: containers never hold credentials.

## Environment recipe (P2)

- `.astonish/env.yaml` (version 1) is the source; the template is the built artifact. Fields: `packages` (apt), `install`, `build`, `start` (default `.astonish/start-services.sh`), `ready` (`port`, `path`, `timeout_sec`), `toolchains`, `env` (non-secret only; secret-looking keys are rejected). `CodeCloudSystemContext` asks the agent to keep it current.
- **Clean build** (`pkg/envbuilder.Build`): builder session `envb-*` from the base chain (tenant-scoped) → clone the bundle into the workspace, set `origin` to the token-free URL → apt packages, install, build → **secret scan** (fails closed on `.env*` files or any token substring in the workspace, `/root`, `/etc`, `/tmp`; the pattern is pushed as a file and never echoed) → cleanup → `SaveSessionAsTemplate` (+ `AliasLayer` on Docker) → destroy the builder.
- **Prove** (`envbuilder.Prove`): fresh session `envp-*` from `base chain + layer`, run the start script, wait for every ready port (or, with no ready ports, require a git checkout), destroy. Only then is the version marked proven.

## Project sessions (P2)

- `POST /api/code/projects/{id}/sessions` creates the chat session and a `project` binding pinned to `current_env`. `codeSandboxSelection` checks the binding first and uses the proven env's layer chain instead of the team-template/base chain; standalone sessions are unchanged. It fails closed: when a bound session's Env vN is missing, not proven or has an empty chain (or the store errors), session creation/resume fails with `project environment Env vN is not available` instead of booting the default template.
- After provisioning, the daemon fetches the default branch (askpass), bundles it, pushes the bundle into the container and runs `git merge --ff-only` (best effort), then replays `start-services.sh`. No install step runs: dependencies come from the template.
- Running sessions keep the version they started on. The origin session keeps its own container (binding role `origin`, env version 0).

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
| `ProjectView.tsx`, `PublishPipeline.tsx` | `#/code/p/:id`: header with repo link and Env badge, seven-step pipeline with durations, log tails and Retry, sessions list and New session |
| `CodeSidebar.tsx`, `CodeComposer.tsx` | Projects group above Sessions (status dot, `+` new session, nested sessions); home target picker lists projects with a proven env |

## Forward compatibility

| Later phase | Builds on |
|---|---|
| P3 import | Reuses projects and `pkg/envbuilder` (Detect → Build → Prove) with the workspace seeded by a daemon-side clone |
| P3 refresh / webhooks | Needs inbound reachability (or polling); a new commit/lockfile builds Env vN+1 through the same pipeline; running sessions keep their pinned version |
| Secret sidecar / proxy | Replaces the daemon-side push; containers still never see tokens |
| P4 process engine | PlanRuntime snapshots are the base for `pkg/process`; mode selector gains Factory |
| Standalone shell | `web/src/code` mounted by a second Vite entry; it depends only on `/api/code/*` and `/api/studio/chat` |

## Verification harness

`tests/codecloudsmoke` drives a freshly started daemon (no model required). Each phase registers its own stage file; `main.go` holds shared helpers.

```bash
bash tests/codecloudsmoke/run.sh all          # github, lifecycle, preview, publish, runtime, ui, ui-projects, ui-session
ASTONISH_CC_LLM=1 bash tests/codecloudsmoke/run.sh runtime   # adds a real Plan (graphPlanMode) model turn
```

For `all`, `github` or `publish`, `run.sh` also builds and starts `tests/codecloudsmoke/fakegithub` (device flow, REST, `file://` bare remotes) and points the daemon at it via the `ASTONISH_GITHUB_*` variables. The `publish` stage publishes a session, waits for every pipeline step, clones the pushed repo on the host, checks that the fake token appears in no API body or repo file, boots a project session from Env v1 (install marker present without reinstall) and loads its preview. `run.sh` builds the binary, refuses to start when the port (`ASTONISH_CC_PORT`, default 9494) is already in use, starts `astonish daemon run --port`, waits for `/api/sandbox/status`, runs the stages and stops only the daemon it started.
