# Code Cloud (P1)

Code Cloud is the browser counterpart of `astonish code`: the same code-mode agent, tools, codegraph and Normal / Plan modes (Plan is the TUI's codegraph-guided plan mode, sent as `graphPlanMode`), but every action happens inside an isolated per-session sandbox container instead of the user's machine. P1 covers standalone ("from scratch") sessions inside Studio. Projects, GitHub publishing, env templates and the process engine are later phases (see [Forward compatibility](#forward-compatibility)).

## Scope (P1)

| In | Out (later phases) |
|---|---|
| Code area in Studio (`#/code`, `#/code/s/:id`) | Projects, Publish to GitHub (P2) |
| Session = chat session + sandbox container from the base layer chain | Env templates / project images (P2) |
| Normal and Plan per turn (Plan = codegraph-guided `graphPlanMode`, as in the TUI); plan approval | Import existing repos (P3) |
| In-container codegraph, tools, stdio MCP | Factory mode / process engine / Orchestrator (P4) |
| Token-gated live previews of any listening port | Standalone (non-Studio) shell |
| Session terminal, files, container browser (KasmVNC) | |
| Pause / resume (replays `.astonish/start-services.sh`) / delete | |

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

No new tables or Ent schemas.

| Concept | Stored as |
|---|---|
| Cloud session | Chat session with app name `astonish_cloud` in the existing session store (personal store or file store) |
| Container state, exposed ports, base domain | Existing `sandbox_sessions` row (tenant-scoped registry), same ID as the chat session |
| Session metadata | `{"code_cloud":{"target":"scratch","workspace":...}}` — room for P2 `project_id` / `env_version` |
| Run contract | `<workspace>/.astonish/start-services.sh` inside the container |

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

## Forward compatibility

| Later phase | Builds on |
|---|---|
| P2 projects / Publish to GitHub | `code_cloud` metadata gains `project_id`; sidebar gains a Projects group; the disabled "No project" pill becomes a picker |
| P2 env templates | Provisioning switches from the base layer chain to `GetOrCreateWithChain` with the project's template; `.astonish/start-services.sh` is the template bootstrap file; `env_version` metadata |
| P3 import | Same session model with `target: "repo"`; workspace seeded by clone |
| P4 process engine | PlanRuntime snapshots are the base for `pkg/process`; mode selector gains Factory |
| Standalone shell | `web/src/code` mounted by a second Vite entry; it depends only on `/api/code/*` and `/api/studio/chat` |

## Verification harness

`tests/codecloudsmoke` drives a freshly started daemon (no model required). Each phase registers its own stage file; `main.go` holds shared helpers.

```bash
bash tests/codecloudsmoke/run.sh all          # lifecycle, preview, runtime, ui, ui-session
ASTONISH_CC_LLM=1 bash tests/codecloudsmoke/run.sh runtime   # adds a real Plan (graphPlanMode) model turn
```

`run.sh` builds the binary, refuses to start when the port (`ASTONISH_CC_PORT`, default 9494) is already in use, starts `astonish daemon run --port`, waits for `/api/sandbox/status`, runs the stages and stops only the daemon it started.
