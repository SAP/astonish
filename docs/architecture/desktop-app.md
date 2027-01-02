# Astonish Desktop App (Phase 0)

Astonish Desktop is a Tauri v2 application that is **local-first**. With no
platform, no daemon and no login it is a local coding app that works on folders
on the user's computer, using the same Astonish install and configuration as
the `astonish code` terminal app. Connecting to an Astonish platform is an
optional, later add-on.

Phase 0 delivers the foundation: the app window, a supervised local engine
process, the local-first UI shell (repositories list, configured model,
installing the `astonish` command) and streaming spikes. Local Code sessions,
platform connection and Studio areas arrive in later phases.

## Decisions

| # | Decision |
|---|---|
| D0 | Local-first. The app is fully usable with no platform; connecting adds features and never blocks local ones. |
| D1 | The UI is bundled in the app (one UI for local and remote). On connect, an incompatible server version is refused. |
| D2 | Remote servers are reached through a loopback gateway in the sidecar, so tokens never reach JavaScript (later phase). |
| D3 | Platform login uses native-client OAuth (Authorization Code + PKCE) in the system browser; tokens live in the OS keychain (later phase). |
| D4 | Local Code runs one child process per active session, supervised by the sidecar; several folders run in parallel (later phase). |
| D5 | One Code UI with a host abstraction: This Mac (local engine) and Cloud (`/api/code`) (later phase). |
| D6 | Remote content must never reach the local engine: separate loopback origins, per-launch secrets held by Rust, strict Origin checks and CSP, native commands only for the bundled origin. |
| D7 | Local Code uses the local providers in the shared `config.yaml` first; a connected server as model gateway is optional and later. |
| D8 | Run location (This Mac / Cloud) is chosen per session at start. |
| D9 | Repositories are matched across locations by normalized git remote. |
| D10 | **Code** is the main section: one Code UI for Code Local and Code Cloud (D5, D8), which behaves according to where the work runs. The other platform features (Chat, Flows, Bots, Apps, Slides) are sections of the same window, tabs in the title bar next to Code, shown only while a platform is signed in. Tutorials (`/tutorial`) are not part of the desktop app for now. |

## Process model

```
Tauri app (Rust) ──spawn sidecar──► astonish desktop-engine
   │  stdin line 1: 64-hex per-launch token (stdin stays open)
   │  stdout line 1: {"event":"ready","port":N,"version":"…","api":"local/v1"}
   │  engine_info → {baseUrl:"http://127.0.0.1:N", token}
   ▼
Webview (web/dist-desktop) ── Authorization: Bearer <token>, Origin tauri://localhost ──► /local/v1/*
```

- The Rust supervisor (`desktop/src-tauri/src/engine.rs`) spawns the bundled
  binary (`bundle.externalBin = binaries/astonish`) with `desktop-engine`, writes
  a fresh 32-byte random token (hex) as the first stdin line, and waits up to
  15 s for the ready line. Termination before ready, or no ready line in time,
  is reported to the UI as "Local engine failed to start" with the last log lines.
  The timeout path records the failure and kills the child under one lock
  (`fail_and_stop`), so the reason survives instead of reading as "not running".
- **Generations.** Every start, stop and timeout bumps a generation counter;
  stdout, termination and watchdog events from an older generation are
  ignored, so a restart cannot be confused by the previous child.
- **Crash after ready.** An unexpected exit emits the Tauri event
  `engine://terminated`; the UI also treats a network failure (`TypeError`)
  as a lost engine. Either way it forgets the cached URL/token and shows the
  failure screen with Retry.
- **Shutdown:** the engine treats stdin EOF as "the parent is gone" and exits
  (3 s graceful HTTP shutdown). On app exit the supervisor also kills the
  child. Tested by `tests/desktopsmoke/app.sh`: quitting the app leaves no
  engine process.
- **Logs:** the engine never writes logs to stdout (stdout is the protocol
  channel). It logs to `<configDir>/logs/desktop-engine.log`: method, path and
  Origin of each request, never headers or bodies. `desktop-engine` is skipped
  by the CLI update check, like `node` and `file-service`.
- Tauri commands: `engine_info` (waits ≤ 15 s for ready), `engine_logs` (last
  200 stderr/diagnostic lines), `restart_engine` (async, off the main thread).
- **Version.** `desktop/scripts/prepare-sidecar.sh` stamps
  `cmd/astonish.Version` from `$VERSION` or `git describe`, so the ready line,
  `/health` and `astonish --version` report a real version.

## Local API `local/v1`

All routes are JSON; errors are `{"error": msg}`.

| Route | Result |
|---|---|
| `GET /local/v1/health` | `{status:"ok", version, configDir}` |
| `GET /local/v1/config/summary` | `{configDir, configFile, configExists, defaultProvider, defaultModel, configured, providers[]}`. Provider instance names only; never keys or secrets. `configured` = default provider set and present in `providers` |
| `GET /local/v1/repositories` | `{repositories:[{id, name, path, branch, remote, isGit, missing, addedAt}]}` sorted by name, then path. Git branch/remote and `missing` are computed on read (each git call bounded to 2 s, at most 4 repositories in parallel) |
| `POST /local/v1/repositories {path}` | `201` repository; `400` for an empty, relative, missing or non-directory path; `409 {error:"already added", repository}` for a duplicate (same canonical path, symlinks resolved) |
| `DELETE /local/v1/repositories/{id}` | `204`, or `404`. Only the list entry is removed; the folder is never touched |
| `GET /local/v1/cli/status` | `{onPath, pathBinary, pathVersion, isBundledLink, bundledBinary, targetPath, targetExists, targetIsLink, targetIsDir, targetBroken, bundleTransient}` |
| `POST /local/v1/cli/install {replace}` | `200` status. `409 {error, status}` with `error` = `target_is_file` (regular file, `replace` false), `target_is_foreign_link` (symlink to another binary or a dangling link, `replace` false), `target_is_directory` (never replaced) or `bundle_not_installed` (app runs from App Translocation, a disk image or a temp dir). `400 {error:"cancelled"}` when the admin prompt was cancelled; `501 {error:"unsupported_os"}` outside macOS (Phase 0) |
| `GET /local/v1/spike/sse?count=N` | `event: tick` every 500 ms, then `event: done` (N ≤ 600) |
| `GET /local/v1/spike/ws?token=` | WebSocket echo (browsers cannot send headers on WebSocket upgrades, so the token may be a query parameter here only) |

The UI's single source of truth for this contract is
`web/src/desktop/localEngine.ts`.

## Security rules

- **Loopback only.** The engine listens on `127.0.0.1:0`; non-loopback listen
  addresses are refused.
- **Host check.** Requests whose `Host` is not loopback are rejected with `403`
  (DNS-rebinding guard).
- **Bearer token.** Every route requires `Authorization: Bearer <token>`
  (constant-time compare). The WebSocket spike also accepts `?token=`.
- **Origin allowlist.** If an `Origin` header is present it must be
  `tauri://localhost`, `http://tauri.localhost` or `https://tauri.localhost`;
  CORS responses echo only allowed origins and never allow credentials. The
  preflight's `Access-Control-Allow-Methods` comes from `corsMethods`
  (`GET, POST, PUT, PATCH, DELETE`, in `auth.go`): every method a route uses
  must be listed, or the webview's request is blocked before it reaches the
  engine (`settings.sh cors` checks a `PUT` with `Origin: tauri://localhost`).
  `--dev-origin=http://localhost:1420` is added **only by debug builds**
  (`cfg!(debug_assertions)` in Rust).
- **CSP** (`tauri.conf.json`): `default-src 'self'`; `connect-src` allows only
  `ipc:`, `http://ipc.localhost`, `http://127.0.0.1:*` and `ws://127.0.0.1:*`;
  no remote scripts.
- **Capabilities** (`capabilities/default.json`): window `main`, bundled
  origin only, `core:default`, `core:window:allow-start-dragging` (the title
  bar), `dialog:allow-open`, `dialog:allow-ask` and `notification:default`.
  The updater, process-restart and window-state plugins are used from Rust
  only, so the webview gets none of their permissions; it calls the app's
  `check_for_update` / `install_update` commands. JavaScript cannot spawn
  processes; the sidecar is started from Rust.
- Remote content (later phases) must never reach this engine (D6).
- `connect-src http://127.0.0.1:*` is broad on purpose in Phase 0 (the engine
  port is random per launch). When the platform gateway lands (D2/D6), pin the
  allowed origins to the actual engine and gateway ports at runtime.
- The `?token=` fallback exists only on the WebSocket spike and is never
  logged (only the path is logged). Real terminal WebSockets in later phases
  should use short-lived single-use tickets instead of the launch token.

## Shared install and configuration

- The engine resolves the config directory with `config.ConfigDirFromBase("")`
  (= `config.GetConfigDir()`) and reads `config.yaml` with
  `config.LoadAppConfigFromBase`, exactly like `astonish code`. It never writes
  `config.yaml`. There is no separate desktop config.
- Desktop-only state lives in `<configDir>/desktop/` (directory 0700):
  `repositories.json` `{version:1, repositories:[{id, path, addedAt}]}`,
  written atomically (temp file + rename) with mode 0600. `id` is the first 12
  hex characters of the SHA-256 of the canonical path.
- **`astonish` command.** `cli/install` links `/usr/local/bin/astonish` to the
  binary bundled in the app. If the directory is not writable, it runs
  `mkdir -p … && ln -sfn …` through the standard macOS administrator prompt
  (`osascript … with administrator privileges`). Re-installing an existing
  correct link is a no-op. **Anything else at the target needs explicit
  confirmation** (`replace: true`): a regular file, a symlink to another binary
  (for example Homebrew's) or a dangling link. A directory is never replaced.
  The TUI then runs the same binary with the same `config.yaml`.
- **Bundle location.** The link target is the running binary. Installing is
  refused while the app runs from a location that will disappear (macOS App
  Translocation, `/Volumes/…`, temp dirs); the UI asks the user to move the app
  to Applications first.
- **Race guard.** Without `replace`, the direct path uses a plain `symlink(2)`
  (fails if something appeared) and the elevated command re-checks
  `[ ! -e target ] && [ ! -L target ]` in the same shell before `ln -sfn`.
- Test hooks (never set by the app): `ASTONISH_DESKTOP_CLI_DIR` overrides the
  target directory, `ASTONISH_DESKTOP_FAKE_ELEVATOR=1` runs the install command
  without a prompt, `ASTONISH_DESKTOP_ALLOW_TRANSIENT_BUNDLE=1` allows a binary
  in a temp dir, and the hidden `--config-base` flag isolates the config
  directory.

## UI (local-first shell)

`web/desktop.html` → `web/src/desktop/main.tsx` → `DesktopApp`, built by
`web/vite.config.desktop.js` into `web/dist-desktop` (Studio's `App.tsx`,
`vite.config.js` and the embedded `web/dist` build are untouched).

- Engine state machine: `Connecting` ("Starting local engine…") → `Ready`, or
  `Failed` ("Local engine failed to start", error, engine logs, Retry →
  `restart_engine` → `Connecting`).
- Sidebar "Repositories": add (native folder dialog; cancel is a no-op;
  duplicates show "Already added"), branch or "not a git repository", Missing
  badge, inline remove confirmation ("Remove from list? Files are not
  deleted."). Footer: Settings.
- Title bar (`TitleBar.tsx`): the window uses macOS's overlay title bar
  (`titleBarStyle: Overlay`, `hiddenTitle`, traffic lights at 14,19), so the
  app draws the 38 px bar itself on every screen. Middle: the default model
  `provider · model` (opens Settings › Models & providers), "No model
  configured · Set up" (opens the guided setup), or "The Astonish configuration
  could not be read" when `config.yaml` exists but is invalid. Right: nothing
  until the engine is ready, then **Connect** (opens the Connect dialog) or,
  once signed in, the account pill and menu (see "Connect to a platform
  (Phase 4a)"). Empty space has
  `data-tauri-drag-region` (needs `core:window:allow-start-dragging`): it moves
  the window and a double-click zooms it.
- Opening a session shows its end: the transcript stays pinned to the bottom
  while it is pinned, also when content grows after the first render
  (markdown, code blocks, images, tool output) through a `ResizeObserver`;
  scrolling up unpins it ("Jump to latest").
- `CliInstallBanner`: hidden when the command already links to the bundled
  binary; "Terminal uses astonish at … (version)" when another binary is on
  PATH; "Move Astonish to the Applications folder…" for a transient bundle;
  otherwise an offer to install, with replace confirmation (file, foreign or
  broken link), a blocked state for a folder in the way, cancelled,
  error/Retry and installed states. Dismissal is stored in localStorage
  (`astonish-desktop-cli-banner-dismissed`).

## Build, run and smoke tests

CI: `.github/workflows/desktop.yml` (only when desktop files change) runs a
version-sync check (`desktop/scripts/check-version.sh`), `cargo check`,
`cargo test` (supervisor state machine) and `cargo audit` on macOS, and the Go
engine tests plus `tests/desktopsmoke/engine.sh` on Linux.

```bash
make desktop-sidecar      # go build → desktop/src-tauri/binaries/astonish-<rust host triple>
make desktop-dev          # tauri dev with Vite on :1420 (debug build allows that dev origin)
make desktop-build-debug  # unsigned debug Astonish.app under desktop/src-tauri/target/debug/bundle/macos/
make desktop-smoke        # tests/desktopsmoke/engine.sh + tests/desktopsmoke/app.sh
```

- `tests/desktopsmoke/engine.sh` builds the real binary and checks the ready
  line, 200/401/403, repositories add/duplicate/list/remove and persistence
  across restart, the SSE spike, exit on stdin close, and CLI install/replace
  into a temp directory with `astonish --version` through the link.
- `tests/desktopsmoke/app.sh` (macOS) launches the debug bundle with an
  isolated `XDG_CONFIG_HOME`, checks exactly one `astonish desktop-engine`
  child of the app, then quits the app and checks no engine is left.
- App version in `desktop/src-tauri/tauri.conf.json`, `Cargo.toml` and
  `desktop/package.json` must match `web/package.json`.
- Tauri build output, generated schemas, sidecar binaries and
  `web/dist-desktop` are git-ignored.

## Local Code sessions (Phase 1)

The app runs the same local agent as `astonish code`. Each open session is a
separate `astonish desktop-session` child process supervised by the engine; the
engine itself never runs an agent and no `localAgentBackend` is shared between
sessions.

### Process model

```
Webview --Bearer--> engine /local/v1/repositories/{rid}/sessions/{sid}/...
                      | list/history: launcher.DesktopSessionStore (no child)
                      +- turn/stream/stop/status --unix socket--> astonish desktop-session (one per session)
                                                                   +- sessionhost.Host -> localAgentBackend (rawEventTap) -> model + host tools
```

- `astonish desktop-session --dir <repo> [--session <id>] --socket <path>`
  (`cmd/astonish/desktop_session.go` → `launcher.RunDesktopSession`,
  `pkg/launcher/desktop_session.go`) builds the backend with
  `buildCodeBackend`, exactly like the TUI, so tools, config, credentials and
  session files are shared. Without `--session` it creates a session up front
  so the ready line carries its id. A session that belongs to a managed
  workspace is refused ("open it with astonish code").
- Handshake (same as the engine): the parent writes a per-launch token (≥ 32
  chars) as the first stdin line and keeps stdin open; the child prints one
  JSON ready line `{"event":"ready","socket":…,"sessionId":…,"api":"session/v1"}`;
  stdin EOF stops any run (5 s grace), closes the agent and removes the socket.
- The socket lives in a fresh `asde-*` directory with mode 0700 (the child
  refuses any other mode) and the socket itself is chmod 0600. Every request
  needs `Authorization: Bearer <token>`; any request with an `Origin` header
  is rejected with 403, so no browser can reach a child. Children are never on
  TCP.
- `pkg/desktop/sessionhost` is backend-neutral (unit-tested with a scripted
  fake agent). `Host` owns one run at a time: the event log, fan-out to
  subscribers (256-event buffer; a slow subscriber is dropped and reattaches
  for a replay), reattach, stop and the pending approval. The agent's own
  `done` is held back so every run ends with exactly one `done`, after any
  trailing `error`.
- **Approvals across a reopen.** A tool or folder authorization prompt is
  stored as an event with the `awaiting_approval` state delta (tool, kind,
  options, paths, args). The history projection (`eventsToMessages`) restores
  it as an `approval` message with those fields (`approvalOptions`,
  `approvalKind`, `approvalPaths`, `approvalArgs`; `content` keeps the prompt
  text, which Studio chat still shows as prose), so a reopened session shows
  the card again. When a session child starts on a session whose events end
  with such a prompt and no user message after it, the agent
  (`PendingRestorer.RestoredApproval`) sets the request pending on the
  session's authorization policy and the host takes it as its pending
  approval, so the next message is routed as the answer and resumes the tool
  call. The prompt's prose is not forwarded after the card live, and the
  transcript hides it after a restored card, so the card is the last thing
  shown. A stored answer ("The user authorized `x`…") reads as the decision
  line. A tool call with no result outside a running stream shows "No result"
  instead of a spinner.

### Child API `session/v1` (Unix socket)

| Method | Path | Response |
|---|---|---|
| POST | `/session/v1/turn` | Body `{message, graphPlanMode, approvedPlanExecution, autoApprove}` (max 4 MiB, message required). SSE `event: <type>` / `data: <json>` frames, flushed per event, ending with one `done`. 409 `busy` while a run is active (unless the message answers a sub-agent approval, see below). |
| GET | `/session/v1/stream` | Reattach: replay of the current/last run, then live events until `done`; 204 when the child has never run a turn. |
| GET | `/session/v1/status` | `{running, sessionId, pendingApproval}`. `sessionId` here (and in the ready line and `/info`) is the session's **root** id, the lock key, even after resuming a compacted session (the backend itself then runs on the compaction tip). |
| POST | `/session/v1/stop` | Cancels the active run (it still ends with `done`); 204. |
| GET | `/session/v1/history` | `{messages: StudioMessage[]}` |
| GET | `/session/v1/info` | `{sessionId, workingDir, branch, title, provider, model, configured}` |

### Engine routes (`/local/v1`, Phase 0 bearer/Origin/Host guard)

| Method | Path | Behavior |
|---|---|---|
| GET | `/repositories/{rid}/sessions` | Stored sessions (via the injected `engine.SessionStore`, no child) plus sessions of live children not yet on disk, newest first. Each `{id, title, updatedAt, messageCount, working, readOnly}`: `working` from the child's status, `readOnly` when another process holds the session lock. |
| POST | `/repositories/{rid}/sessions` | Starts a child for a new session; 201 `{session}` (title "New session"). 502 with the child's stderr tail when it fails to start. |
| GET | `.../sessions/{sid}/history` | Proxied to the child when one runs, otherwise read from the store (404 for unknown ids). |
| POST | `.../sessions/{sid}/turn` | Starts (resumes) the child on demand, then proxies. Concurrent turns for an idle session share one start (single flight). 423 `{"error":"read_only"}` when the session is locked by another process: pre-checked, or the child exits with code `sessionhost.ExitSessionLocked` (75). |
| GET | `.../sessions/{sid}/stream` | Proxied; 204 without a child. |
| GET | `.../sessions/{sid}/status` | Proxied; `{running:false}` without a child. |
| POST | `.../sessions/{sid}/stop` | Proxied; 204 without a child. |

Without a child, `stream`, `status` and `stop` answer as for an idle session
(204 / `running:false`) for **any** `sid`, including a mistyped one; only
`history` and `turn` validate the id (history 404s on unknown ids).

A resumed child is filed under the `sid` the engine asked for, never under the
id the child reports, so a compacted session keeps one stable public id (its
root).

A session compacted **during a turn** is the reverse case: compaction
archives the full history under a new parent session and the live session
keeps its id, so the store then lists the conversation under the new archive
root while the child (and its lock) keep the id they were opened with. The
store implements `SessionRootResolver` (`ConversationRoot(id)`, following
compaction edges in the index metadata). The engine lists that row under the
child's id (one row, not a second read-only one) and `repoChild` also finds a
child by its compaction root, so opening the row reaches the running child.
`Locked(root)` also checks the chain's live tip, and a resume through a root
whose tip is held elsewhere is refused with the "open in another window"
error, so two processes never write one session. The listing takes the title
from the tip when the new root has none. Session routes resolve `{rid}` from `repositories.json` without running
git, the session store caches its `FileStore`, the credential redactor and each
folder's session owner (30 s), and child status calls run in parallel with a
1 s timeout, so the 3 s sidebar poll stays cheap. History read from the store
is redacted with the credential store's redactor, the same as a child's; it is
re-read every 30 s and the store is only opened when its key already exists
(`credentials.KeyAvailable`), so listing never creates credential files. While
the engine's own resume of a session is starting (its child already holds the
lock), the list does not mark that session read-only. A request that joins an
in-flight start gives up when its client disconnects and never receives a
child of another repository.
| GET | `/sessions/active` | `{working: n}` — sessions with a running turn, for the quit dialog. |

`pkg/desktop/engine/sessions.go` reverse-proxies over the child's Unix socket
with `FlushInterval: -1` so SSE frames reach the webview immediately; a child
that dies mid-request yields 502 "session exited: <stderr tail>".

### Events and history

- `localAgentBackend` has an optional `rawEventTap`
  (`SetRawEventTap`, `pkg/launcher/tui_code.go`), called inside `RunTurn`'s
  `emit` before `mapSSEToEvents` translation. The child forwards exactly those
  raw Studio-shaped `(type, data)` payloads — the same SSE vocabulary Studio and
  Code Cloud use; no event types are added. The tap is nil in the TUI. A
  `KindError` that `RunTurn` sends straight to its channel is surfaced once as
  an `error` event.
- With no model configured a turn emits a `system` event "No AI model is
  configured. Run `astonish setup` in a terminal, then try again." and `done`.
- History has a single projection: `api.SessionHistoryMessages`
  (`pkg/api/chat_utils.go`) = `eventsToMessages` + `overlaySessionPlan`, the
  same one `StudioSessionHandler` serves, with the session's redactor. Both the
  child and the engine's store use it, so a restored transcript renders the same
  messages as the live stream (`historyToAgentMessages` in the web UI).
- History covers the whole compaction lineage (`codeLineageSession`,
  `pkg/launcher/desktop_history.go`): the events of every session in the
  chain, root first, deduplicated by event id, without compaction's synthetic
  "[Context Summary" messages. The compacted tip alone only holds a summary
  and the latest turns, so its plans (kept in state) would otherwise all stack
  at the top; with the lineage each plan sits where it was announced. (The
  TUI's resume still shows only the tip's window.)
- **Pasted images.** The composer takes pasted images (PNG, JPEG, GIF, WebP,
  up to 5 MB each, 8 per message) and shows removable thumbnails. The turn
  body carries `attachments: [{filename, mimeType, data(base64)}]`; the child
  decodes them into `backend.TurnOptions.Attachments`, the same path as the
  TUI's pasted images, so the model receives them as inline image parts. The
  child accepts image types only and up to `sessionhost.MaxAttachments`; its
  turn body limit is 48 MiB. Restored history shows them on the user message.

### Approval mapping (mirrors the TUI)

The Host remembers the approval a run ended with (`kind`, `tool`, `paths`,
`options`, `subAgent`); `desktopAgent.turnPlan` maps the next request:

- **Reply:** a message equal to one of the pending options is sent as the next
  `RunTurn` with no extra TurnOptions, exactly like `pkg/tui/approval.go`.
- **All folders:** for a `folder` approval with four options, choosing the
  third ("all folders") first calls `PrepareCodeFolderApproval(sessionID, tool,
  paths, choice)`; a failure ends the turn with "<error>. Retry or deny this
  folder request."
- **Sub-agent:** while a run is active, a turn whose message answers a pending
  sub-agent approval goes to `RespondSubAgentAuth`; the Host emits
  `system` "Approval: <choice>" and the caller is attached to the same run
  (no 409). Otherwise a turn during a run is 409 `busy`.
- **Plan approval:** `approvedPlanExecution` sends the TUI's plan approval
  message with `ApprovedPlanExecution`, `CodePlanExecutionMode =
  CodePlanRunToCompletion` (continue through verified phases),
  `CodePlanPermissionMode = CodePlanCurrentApprovals`, the plan execution system
  context and the last plan ID/revision seen in a `snapshot` payload.
- **Graph plan:** `graphPlanMode` uses the TUI's plan prompt
  (`tui.GraphPlanModeSystemContext()`) with `GraphPlanMode`.
- `autoApprove` sets the backend's auto-approve for that turn (tools run on this
  computer with the user's permissions).

### Session lock and read-only

`pkg/session/code_session_lock.go` provides an advisory, process-exclusive
`flock` per session at `<sessions>/code/.locks/<id>.lock` (dir 0700, file
0600). `localAgentBackend` takes it on create and resume and releases it on
switch or close — in the TUI and in desktop children alike. A second holder
gets `ErrCodeSessionLocked` ("session is open in another Astonish window"):

- the TUI refuses to resume a session the app holds ("… — close it there
  first");
- a desktop child exits non-zero with that error; the engine lists such a
  session as `readOnly` and answers turns with 423, and the UI shows "This
  session is open in another Astonish window. Close it there to continue here."
  with the composer disabled.

Listing (`launcher.NewDesktopSessionStore`, `pkg/launcher/desktop_sessions.go`)
is read-only: it uses the TUI's per-directory user id, only checks locks
(`CodeSessionLocked` never creates a lock file), never creates or deletes
sessions and never takes a workspace writer lease.

### Lifecycle, quit and notifications

- **Idle reaper:** every 30 s the engine stops children that have no proxied
  request in flight, no running turn and were unused for 10 minutes. The next
  turn restarts the child on demand.
- **Engine exit:** closing the engine's stdin stops every child (stdin EOF).
- **Empty-session cleanup:** when a child that *created* its session exits and
  the session has zero events, it deletes the session and its lock file.
  Sessions with events, and sessions it only resumed, are never deleted.
- **Quit flow:** Tauri's `RunEvent::ExitRequested` with no exit code (Cmd+Q,
  last window closed) is prevented and `app://quit-requested` is emitted. The
  UI calls `GET /sessions/active`: with 0 working it invokes `quit_app`
  immediately; otherwise it asks "N session(s) working. Quit anyway?" (Quit /
  Cancel) via the dialog plugin and invokes `quit_app` only on Quit. `quit_app`
  sets `ALLOW_EXIT`, stops the engine (and so all children) and calls
  `app.exit(0)`. If the UI has not answered within 5 s, a fallback thread does
  the same — guarded by the `ALLOW_EXIT` AtomicBool so it only exits if the app
  has not already decided to quit. A UI that handles the event calls
  `quit_ack` first, which disarms the fallback (a generation counter), so an
  open dialog or a Cancel is never overridden; without the ack, an unresponsive
  UI cannot block quitting for more than 5 s.
- **Notifications:** `tauri-plugin-notification` (`notification:default`
  capability). While the window is not focused the UI posts "<title>: needs your
  approval" on an `approval` event and "<title>: finished" on `done`.

### UI

The layout follows Astonish Code Cloud:

- **Left sidebar** (same row styles as `web/src/code/CodeSidebar.tsx`): each
  repository row lists its sessions nested below it, newest first, with
  title (or "New session"), relative time, a spinner while working and a lock
  icon when read-only. The row's **+** opens the repository's start page with
  the composer focused (Phase 2; it no longer creates an empty session): the
  session — in the current branch or a new workspace — is created by the
  first message. A just-created session is listed at once, before its first
  turn is stored.
  `useLocalSessions` polls every repository's sessions every 3 s and is the
  single source for the rows, the spinners and the session title.
- **Repository start page** (`LocalHome`, like the Code Cloud home): selecting
  a repository shows its name, path, `This Mac` / branch pills and a composer.
  Sending creates a session and hands the prompt over as its first turn
  (`setPendingTurn`, the same hand-off Code Cloud uses).
- **Session view** reuses Code's `CodeTranscript` and `CodeComposer` through
  `useAgentChat`'s injectable transport (defaulting to the Studio transport, so
  Code Cloud is unchanged). The header shows the title, `This Mac · <repo> ·
  <branch>` and a panel toggle; Stop is in the composer. Folder approvals show
  "Allow access outside the project" with the paths.
- **Right side panel** (`LocalSidePanel`, resizable and toggleable like Code
  Cloud's sandbox panel, sharing `useResizablePanel`): the Plan tab shows the
  latest plan as a live checklist with Approve plan, while the transcript keeps
  a compact summary card with Approve / View plan. A newly announced plan opens
  the panel once. The local engine emits plans as top-level `plan` /
  `plan_snapshot` events (Studio wraps them in `subtask_progress`);
  `applyAgentEvent` upserts both into the same plan message, so the plan shows
  live without reopening the session.

### What Phase 2 adds

See "Local workbench (Phase 2)" below.

## Local workbench (Phase 2)

Phase 2 turns a local session into a workbench, like VS Code or Cursor:
everything runs on the user's own files, shell, environment and git
credentials. The side panel reuses the Code Cloud panes (`FilesPane`,
`GitPane`, `PreviewPane`, `ServicesPane`, `SandboxTerminal`) with local data sources; without
the new props those panes still call `/api/code` exactly as before.

### Session root and path confinement

Every workbench route resolves the session's **root folder** first
(`server.sessionRoot`): the running child's working directory (its
`/session/v1/info`, cached), otherwise `SessionStore.Root`, which is the
managed workspace checkout for a workspace session and the repository
otherwise (current-checkout mode, no writer lease). The root is
`EvalSymlinks`-resolved and must be a directory.

A session root may be a subfolder of a git work tree: git status is limited
to the root (`-- .`), its paths are made relative to the root
(`rev-parse --show-prefix`), and "stage all" / "commit all" stage only the
root. Files are opened through `os.Root`, so a path component swapped for a
symlink after the check still cannot leave the root.

Every path argument goes through `confine(root, rel)`: segments `.`, `..` and
empty ones are rejected (400), the deepest existing ancestor is
symlink-resolved and must stay inside the root (403 otherwise). Git paths are
passed relative to the root after `--`.

### Login-shell environment

An app opened from Finder inherits launchd's minimal `PATH`. The engine runs
`$SHELL -l -c 'printf <marker>; env -0'` once, in the background at startup
(10 s timeout; a non-zero exit after the dump is still used), and parses the
NUL-separated pairs after the marker, ignoring banners (`LoginEnv`). Any
failure falls back to the engine's own environment. `XDG_CONFIG_HOME` and
`ASTONISH_*` always come from the engine, so an isolated config directory is
never swapped for the user's. The login environment is used by session
children (the agent's shell tools), the terminal, git, port scanning and
`open`.

### Routes

All under `/local/v1/repositories/{rid}/sessions/{sid}` unless noted, behind
the Phase 0 bearer/Origin/Host guard.

| Route | Answer |
|---|---|
| `GET files?path=` | `{path, entries[{name,path,dir,size}], truncated}`; `.git` hidden, dirs first, case-insensitive, max 2000; 400 invalid path, 403 outside the root, 404 unknown session |
| `GET files/content?path=` | text, first 256 KiB, `X-Astonish-Truncated: 1` when cut; 415 for binary (NUL bytes or invalid UTF-8) |
| `GET git/{changes,diff,log,show,branches}` | the Code Cloud JSON shapes; `changes` adds `upstream`, `ahead`, `behind` |
| `POST git/{stage,unstage,discard,commit,checkout,init}` | fresh `changes`; 400 invalid input, 409 git failure (stderr tail) |
| `POST git/{push,pull}` | `{changes, message}`; push publishes with `-u origin HEAD` without an upstream; pull is `--ff-only` |
| `GET terminal` (WebSocket) | the user's login shell on a PTY in the root; 429 over 16 shells; 501 on Windows |
| `GET ports` | `{status: ok\|unavailable, ports[{port,url,previewUrl}]}` |
| `GET make/targets` | `{hasMakefile, makeAvailable, file, targets[{name, description, pinned:false, service?}]}` (the Code Cloud `CodeMakeTargetsResponse`) |
| `POST make/targets/{target}/run` | 202 `{service}`; restarts a running one; 404 unknown target, 409 no Makefile / no `make` / too many services |
| `GET services` · `POST services/{name}/{start,stop,restart}` · `GET services/{name}/logs?tail=` | the Code Cloud `CodeService` shapes; 404 unknown service |
| `POST open {path?, url?, target}` | `{opened}`; targets `editor`, `finder`, `default`, `browser`; 403 outside path, 400 non-local URL |
| `POST /local/v1/repositories/{rid}/open {target}` | the repository root in the editor or Finder |
| `PATCH` (`{title}`) | rename; 200 `{session}`, 400 invalid title, 404 unknown, 423 held elsewhere; proxied to the child's `/session/v1/title` when ours |
| `DELETE` | 204; 409 `busy` while a turn runs or the workspace is in use, 423 held elsewhere, 404 unknown |
| `POST reintegrate/{prepare,finish,stash-pop}` | the child's `Reintegration`; 409 `busy`, `source_moved` or a state conflict (wrong branch, workspace in use), 500 other failures, 423 held elsewhere, 501 without a workspace |
| `POST sessions {workspace?}` | `{workspace: {mode: "independent", copy: "committed"\|"current-work", base?}}` starts the child in a new managed workspace |

### Terminal

One shell per WebSocket: binary frames carry terminal bytes both ways, text
frames carry `{type:"resize", cols, rows}` (1–1000, anything else ignored).
The shell is `$SHELL -l` from the login environment (fallback `/bin/zsh` on
macOS, `/bin/bash` or `/bin/sh` elsewhere) with `TERM=xterm-256color`,
`COLORTERM=truecolor` and `ASTONISH_SESSION_DIR=<root>`. When the socket
closes or the shell exits, the process group gets SIGHUP, then SIGKILL after
2 s; the PTY and socket close. At most 16 shells run; all are stopped when the
engine exits. Reconnect in the UI starts a new shell.

Browsers cannot set headers on a WebSocket upgrade, so `?token=` is accepted
only on `.../sessions/{sid}/terminal` (and the Phase 0 spike); the Origin and
Host checks still apply and the request log records only the path. The shell
itself is not restricted: it is the user's own terminal.

### Git

Git runs as `git -C <root> <args>` with an argument vector, never a shell
(unlike Code Cloud's container scripts in `pkg/api/code_scm.go`), in the login
environment plus `GIT_TERMINAL_PROMPT=0`, `GIT_OPTIONAL_LOCKS=0` and, when
unset, `GIT_SSH_COMMAND=ssh -o BatchMode=yes`: the user's credential helpers,
keychain and SSH agent work, but git never prompts. Writes are serialized per
root. Commits use the user's own identity (git's error is shown if none is
set). Timeouts are 20 s (120 s for push/pull). Authentication failures are
reported as "Git could not authenticate. Run `git push` once in the Terminal
tab to set up your credentials, then try again."

### Ports and Preview

`lsof -nP -iTCP -sTCP:LISTEN -Fpn` lists listeners on loopback or wildcard
addresses; `lsof -a -d cwd -p <pids>` gives each process's cwd. A port is
listed when its process works inside the session root; the engine's own
process and port are excluded, and so are the ports of the app's own UI dev
server (the loopback `--dev-origin` URLs, e.g. Vite on `localhost:1420` under
`tauri dev`), which would otherwise appear when developing Astonish itself. Without `lsof` the status is `unavailable`.
Preview shows `http://localhost:<port>` in an iframe; the Tauri CSP allows
`frame-src http://localhost:* http://127.0.0.1:*`. "Open in browser" goes
through `open` with `target: browser`, which only accepts `http(s)` URLs on
`localhost` or `127.0.0.1`.

### Services

The Services tab lists the session folder's Makefile targets and runs them on
this computer, like Code Cloud's Services tab (same `ServicesPane`, a local
`ServicesDataSource`). Targets are parsed by `pkg/maketargets`, shared with
`pkg/api/code_make.go`. `make -p` evaluates the Makefile (`$(shell …)`,
`include` rebuilds), so a folder is listed from its file text only until the
user has run a target there (it is then trusted for this engine run); trusted
folders use `make -pRrq -f <file> :` plus `## description` lines. A listing is
cached per folder by file name, `make` path, modification time, size and
trust. Without `make` on the login `PATH` the text listing is shown and
nothing runs.
The Makefile is found by exact entry name (`GNUmakefile`, `makefile`,
`Makefile`), because macOS folders are case-insensitive. Only a listed target
can be run, as `make [-f file] <target>` with an argument vector (no shell),
in the login environment, as the leader of its own process group, under the
service name `mk-<slug>`. A target that exits is a task (exit code, duration,
log); one that keeps running is a service whose port comes from
`lsof -g <pgid> -iTCP -sTCP:LISTEN`. Output (stdout and stderr) is kept in
memory, the last 512 KiB per service. Stop sends SIGTERM to the process group
and SIGKILL after 3 s, so `make` and the server it started both end; the wait
after SIGKILL is bounded too (and `WaitDelay` is set), so a child that left the
group but kept the output pipe open cannot hang Stop or engine shutdown. A Run
or control request claims the service under the manager lock: a second one
while it is in progress gets 409 `busy`, so a double click starts one process.
At most 64 services run (only running ones count; finished entries beyond 32
per folder are forgotten, oldest first). All are stopped when the engine
exits, and deleting a workspace session stops the services of its checkout
(current-branch folders are shared by other sessions, so theirs keep running).
On Windows only `make` itself is killed. Pinning targets is a Code Cloud
project feature and is not shown.

### Open

`editor` uses the first of `$ASTONISH_EDITOR` (split like a shell command
line; quote a path with spaces), `cursor`,
`code`, `zed` found on the login `PATH`, else `open -t` (file) / `open`
(folder) on macOS and `xdg-open` on Linux. `finder` is `open -R` (macOS) or
`xdg-open <dir>`; `default` is `open` / `xdg-open`. Programs start detached.
The desktop "Download" of a binary file is `finder` (labelled "Reveal in
Finder"): it never opens the file with its default application, which would
run or mount binaries written by the agent or a cloned repository.
`files/content` reads only regular files (a FIFO or device gives 400). Git
calls run in their own process group: on timeout the whole group (ssh, remote
and credential helpers) is killed and the call returns within a few seconds,
so the per-folder git lock is released.

### Session management

- **Rename** stores a manual title (`localAgentBackend.SetManualTitle` in the
  child, `FileStore.SetSessionTitle` otherwise). The automatic title — the
  provisional one and the LLM refinement — never replaces a manual one: every
  title write checks and writes under one title lock, and the manual flag is
  set before its write. This is the only change visible in the TUI.
- **Delete** goes through the TUI's `deleteCodeSessionData` from a backend
  rooted at the repository (current-checkout mode), holding the session lock:
  a session that owns a managed workspace also loses its checkout and
  `astonish/ws-*` branch. An idle child is stopped first; a running turn gives
  409; a session open elsewhere gives 423.
- **Search** filters the sidebar by title on the client.

### Workspaces

- **Create.** The start page of a git repository offers "Current branch" or
  "New workspace" (from the last commit or the current changes). The engine
  starts the child with `--workspace independent --workspace-copy
  committed|current-work`, which goes through `resolveCodeWorkspace` exactly
  like `astonish code --workspace independent`. The child holds the session
  lock and the workspace writer lease; a lease held elsewhere exits with
  `ExitSessionLocked` (read-only).
- **List.** The repository's sessions come from the TUI's own `/sessions`
  listing code (`sessionListingSnapshot` + `metadataSessionRows`), so the app
  shows the same sessions in the same order (most recent activity first).
  That includes sessions of the project's managed workspaces, found through
  the workspace bindings and the project's owner registry, marked with
  `workspace{id, path, branch, sourceBranch, retained}`. History, root,
  rename and delete accept every listed session. Listing never takes a lease.
- **Empty sessions.** A workspace session the child created and never used is
  deleted with its checkout and branch after the child closes — only when its
  events were read successfully and are zero, and the checkout is untouched
  (`gitutil.WorkspaceUntouched`: HEAD is the base commit and the working tree
  matches the recorded snapshot). A failed read or an edit made in the
  Terminal or an editor keeps everything (the lease is
  released first; deletion runs from the original checkout through
  `finishCodeSessionDeletion`).
- **Reintegrate.** The child implements the optional `sessionhost.Reintegrator`
  over the TUI's `PrepareReintegration`, `FinishReintegration` and
  `CompleteReintegrationStashPop`. The dialog walks Preparing → Ready →
  Reintegrating → Done, with a stash prompt when the original checkout is
  dirty, workspace conflicts ("Ask the agent to resolve" / "Check again"),
  restore conflicts (Finish = stash-pop), "Nothing to reintegrate", and errors
  with Retry. A moved source branch prepares again once. A step runs under
  the host's exclusive lock (`Host.RunExclusive`): it is refused while a turn
  runs. A turn sent meanwhile waits until the exclusive operation finishes
  (up to 30 s) and then runs, instead of failing with `busy`. The same lock
  covers the model and mode switches the app makes as a new session opens
  (the composer's mode is selected while the first turn is sent), so the
  first message of a new session no longer fails with `busy`.
- `astonish code --resume <id>` continues a workspace session whenever the app
  does not hold it, and the reverse.

### What later phases add

The Cloud "Run on" picker and the Computer (container browser) tab return with
platform connection (Part B). Services and Process tabs, editing files in the
app, a Windows terminal and transcript search are not in Phase 2. Model and
provider setup, Settings and the installable macOS build arrived in Phase 3
(see "Self-sufficient local app (Phase 3)").

## Self-sufficient local app (Phase 3)

Phase 3 makes the app usable without a terminal: a new user installs the dmg,
sets up a provider in the app and starts coding. Everything the app configures
is the same configuration `astonish code` reads.

### Settings service

The engine owns HTTP routing and validation only. Two interfaces, injected
through `engine.Options` like `SessionStore`, do the work:

- `engine.SettingsService` (`pkg/desktop/engine/settings.go`): providers, the
  default model, provider sign-in.
- `engine.ExtensionsService` (`pkg/desktop/engine/settings_extensions.go`): MCP
  servers, web search, skills, code intelligence, the terminal theme and the
  fixed folders.

`pkg/launcher.DesktopSettings` implements both (`desktop_settings.go`,
`desktop_settings_extensions.go`). Every operation runs under one mutex and
**reloads the configuration from disk first**, so edits made by
`astonish code` meanwhile are never overwritten. Provider, OAuth and
web-search writes go through a short-lived `localAgentBackend` built over the
reloaded config and the credential store, i.e. the exact code behind the TUI's
`/provider` and `/websearch`. Without a service, the routes answer 501.

The engine sets `XDG_CONFIG_HOME` to `--config-base` when one is given, so the
base-less config helpers (MCP config, skills, preferences) resolve the same
folder as the session children.

| File (in the config folder) | Written by | Read by |
|---|---|---|
| `config.yaml` | providers (including API keys, as `/provider` writes them), default model, web search selection, skills on/off, `codeintel.enabled` | engine, children, `astonish code` |
| encrypted credential store (optional) | only what `astonish code` already puts there: Copilot/xAI OAuth tokens and web search keys, when the store opens | children and `astonish code` at agent build |
| `mcp_config.json` | user MCP servers, enable flags of built-in servers | children, `astonish code` |
| `code-ui-preferences.json` | terminal theme | `astonish code` |
| `skills/<name>/SKILL.md` | New skill / Delete | children, `astonish code` |
| `<repo>/.codegraph/` | Build index (`npx @colbymchenry/codegraph init`) | CodeGraph MCP server |

### Secrets

- The app stores secrets exactly where `astonish code` does, because it runs
  the same `localAgentBackend` code (`AddProvider`, `InstallWebSearch`,
  `RemoveProvider`). Provider API keys go to `config.yaml`. Copilot/xAI OAuth
  tokens and web search keys go to the encrypted credential store when it
  opens, and to `config.yaml` otherwise.
- The encrypted store is optional, as in `astonish code`: when it is missing or
  cannot be opened (for example it was encrypted with another key), Settings
  works normally, reads secrets from `config.yaml` only, and never rewrites the
  unreadable file.
- Secrets are **write-only** from the UI. No engine response carries a secret
  value; providers report `secretsSet: {field: bool}`, MCP servers report only
  `envKeys`. There is no reveal route.
- Editing with an empty secret keeps the current value where it is: a
  plaintext value stays in `config.yaml`; a value that lives only in the store
  (put there by `astonish setup` or the store migration) is passed to
  `AddProvider` for its required-field check, then removed from `config.yaml`
  again and kept in the store. Hidden fields (secret-looking keys, and SAP AI
  Core's `client_id`/`client_secret`/`auth_url` in the store) are kept.
- A draft connection test reuses a saved provider's secrets only when the draft
  has the same type and every endpoint field is unchanged (`base_url`, and for
  SAP AI Core the `auth_url` its client credentials are posted to; normalized,
  empty means the field's default), so a key is never sent to another host.
- Test and model-list errors drop the URL of a failed request and mask every
  secret value of the provider; Gemini sends its key in the `x-goog-api-key`
  header, not the query string.
- `config.yaml` and `mcp_config.json` are written atomically (temp file, fsync,
  rename, `config.WriteFileAtomic`) with mode 0600, so other processes never
  read a half-written file. Locking across processes (TUI, daemon, desktop) is
  a known follow-up.
- MCP environment values stay in `mcp_config.json` (unchanged format). The UI
  shows them as "Stored"; an edit sends `{key, keep: true}` to retain a value.
- The credential store format and master-key source are unchanged.

### Provider sign-in (device code)

GitHub Copilot and xAI use the OAuth device-code flow, driven by the engine:

1. `POST /local/v1/provider-auth {kind: copilot|xai, name}` validates the name
   (409 if a provider exists), calls `StartDeviceAuth` and requires an `https`
   verification URL. The browser is opened once (by the launcher helper, else
   by the engine); the response is
   `{flowId, userCode, verificationUrl, expiresIn, opened}`. While a flow is
   pending its name is reserved: `POST providers` with that name gets 409.
2. A goroutine, bounded by `expiresIn`, waits for approval and saves the
   provider (`copilot_oauth` / `xai_oauth`) with the tokens through
   `AddProvider`.
3. The UI polls `GET /local/v1/provider-auth/{id}`: `pending`, `done`,
   `failed` (message), `expired` or `cancelled`. `DELETE` cancels; a cancel
   that arrives while the provider is being saved still ends `done`. Finished
   flows are swept after 15 minutes.

The sign-in prefix is `provider-auth` rather than `providers/auth/{id}`, which
would clash with `providers/{name}/models` in the Go router.

### Settings changes and running sessions

Every successful settings write bumps a config generation (`bumpConfig`).
Before a turn is proxied, a child spawned at an older generation that is idle,
has no pending approval and no open stream is stopped and resumed (log line
`restarting session <id> for new settings`); the session id is unchanged. A
running turn or a waiting approval is never interrupted. A per-session restart
lock (`beginRestart` / `waitRestart`) makes concurrent turns, streams, model,
permission and delete requests for that session wait for the restart, so
exactly one restart happens and every request reaches the new child. The terminal theme and
an index build do not bump the generation.

### Model and permissions per session

- The child host has two optional interfaces (`pkg/desktop/sessionhost`):
  `ModelSetter` (`POST /session/v1/model`) and `PermissionsController`
  (`GET`/`POST /session/v1/permissions`). The `Agent` interface is unchanged.
- `SetModel` reloads config and stored secrets, then calls `SetModelPin`, which
  switches the live model and persists it as the default, as `/model` does.
- The engine's `PUT .../sessions/{sid}/model` proxies to our child (409 while a
  turn runs, 423 when another process holds the session). Without a child, or
  when the child cannot switch, it sets the default and restarts the idle
  child.
- Permissions map to the TUI's grants: access to all folders, run all tools,
  revoke plan full access; a CLI auto-approve override locks the switches
  (409).
- The default auto-approve for new sessions is a desktop preference
  (`localStorage`), not a config value.

### Routes

All routes are under `/local/v1` behind the Phase 0 bearer/Origin/Host guard.

| Route | Purpose |
|---|---|
| `GET providers/types`, `GET`/`POST providers`, `PUT`/`DELETE providers/{name}` | provider catalog and CRUD (201, 409 `exists`, 400, 404) |
| `POST providers/test` | `{name}` or a draft `{type, fields}`; always 200 `{ok, message}` |
| `GET providers/{name}/models` | model list (502 on upstream failure) |
| `PUT config/default` | default provider and model; returns the config summary |
| `POST provider-auth`, `GET`/`DELETE provider-auth/{id}` | device-code sign-in |
| `GET`/`POST settings/mcp`, `PUT`/`DELETE settings/mcp/{name}`, `POST settings/mcp/{name}/enabled`, `POST settings/mcp/{name}/test` | MCP servers; built-in servers can only be toggled (409) |
| `GET`/`DELETE settings/websearch`, `POST settings/websearch/install`, `GET`/`POST settings/websearch/perplexity` | web search; `GET .../perplexity` lists Sonar models across providers separately (in parallel, 12 s per provider) so the pane loads at once |
| `GET`/`POST settings/skills`, `GET settings/skills/{name}/content`, `DELETE settings/skills/{name}`, `PUT settings/skills/enabled` | skills; only user skills can be deleted (403) |
| `GET`/`PUT settings/codeintel`, `GET repositories/{id}/codegraph`, `POST repositories/{id}/codegraph/build` | code intelligence and per-repository index (202; 409 while building) |
| `GET`/`PUT settings/terminal-theme` | `astonish code` palette |
| `POST settings/open {target}` | opens one fixed folder (`skills`, `config`, `logs`); caller paths are rejected |
| `GET`/`PUT repositories/{rid}/sessions/{sid}/model`, `GET`/`POST .../permissions` | per-session model (optional `mode`: `normal`/`plan`/`factory`; `?mode=` on GET) and grants. A model change starts or resumes the session child and applies to that session and mode only; it never calls `SetDefault` or bumps the config generation. The child exposes `POST /session/v1/model` `{mode, provider, model}` and `POST /session/v1/model/mode` `{mode}` |

`config/summary` gains `needsSetup` and `defaultProviderType`. The ready line
gains `logDir`.

### First-run setup and Settings UI

- With `needsSetup` the app opens on Setup (Welcome → Provider → Connect →
  Model → Done); "Set up later" leaves a sidebar banner with **Set up**.
- Settings opens from the sidebar gear, ⌘, or the app menu, with sections
  Models & providers, Web search, MCP servers, Skills, Code intelligence,
  Permissions, Appearance (mode, brand theme, terminal theme) and About. Each
  pane has loading, error-with-Retry and empty states.
- The composer's model chip and the session header's shield button use the
  per-session routes. `ProviderModelSelector` takes an optional `loadModels`
  and `CodeComposer` an optional `toolbarSlot`; Studio and Code Cloud pass
  neither and are unchanged.

### macOS beta

- `make desktop-dmg` builds an ad-hoc signed (`signingIdentity: "-"`) dmg for
  the host architecture; `DESKTOP_UNIVERSAL=1` builds an arm64 + x86_64
  universal app (sidecars merged with `lipo`). `tests/desktopsmoke/dmg.sh`
  mounts it, checks the signature and architectures and launches it through
  `app.sh`.
- The Tauri updater is active only in builds made with `TAURI_UPDATER_PUBKEY`
  (compile-time `ASTONISH_UPDATER_CONFIGURED`); other builds answer "Updates
  are not configured in this build" without network access.
- One version for the product: `scripts/set-version.sh vX.Y.Z` writes the
  release tag into `web/package.json`, `desktop/package.json` (and both
  locks), `tauri.conf.json`, `Cargo.toml` and `Cargo.lock`. `release.yml`,
  `docker-images.yml`, `beta-release.yml` and `desktop-release.yml` run it on
  their checkout before building; the CLI gets the same tag via `-ldflags`.
  A CI guard in `desktop.yml` checks every release workflow calls it.
- The update feed is a fixed URL that does not depend on the repository's
  "latest" release (which `install.sh`, the CLI update check and the router
  weights download use): `releases/download/desktop-latest/latest-desktop.json`.
- Releases are fully automatic from one `vX.Y.Z` tag. `desktop-release.yml`
  runs on `workflow_run` after *Release* succeeds (beside Docker Images and
  Homebrew, so a desktop failure never blocks or fails them), or by hand from
  `main` (no tag: dry run; `tag`: re-publish). It builds in a read-only job
  without secrets (`persist-credentials: false`, `npm ci`, dmg smoke), signs
  in a separate job in the `desktop-release` environment (deployments only
  from `main`), uploads to the existing `vX.Y.Z` release with `--clobber`
  (never creates or edits a release, assets never named `astonish-*`) and
  calls `desktop-feed.yml` last, which copies `latest-desktop.json` to the
  `desktop-latest` prerelease (`--latest=false`) after checking the archive
  it points to exists. The feed only moves forward; a manual `force` run
  rolls it back. With no reviewer, the tag ruleset *release tags* (only
  admins and maintainers may create, move or delete `v*`) gates signing.
  The GitHub setup and the release, re-run and rollback steps are in
  `desktop/RELEASING.md`.
- The signing key never reaches code from the build: `build-dmg.sh` refuses to
  run with `TAURI_SIGNING_PRIVATE_KEY` set and writes the updater archive
  unsigned. A separate `sign` job (the only one in the `desktop-release`
  environment) runs on a fresh runner without a checkout, downloads only the
  archive, installs the `@tauri-apps/cli` version pinned in
  `desktop/package-lock.json` with `--ignore-scripts`, signs it
  (`--app-version`) and writes `latest-desktop.json`. A CI guard in
  `desktop.yml` fails if the build or publish job gets the key or the sign job
  drops `--ignore-scripts`. Signing does not detect an archive tampered with
  during the build; it protects the key.
- The app menu has About, Settings… (⌘,), Check for Updates…, Show Logs and
  Quit; Settings and updates reach the UI as `app://open-settings` and
  `app://check-updates`. The app is single-instance and restores its window
  size and position.
- Apple Developer ID signing and notarization are not part of this phase: on
  macOS 15+ the first launch of a downloaded build needs System Settings →
  Privacy & Security → Open Anyway (or removing the quarantine attribute).
  Ad-hoc signatures change with every build, so macOS may ask for privacy
  permissions again after an update.

### What later phases add

Using a platform from the app (Phase 4b–4e, after sign-in in 4a), Code "Run on: This Mac / Cloud", Apple
signing and notarization, a Keychain-backed master key, Windows and Linux
packages, model routing (Auto) setup, per-skill toggles and editing skill files
in the app.

## Connect to a platform (Phase 4a)

The app can sign in to one Astonish platform. P4a delivers sign-in, sign-out,
a compatibility check and Keychain storage; no remote feature uses the
connection yet (that starts in P4b, see "Platform gateway (Phase 4b)"). Local work never depends on it.

### Why the engine owns the login

- OAuth refresh tokens rotate, and replaying an old one revokes the whole
  token family (`ConsumeOAuthRefreshToken`). So exactly one process may hold
  and refresh the app's tokens: the engine. The app never copies the CLI's
  tokens, and the CLI never uses the app's.
- Tokens never reach JavaScript (D2): no engine response, log line or file
  outside the secret store contains one.
- The webview CSP still allows only loopback (`connect-src`), so every
  platform request is made by the engine.

### Flow

```
Title bar ── Connect ──► ConnectDialog ── POST /local/v1/platform/connect {url}
                                             │ engine: discovery check → StartOAuthLogin (loopback 127.0.0.1:N)
                                             │ engine opens the system browser at /oauth/authorize
            poll GET /platform/connect/{id} ◄┤ browser login (SSO/password) → redirect to loopback
                                             │ code → /oauth/token → GET /api/studio/whoami (version + identity)
                                             ▼ ok: tokens → Keychain, metadata → platform.json; too old: revoke, store nothing
Title bar ── account pill (email) ── menu: org/team, server, Sign out ── POST /platform/disconnect (revoke + delete)
```

- The URL is normalized (`normalizePlatformURL`): `https` only, except `http`
  for loopback hosts (local development stacks); no user info, query or
  fragment.
- Discovery: `GET /.well-known/oauth-authorization-server` must answer with an
  `authorization_endpoint`, otherwise `not_astonish` (network errors:
  `unreachable`).
- Sign-in uses `client.StartOAuthLogin` (`pkg/client/oauth_login.go`), the same
  first-party public client `astonish-cli`, PKCE S256 and RFC 8252 loopback
  redirect `http://127.0.0.1:<port>/oauth/callback` as `astonish login`, but it
  prints and persists nothing. `LoginWithOAuth` (the CLI) is built on it.
- After the code exchange the engine calls `GET /api/studio/whoami` with the
  new access token, then stores the tokens.

### Compatibility

- `GET /api/studio/whoami` (`pkg/api/studio_whoami.go`) returns the user, org,
  team, `server.version` and `server.desktopApi` (`DesktopAPILevel`, now 1).
  It is under `/api/studio/`, where `OAuthStudioBearerMiddleware` accepts the
  app's OAuth bearer; browser sessions (cookie) work too. A platform bearer
  JWT in `Authorization` is rejected there, as on every `/api/studio/` route.
- The engine requires `desktopApi >= minDesktopAPI` (1). A server without the
  route (404/405) or with a lower level is `too_old`; a 200 that is not JSON
  (a proxy page) is `not_astonish`: the new tokens are revoked
  and nothing is stored. `DesktopAPILevel` is bumped only for a breaking
  `/api/studio/*` change the app relies on.

### Storage

- Only the refresh token (`{refreshToken, refreshExpiresAt}`) is stored, in
  the macOS Keychain through `github.com/zalando/go-keyring`: service
  `com.sap.astonish.desktop.platform`, account = the normalized URL. The
  access token is kept in memory (the first use after an engine restart
  refreshes), which keeps the item well under go-keyring's darwin size limit.
- `<configDir>/desktop/platform.json` (0600, folder 0700) holds only display
  metadata (URL, email, name, org, team, server version, connect time) and
  `expired`, so an expired session still shows "Sign in again" after a
  restart.
- With `--config-base` (tests, smokes) an encrypted file store
  `<configDir>/desktop/platform-secrets.enc` replaces the Keychain, so tests
  never touch it.
- Trade-off: go-keyring writes through `/usr/bin/security`, so the item's
  access list trusts that tool, not the app's signature. Binding the item to
  the app (Security.framework) would prompt after every update while builds
  are ad-hoc signed; revisit with Apple signing (Phase 6).
- Locking: `mu` guards local state only (metadata, secret store, the cached
  access token, a generation counter); no network call runs under it, so
  `GET /platform` and Sign out never wait on the platform.
- Refresh (`accessToken(ctx)`, used from P4b): one refresh at a time (a
  1-slot semaphore); a caller that waited gets the fresh cached token
  instead of refreshing again. `ctx` only bounds how long the caller waits:
  once sent, the refresh runs to completion on a detached context
  (`platformRefreshLimit`, 30 s) and its rotated refresh token is stored
  even if the caller gave up, because the server consumes the old token as
  soon as it accepts the request. If a disconnect or new sign-in
  happened meanwhile (generation changed), the result is discarded and its
  refresh token revoked. `invalid_grant` marks the connection `expired`.
- Revocation is best effort: sign-out, replacing a sign-in (also to the same
  URL) and failed sign-ins revoke the refresh token after releasing `mu`; if
  the platform cannot be reached the local copy is still deleted and the
  server-side token expires on its own (30 days by default).

### Routes

| Route | Behavior |
|---|---|
| `GET /local/v1/platform` | `{state, url, email, displayName, org, team, serverVersion}`; no network call |
| `GET /local/v1/platform/cli-login` | `{url, email}` from the CLI's `remote.yaml` (never its token file), or `{}` |
| `POST /local/v1/platform/connect` | `{url, open?}` → 201 `{flowId, authorizeUrl, opened}`; 400 `invalid_url`, 502 `unreachable`/`not_astonish` |
| `GET /local/v1/platform/connect/{id}` | `{status, code?, error?, platform?}`; status `pending`/`done`/`failed`/`cancelled`/`expired`; codes `denied`, `timeout`, `too_old`, `unreachable`, `failed` |
| `DELETE /local/v1/platform/connect/{id}` | cancels (204). A cancel and the final store are serialized: either the sign-in was stored (the flow ends `done`) or it is cancelled and its tokens revoked, never both |
| `POST /local/v1/platform/connect/{id}/open` | opens the sign-in page in the system browser again (the dialog's "Open again"; the webview has no opener) → `{opened}`; 409 `not_pending` once the flow ended |
| `POST /local/v1/platform/disconnect` | revokes the refresh token (best effort), deletes the secret and `platform.json`; idempotent |

All answer 501 when the engine has no secret store. A new connect cancels any
pending one; finished flows are kept 15 minutes. The UI re-reads
`GET /platform` whenever the Connect dialog closes, and shows Connect when
that read fails for any reason other than 501. Connecting to a different
URL revokes and removes the previous connection (one platform at a time).

### States

- `disconnected`: no metadata or no secret (fresh install, after sign-out).
  The title bar shows **Connect**.
- `connected`: both present. The title bar shows the account pill; its menu
  lists name and email, org / team, `host · version` and **Sign out…**
  (confirmation: "Sign out of host? Local projects are not affected.").
- `expired`: a refresh was rejected (`invalid_grant`); persisted in
  `platform.json`. The pill shows an amber
  dot and **Sign in again**, which opens the dialog pre-filled with the URL.

The Connecting and Failed engine screens show no Connect. Dialog errors are
shown in the Server step with **Try again** (texts in `localPlatform.ts`
`connectErrorText`).

### Continue as

When the CLI is logged in, the dialog offers "Continue as {email} on {host}".
It only reads the URL and email from `remote.yaml` and starts the normal
browser sign-in for that URL (the server has no token exchange from an OAuth
access token); a browser that is still signed in completes it without typing.
The app and the CLI keep independent sessions: signing out of one does not
affect the other.

### Smoke

`bash tests/desktopsmoke/connect.sh [connect|persist|refuse|disconnect|all]`
runs the real engine against `tests/desktopsmoke/fakeplatform` (discovery,
authorize, token with PKCE check and rotation, revoke, whoami; `-no-whoami`
plays an older server): sign-in, no token in responses, logs or
`platform.json`; still connected after an engine restart; an older server
refused with `too_old` and its tokens revoked; disconnect revokes and clears.

## Platform gateway (Phase 4b)

The webview cannot call the platform itself: its CSP allows only loopback,
and platform tokens never reach JavaScript (D2). The engine therefore
forwards `/local/v1/remote/<path>` (GET, POST, PUT, PATCH, DELETE) to
`<platform>/api/studio/<path>`, query string unchanged, with the stored
sign-in's access token (`pkg/desktop/engine/gateway.go`). Studio chat in
the app (P4c) is built on it — see "Studio chat in the app (Phase 4c)".

**Only `/api/studio/*`.** The server accepts OAuth bearers only there
(`OAuthStudioBearerMiddleware`), so memories, settings and `/api/code` are
not forwarded.

**Path rules.** The escaped path after `/local/v1/remote/` must be non-empty
and must not contain `\`, `%2f`, `%5c` or `%2e` (any case) or a `.`, `..` or
empty segment; otherwise the answer is 400 `bad_path` and nothing reaches the
platform. Remote paths are routed before the engine's mux, which would
otherwise answer unclean paths with a redirect to another engine route.

**Headers.** Request allowlist: `Accept`, `Content-Type`, `Last-Event-ID`,
`Accept-Language`, `If-None-Match`, `If-Modified-Since` (so the relayed
`ETag` / `Last-Modified` can produce a 304) and, since P5b, `X-Astonish-Team`
(the team switcher; the platform honours it only for a team the user is a
member of, see "Studio chat in the app (Phase 5b)"); the engine sets
`Authorization: Bearer <access>` and `X-Requested-With`. The engine token,
`Cookie`, `Origin` and `Referer` are never forwarded. Response allowlist:
`Content-Type`, `Content-Length`, `Content-Disposition`, `Cache-Control`,
`Last-Modified`, `ETag`, `X-Accel-Buffering`; `Set-Cookie` and
`WWW-Authenticate` are dropped. Redirects are never followed (a 3xx becomes
502 `upstream_redirect`), so the bearer cannot be carried elsewhere.

**Bodies.** Up to 10 MB is buffered (so a token rejection can be retried).
A larger body with a declared `Content-Length`, up to 110 MB, is streamed and
not retried (bot uploads). A body without a `Content-Length` (chunked) is
always buffered, so its limit is 10 MB. Larger bodies get 413 `too_large`; a
body that cannot be read for another reason gets 400. The server's own limits
still apply. On the web side `engineFetch` defaults `Content-Type` to JSON
only for string bodies, so `FormData` and `Blob` bodies keep the type the
browser derives (for example the multipart boundary).

**Streaming.** The gateway client has no total timeout; only the wait for
response headers is bounded (30 s). Every read is written and flushed at
once, so SSE frames arrive one by one, and cancelling the webview request
cancels the platform request.

**401 handling.** Only a 401 that rejects the token counts: the server marks
those with `WWW-Authenticate: Bearer error="invalid_token"`
(`OAuthStudioBearerMiddleware`). Any other 401 is a route-level answer and is
relayed unchanged, without a refresh and without touching the sign-in. On a
token rejection the engine calls `refreshAfterReject(ctx, rejected)`: under the refresh semaphore it refreshes
only if the cached access token is still the rejected one, otherwise it
returns the newer token, so concurrent 401s cause one refresh. The request is
then sent once more; if the refreshed token is rejected too, the sign-in is
marked expired. `markExpired(platformURL, rejected)` only does that when the
sign-in is still the one the request used (same platform URL, and the cached
token is still the rejected one), so a disconnect, reconnect or newer refresh
during a long stream is never expired by a late answer. A refresh answered
`invalid_grant` also marks it expired. A streamed body is not resent: the
answer is 401 `retry` and sending the request again uses the new token.

| Code | Status | Meaning |
|---|---|---|
| `not_connected` | 409 | no platform sign-in |
| `platform_expired` | 401 | the sign-in was rejected; sign in again |
| `platform_unreachable` | 502 | network failure or failed refresh |
| `bad_path` | 400 | the path would leave `/api/studio/` |
| `too_large` | 413 | body over the limits above |
| `upstream_redirect` | 502 | the platform answered 3xx |
| `retry` | 401 | a streamed body's token was refreshed; send again |

The engine logs `desktop-engine: remote <METHOD> <path> -> <status>`: no
query string, header or token.

**Frontend.** `web/src/desktop/remotePlatform.ts` has `remotePath`,
`remoteFetch`, `remoteJSON` and `remoteStream` (SSE via `readSSEStream`).
A `platform_expired` answer dispatches the `desktop:platform-expired` window
event and throws `PlatformExpiredError`; `DesktopApp` listens and re-reads
`GET /local/v1/platform`, so the title bar shows "Sign in again" at once.

### Smoke

- `bash tests/desktopsmoke/connect.sh gateway` (fake platform): sessions
  listed through the engine; the platform receives the platform bearer and
  none of the engine token, cookie, origin or team; `Set-Cookie` is not passed
  back; three SSE frames arrive 300 ms apart; traversal and encoded paths are
  refused before the platform; after a server-side revoke the next call is
  401 `platform_expired` and the state is `expired`.
- `bash tests/desktopsmoke/connect-live.sh` (needs the k8s-local stack on
  :9494): a real OAuth sign-in without a browser (the authorize step is
  followed with the dev user's session cookie), the sessions listed through
  the engine match the platform's own list, then disconnect.

## Studio chat in the app (Phase 4c)

With the engine signed in to a platform, the sidebar gets a **Chats** section
listing the user's Studio chats there. The user can open and continue a chat,
rejoin a running reply, start a new chat, stop a turn and delete chats. Every
call goes through the P4b gateway, so the webview still never holds a
platform token. The server, the gateway and the engine guard are unchanged.

### Transport

`web/src/desktop/platformChats.ts` implements the shared `AgentChatTransport`
over `remoteFetch` / `remoteJSON` / `remoteStream`, with the app constant
`PLATFORM_CHAT_APP = 'astonish'`:

| Call | Route through `/local/v1/remote` |
|---|---|
| List (`listPlatformChats`) | `GET sessions` |
| History | `GET sessions/{id}?app=astonish` |
| Status | `GET sessions/{id}/status` |
| Send a turn (`connect`) | `POST chat` `{sessionId, message, appName, autoApprove[, attachments]}` |
| Re-attach (`attach`) | `GET sessions/{id}/stream` |
| Stop | `POST sessions/{id}/stop` |
| Delete (`deletePlatformChat`) | `DELETE sessions/{id}` |

The body never carries `planMode`, `graphPlanMode` or `approvedPlanExecution`:
plan modes are Code Cloud features and the server rejects `graphPlanMode`
outside it. There is no rename endpoint, so platform rows have no Rename.

### One reducer

`PlatformChatView` drives the shared `useAgentChat` hook with that transport
and renders the shared `CodeTranscript` and a docked `CodeComposer` (with a
fixed "Chat" pill instead of the mode control). Restored history goes through
`historyToAgentMessages` and live events through `applyAgentEvent`, exactly
as for local sessions, so there is no second transcript reducer. Approvals,
questions, Retry, pasted images, Stop and desktop notifications
(`withNotifications`) work as in local sessions.

### New chat handover

A new chat has no id until the platform creates it. `PlatformNewChatView`
sends the first turn with an empty `sessionId` and waits for the first SSE
event, `session {sessionId, isNew}`. The platform's SSE stream is only a
viewer: the turn runs on the platform and `/stream` replays it from the
start. So on `session` the view aborts its own stream and hands the id to
`DesktopApp`, which opens `PlatformChatView`; that view restores the history,
sees `running: true` and re-attaches. A failure before the id (or a stream
that ends without one) shows the error and puts the text back in the
composer; Stop while starting returns to the empty composer with the text.

### Sidebar and routing

`usePlatformChats(platform)` gives a typed status: `hidden` (the engine has
no platform support, 501), `disconnected`, `expired`, `loading`, `ready` or
`failed` (with Retry). It refreshes on connect, on `refresh()`, on window
focus and when the platform URL changes, and drops stale answers. At the end
of each turn the list refreshes at once and again after 1.5 s, so the title
the platform generates shows up. `DesktopApp` holds a typed
`PlatformChatSelection` (`{kind:'chat', sessionId}` or `{kind:'new'}`) that
replaces the repository home in the main area; selecting a repository or a
local session clears it. The sidebar search filters chats too.

Since P5a these components live in the Chat section (see "Platform sections
(Phase 5a)"); the Code sidebar no longer lists chats, and selecting a
repository or session no longer clears the chat selection.

### Signed out and expired

- **Disconnected:** the section shows "Connect to a platform". Signing out
  (from the account menu or elsewhere) closes an open platform chat.
- **Expired:** the section shows "Signed out of <host>" with "Sign in again",
  which opens Connect pre-filled. An open chat stays visible with the banner
  "Your session on <host> expired. Sign in again to continue."; its composer
  is disabled with that reason and keeps the typed text, which can be sent
  once signed in again.

### Tool permission

A chat turn whose agent uses tools needs the OAuth scope `chat:tools` next to
`chat` (the agent refuses an OAuth caller's tool calls without it, or the
broader `tool:execute`). The first-party CLI client may hold `chat` and
`chat:tools` but not `tool:execute`, so the app's long-lived sign-in never
opens the platform's MCP endpoint (see `oauth-authorization.md`). The sign-in
requests `chat:tools` when the platform advertises it in
`astonish_cli_scopes`; a failed metadata read is retried once, then logged,
and the sign-in falls back to chat only. The engine records the granted
scopes (token response `scope`) in `platform.json` and reports them as
`scopes` in `GET /local/v1/platform`; a sign-in saved before that learns them
at its next token refresh, and the app re-reads the platform once after the
chat list loads (if the access token is still fresh then, no refresh has
happened and the scopes stay unknown, which counts as allowed until the next
re-read). A refresh answer without `scope` keeps the recorded scopes. When
the scopes are known and lack `chat:tools` and `tool:execute`, an open chat
shows "Tools are turned off for this sign-in to <host>. Sign in again …";
chatting still works. The fake platform grants the requested scopes (chat:tools,
never tool:execute, to the CLI client) and refuses a `tool` turn's tool call
with `authorization_denied` without `chat:tools`; `connect.sh chat-open`
checks that a tool call runs, and `connect-live.sh` runs a real turn that
writes and reads back a file.

### Not in P4c

- The Chat section of its own (done in P5a).
- In-chat extras: the model picker, network approvals, artifacts and the
  report view (a Markdown file from the last turn that the backend marks
  `isReport` opens the report component, as in Studio; it needs the
  artifact events and platform file access through the gateway), and slash
  commands (P5b).
- The team switcher (P5b).

Known risk: the gateway's 30 s response-header limit is unchanged. A cold
platform's first chat can exceed it and answer `platform_unreachable`; Retry
recovers.

### Smoke

- `bash tests/desktopsmoke/connect.sh chat` (fake platform, real engine) runs:
  - `chat-open`: list, history, status, a continued turn streaming
    `session → text → done`, and re-attaching to a running turn after its
    viewer left;
  - `chat-manage`: a new chat whose id arrives in the first `session` event,
    stop of a running turn, delete, and a 404 for an unknown chat that keeps
    the sign-in connected;
  - `chat-expiry`: after a server-side revoke, list and chat answer 401
    `platform_expired`; after signing in again the chats are reachable.
- `bash tests/desktopsmoke/connect-live.sh` (k8s-local on :9494) also runs a
  real chat turn ("Reply with just the word pong."), checks its history and
  the list, then deletes it. It needs a model configured on the platform.

## Platform sections (Phase 5a)

Decision D10: the platform's features are sections of the same window, next
to Code, not a separate area. The section tabs sit in the middle of the title
bar (`TitleBar.tsx`, `appSections.ts`): **Code**, then the platform sections
that are built (**Chat**, since P5c **Apps** and since P5d **Bots**; Flows and Slides join in
later phases and are not listed before they exist). ⌘1, ⌘2, … switch to the
tabs in order. The default model and the account stay on the right: the
account is an avatar with the initials only, and its menu shows the name,
email, org / team, server and Sign out (Connect while signed out).

- Platform sections show only while a platform is signed in (connected, or
  expired so the user can sign in again from there). Disconnected, or an
  engine without platform support (501), shows no tabs at all: the window is
  Code only, as before P4c. Signing out hides the tabs and returns to Code.
- Each section has its own sidebar laid out like the Code one: Code keeps
  the repositories sidebar (repositories and Code sessions only); Chat has
  `ChatSidebar.tsx` (the host badge, a search box, the Chats list). Like
  Studio chat, Chat's main view is a ready new chat when no chat is open:
  Studio's home (`HomePage`: "Hello, <name>", suggestions that fill the
  composer) with the toolbar and composer, so the first message creates the
  chat; "+" starts a fresh one. An expired sign-in shows its banner there.
- Every visible section stays mounted and the hidden ones get the `hidden`
  attribute, so each keeps its state: a chat keeps streaming (and its typed
  text) while Code shows, and a Code session keeps running while Chat shows.
  A tab shows a dot while its section works and another one is shown. The
  last section is saved in localStorage (`astonish-desktop-area`, via
  `loadSection` / `saveSection`); a saved platform section falls back to
  Code while signed out, and nothing (rather than Code for a moment) shows
  until the first platform read answers (at most 1.5 s, then Code). Settings is drawn over the
  sections, which stay mounted and hidden, so it keeps their state too;
  choosing a tab from Settings returns to the main screen. The tabs are not
  shown during the first-run setup. ⌘ (or Ctrl) with a number does nothing
  while a dialog or menu is open, or past the last tab.
- `display: none` drops an inner scroller's offset, so `CodeTranscript`
  remembers its offset while visible and restores it when its section shows
  again (a pinned transcript goes to the latest message as before).
- The "Connected to …" notice shows in the visible section's sidebar.

### Chat layout shared with Studio

A platform chat is laid out like Studio chat, reusing its components:

- `ChatToolbar` (`web/src/components/chat/ChatToolbar.tsx`): the bar above
  the chat with the model, the per-session memory scope (Team / Personal) and
  token usage (`UsagePopover`). Since P5b the app renders Studio chat itself,
  so the toolbar has Studio's model pickers too (see "Studio chat in the app
  (Phase 5b)").
- `ChatComposer` (`web/src/components/chat/ChatComposer.tsx`) with
  `useChatAttachments`: Studio's input pill (attach, text area, send / stop),
  the attachment strip, drag and drop and pasted files; Studio adds the slash
  popup and the session-memories button. Platform chats send no
  Auto-approve flag, like Studio chat.

P5b replaced the P5a chat views (`CodeTranscript` and these shared parts)
with Studio chat itself; see "Studio chat in the app (Phase 5b)".

The engine and the gateway are unchanged, so `connect.sh
chat` and `connect-live.sh` cover the platform side as before; Vitest covers
the tabs (`TitleBar.test.tsx`), the sections and `ChatSidebar`
(`ChatSidebar.test.tsx`) and the routing (`DesktopApp.test.tsx`).

## Studio chat in the app (Phase 5b)

The Chat section's main area is Studio's own chat, the same `StudioChat`
component as the web (`web/src/components/StudioChat.tsx`), with the desktop's
`ChatSidebar` beside it. One reducer (`applyChatEvent`) and one history
mapper (`loadSessionHistory`) now serve the web and the app, live and
restored, so reports, files, the model picker, network approvals, questions
and slash commands behave as on the web.

### Desktop props

`StudioChat` takes optional props that default to the web's behaviour:

| Prop | Desktop use |
|---|---|
| `surface` | `StudioChatSurface.Desktop`: slash commands are `/help /status /new /compact /distill` only; the `tutorial_redirect` event is ignored and the tutorial wizard is not available (D10) |
| `hideSidebar`, `initialSessionId` | the desktop sidebar owns the list; a change of `initialSessionId` opens the chat like a sidebar click (re-attaching to a running turn) |
| `newChatSignal` | each change starts a new chat ("+") |
| `onSessionChange`, `onSessionListChanged` | select the row of the chat shown; refresh the list (a new chat, a title) |
| `onStreamingChange`, `onTurnDone` | the row and title-bar spinners; the list refresh and the background notification |
| `banner`, `composerDisabled` | the expired / no-tools banners; an expired sign-in disables the composer and keeps the typed text |

The scroll position survives the section being hidden (`hidden` gives a zero
height): scroll events at zero height are ignored and a `ResizeObserver`
restores the position when the chat shows again.

### Requests through the gateway

Every Studio call goes through `teamFetch`. `setRequestTransport` swaps the
fetch it uses (the web keeps the global one); the app installs
`desktopStudioFetch` (`web/src/desktop/studioRouter.ts`, at startup in
`main.tsx`), which:

| Web path | Engine path |
|---|---|
| `/api/studio/<rest>` | `/local/v1/remote/<rest>` |
| `/api/settings/providers/effective` | `/local/v1/remote/providers/effective` |
| `/api/providers/<p>/models-metadata` | `/local/v1/remote/providers/<p>/models-metadata` |
| `/api/teams` | `/local/v1/remote/teams` |
| anything else | a local `404 {"error":"not available in the desktop app"}`, no request |

The query is kept, `Cookie` and `Authorization` are dropped (the engine's
CORS preflight allows the headers `teamFetch` adds, `X-Requested-With` and
`X-Astonish-Team`; the engine adds its own token) and a `401 platform_expired` fires the expired event. The
three non-Studio lists are served by read-only `/api/studio` aliases on the
platform (`docs/architecture/oauth-authorization.md`, "Studio team override
and aliases"), so the gateway still reaches `/api/studio/` only. Token
refresh in `teamFetch` is off in the app: the engine owns the sign-in.

Not wired in the app, so their calls get the local 404 and the UI degrades as
on any error: the session memories panel, Slides, the browser handoff
and tutorials. The Apps API is wired since P5c (see "Apps (Phase 5c)"), the
Bots API since P5d (see "Bots (Phase 5d)").

### App previews

A generated app renders in Studio's preview iframe (`AppPreview`), sandboxed
with `allow-scripts` and no `allow-same-origin`; it talks to the page only by
`postMessage`. The web loads the sandbox document from the same host
(`/api/app-preview/sandbox-full`), but the webview's pages come from
`tauri://`, so that relative URL finds nothing and the preview stays blank.
The engine serves the same document (`pkg/apppreview`, shared with the
platform route) at `GET /local/v1/app-preview/sandbox-full`, without the
token (an iframe cannot send one; the document is static and holds no data),
with the sandbox CSP (`connect-src 'none'`). `installDesktopStudio` points
`AppPreview` there with a resolver (`setAppSandboxResolver`): each preview
resolves the URL when it mounts from `getEngineInfo()`, whose cache is cleared
when the engine restarts, so a preview opened after a restart on a new port
(or after a late start) uses the current engine. The Tauri CSP already allows
frames from `http://127.0.0.1:*`. An app that needs the Apps API (data sources,
persistent state such as saved high scores) gets the local 404 for those
calls for now.

### Saving files

The webview does not save blob downloads, and the app has no fs or
save-dialog capability. Every save in Studio chat (an artifact, a file, a
report's PDF or DOCX) goes through `saveBlob` (`web/src/utils/saveFile.ts`):
`file-saver` on the web, a handler in the app that posts the bytes to the
engine, `POST /local/v1/downloads?name=<file name>`
(`pkg/desktop/engine/downloads.go`). The engine:

- accepts a plain file name only: no `/`, `\`, NUL or control character;
  leading dots dropped, so `.` and `..` are refused while a `..` inside a name
  (`report..final.pdf`) is fine; cut to 200 bytes at most on a UTF-8
  character boundary, keeping the extension;
- writes into the Downloads folder (`~/Downloads`, or
  `ASTONISH_DESKTOP_DOWNLOADS_DIR`), creating a new file with `O_EXCL` and
  trying `name (1).ext` … `name (99).ext`, so nothing is ever overwritten;
- caps the body at 110 MiB (413, also for a streamed body with no
  Content-Length; the partial file is removed) and answers `{path, name}`;
- on macOS sets `com.apple.quarantine` (`0081;<hex time>;Astonish;`) on the
  new file, as a browser does for a download, so Gatekeeper checks an
  agent-made file when it is first opened. A failure to set it is logged and
  the save still succeeds.

The app then shows "Saved to <path>" in the sidebar.

### Team switcher

`GET /api/studio/teams` lists the teams the user is a member of. With more
than one, the Chat sidebar shows a Team select (`usePlatformTeams`). The
choice is teamContext's active team (kept in localStorage), so `teamFetch` and
`remoteFetch` send it as `X-Astonish-Team`; the gateway forwards it and the
platform honours it only after a membership check (no admin bypass). A team
change clears the open chat, remounts Studio chat and reloads the list. A
remembered team the user is no longer in (absent from the list, or a 403
"user is not a member of this team") falls back to the sign-in's team with
the notice "You are no longer a member of <team>". Signing out forgets the
choice.

### Smoke

- `bash tests/desktopsmoke/connect.sh chat-extras` runs `chat-reports` (a
  report turn: artifact + report_marker, the detail's `isReport`, the
  content, download and PDF; saves into the downloads folder without
  overwriting; path names refused), `chat-models` (the provider and model
  lists, a model pin, network denials with approve, approve broader and
  deny) and `chat-teams` (the teams, another team's chats with the header, a
  non-member team answers 403 and the sign-in stays connected) against the
  fake platform.
- `bash tests/desktopsmoke/connect-live.sh` (k8s-local) adds a real report
  turn whose detail flags `isReport` and whose content and PDF read back, the
  providers and teams aliases, and the team header (member works, non-member
  403).
- Vitest: `studioRouter`, `saveFile`, `teamContext` (the transport),
  `StudioChat` (the desktop props), `ChatSidebar` (the Team select) and
  `DesktopApp` (the Chat section with a StudioChat stub).

## Apps (Phase 5c)

Signed in, the window has an **Apps** tab after Code and Chat (⌘3). It renders
the web's own `AppsView` (`web/src/desktop/AppsSection.tsx`) in platform mode,
keyed by the active team: Personal and Team apps, opening and running an app,
View Code / Save, Delete, the model picker, Publish to team and Fork to
personal (the notice shows the web's texts). Navigation is local state instead
of the URL. **Improve with AI** switches to Chat and starts a new chat with
the app's context (StudioChat's `pendingChatMessage`).

**Permission.** Apps can save and delete stored definitions, run SQL on the
app's database, call the model and, through data sources, run tools, so it has
its own OAuth scope, `apps`, instead of widening `chat`
(`docs/architecture/oauth-authorization.md`, "OAuth route table"). The engine
requests `chat chat:tools apps` when the platform lists them in
`astonish_cli_scopes` and records that offer as `offeredScopes` beside the
granted `scopes` (`GET /local/v1/platform`). The offer is re-read in the background (at
most once a minute, started by `GET /local/v1/platform`, which answers from
the stored offer at once and never waits on the network; the app asks each
time Apps opens), so a
platform upgraded after the sign-in, or a sign-in that reached an older
replica during a rollout, shows "sign in again" rather than "not offered".

**Gateway.** A second family, `/local/v1/remote-apps/*` → `/api/apps/*`
(`gatewayFamilies` in `pkg/desktop/engine/gateway.go`), with the same rules as
`/local/v1/remote/` (allow-listed headers, no redirects, limits, refresh on
`invalid_token`, expiry). The bare `/local/v1/remote-apps/` is the list. A
first segment `org` or `promote` is refused locally (`bad_path`). When the
sign-in's known scopes lack `apps` the engine answers 403
`{"code":"missing_scope","scope":"apps"}` itself, without a platform call.
The engine also maps the platform's own 403 `insufficient_scope`
(`WWW-Authenticate: ... scope="apps"`) to the same `missing_scope` answer,
without marking the sign-in expired.
`studioRouter` maps the web's `/api/apps/*` there (org and promote keep the
local 404); a `missing_scope` answer fires `desktop:scope-missing` (since P5d, with `detail.scope`), and
for the preview's data, action, AI and state calls it becomes the in-band
error "Sign in again to use Apps".

**States.** Expired: the expired banner. Signed in without `apps` (an older
sign-in): "Apps needs a new sign-in to <host>." with Sign in again. A platform
that does not offer `apps`: "<host> does not offer Apps to the desktop app
yet." No list is requested in those states.

**Chat previews.** An app previewed in a chat now gets working data sources,
actions, AI calls and persistent state through the same path.

`connect.sh apps` covers the engine against the fake platform (including a
platform that does not offer `apps`); `connect-live.sh` saves, lists, reads,
writes state for and deletes an app on k8s-local.

## Bots (Phase 5d)

Signed in, the window has a **Bots** tab after Code, Chat and Apps (⌘4). It
renders the web's own `BotsApp` (`web/src/desktop/BotsSection.tsx`), keyed by
the active team, so switching team reloads the roster. Navigation is local
state instead of the URL (`parseBotPath` turns BotsApp's `/bots/<scope>/<id>`
paths into the open Bot). What the web shows works the same: the roster
(personal and team Bots) with its home and "New Bot", the startup overlay
while a new Bot's computer provisions, a Bot's workspace (the Lead and
specialist tabs, the composer with attachments; Activity, Team with
proposals, Routines with test / pause / resume / delete and notify channels,
Files and Identity), pause, resume and delete, and the **Computer** pane with
the Bot's live browser (a human handoff opens it with "Your turn" and Done).

**Permission.** A Bot holds a retained sandbox container, a long-running Lead
with specialists and routines, and a live browser, so Bots have their own
OAuth scope, `bots`, instead of riding on `chat`
(`docs/architecture/oauth-authorization.md`, "OAuth route table"). The engine
requests `chat chat:tools apps bots` when the platform lists them in
`astonish_cli_scopes`; the offer is tracked in `offeredScopes` as for Apps.
Bot chat turns go through the existing chat gateway; the platform refuses a
Bot turn without `bots` (403 `insufficient_scope`).

**Gateway.** A third family, `/local/v1/remote-bots/*` →
`/api/studio/bots/*` (`gatewayFamilies`), with the same rules as the other
families. The bare `/local/v1/remote-bots/` is the roster. When the
sign-in's known scopes lack `bots` the engine answers 403
`{"code":"missing_scope","scope":"bots","error":"Sign in again to use Bots"}`
itself, without a platform call, and maps the platform's own
`insufficient_scope` (`scope="bots"`) to the same answer without marking the
sign-in expired. The studio family refuses `bots` as a first segment
(`/local/v1/remote/bots…` is `bad_path`), so Bot calls cannot skip the scope
check. `studioRouter` maps the web's `/api/studio/bots/*` there through a
table of scoped families (`REMOTE_FAMILIES`, checked before the generic
`/api/studio/` mapping; Apps is the other entry), and `/api/user/channels`
(routine notify choices) to the narrower `/api/studio/channels` alias (type,
enabled and verified only: no external IDs or display names; it needs `bots`
under OAuth). The
Computer pane's status uses the new `GET /api/studio/bots/{id}/browser`, on
the web too, so no Bot request leaves the two families. A `missing_scope`
answer fires the window event `desktop:scope-missing` with `detail.scope`
(`SCOPE_MISSING_EVENT`, replacing P5c's `desktop:apps-scope-missing`); Apps
and Bots each listen for their own scope.

**Computer view through engine tickets.** The pane shows KasmVNC in an
`<iframe>`, which cannot send the engine token or the platform bearer.
`BrowserPane` resolves its viewer URL through a seam
(`setBrowserViewerResolver` in `web/src/code/browserView.ts`; the default keeps
the web's same-host URL; an installed resolver that fails is not replaced by
that URL, which the webview cannot load: the pane shows "Couldn't connect to
the browser: <message>" with Reconnect, and Reconnect drops the old URL
before loading the new one), and the desktop installs a resolver
(`desktopBrowserViewerUrl`) that asks the engine for a ticket
(`pkg/desktop/engine/vnc.go`):

```
POST /local/v1/vnc-tickets {sessionId}   (engine token) -> {"path":"/local/v1/vnc/<ticket>/"}
GET  /local/v1/vnc/<ticket>/<rest>        (ticket only; HTTP and WebSocket)
     -> <platform>/api/browser/vnc/<sessionId>/<rest>  with the bearer and the team header
```

- **Ticket.** 256 random bits (64 hex characters), bound to one session, one
  platform URL and the request's team. It expires after 30 minutes without
  use (a ticket with an open WebSocket is in use) and 12 hours after it was
  issued; at most 64 live tickets are kept (the least recently used idle one
  is evicted first). Every ticket is dropped when the sign-in changes (a new
  sign-in or a disconnect), and a ticket whose platform no longer matches the
  sign-in answers 404. Only the first 6 characters of a ticket are logged
  (`redactTicketPath`). Without `bots` a ticket is refused with `missing_scope`
  (a code-scoped ticket, P6b, needs `code` instead).
- **Open tunnels end with their ticket.** Each ticket owns a context with a
  deadline at issue + 12 hours; every proxied request (and so the upgraded
  WebSocket, which `httputil.ReverseProxy` closes when the outbound request's
  context ends) derives from it. Dropping the ticket (a new sign-in, a
  disconnect, expiry or eviction) or reaching the deadline closes the open
  viewer connection, not only future requests (`TestVNCTunnelClosedOnDisconnect`).
- **Ticket issuance does not check Bot-ness.** The engine has no Bot store and
  issues a ticket for any well-formed session id. The platform is the
  authority: under OAuth its VNC route opens only the main session of a Bot
  the caller owns, or (since P6b, with `code`) the caller's own Code Cloud
  session (`vncOAuthSessionGate`), so a ticket for any other session only
  proxies that 403.
- **Engine token exemption.** Only the exact `/local/v1/vnc/` prefix is
  exempt from the engine bearer (`requireLocalClient`), and the loopback Host
  check still applies. Its Origin must be absent, an app origin, or the
  engine's own origin (the viewer page's WebSocket sends that); anything else
  is 403. An unknown or expired ticket is 404. Only GET and HEAD are proxied,
  and the path after the ticket must stay below the session's viewer prefix
  (no empty, `.` or `..` segments, encoded separators or dots, backslashes).
- **Proxy.** HTTP and the `websockify` WebSocket go to the platform's
  `/api/browser/vnc/<session>/…` with the bearer and `X-Astonish-Team`; the
  WebSocket carries the platform's own Origin. Cookie, Authorization and
  Referer from the iframe are not forwarded, and `team` / `token` query
  parameters are dropped. Upstream redirects are refused. The upstream
  `Set-Cookie`, `X-Frame-Options`, `Content-Security-Policy` (and its
  report-only form), `WWW-Authenticate` and CORS headers are stripped, and the
  engine sets its own `Content-Security-Policy: frame-ancestors <app
  origins>`, so only the app may frame the viewer.
- **Untrusted content on the engine origin.** The proxied KasmVNC page is
  content from the Bot's container, served on the engine's loopback origin.
  It cannot reach the engine token: the token lives only in the webview's
  JavaScript memory and travels as an `Authorization` header the webview sets
  itself; it is never a cookie (the engine sets none) or part of a URL, and
  the app's own origin differs from the engine's, so the page can neither
  read the app's memory nor make the browser attach the token. All it can do
  is use its own ticket, i.e. reach that one session's viewer.
- **Platform side.** Under OAuth `/api/browser/vnc/*` needs a user principal
  and opens only the main session of a Bot the caller owns (with `bots`); since
  P6b also the caller's own Code Cloud sessions (with `code`, "Code Cloud
  panes (Phase 6b)").

**States.** Expired: the expired banner. Signed in without `bots` (an older
sign-in): "Bots needs a new sign-in to <host>." with Sign in again. A
platform that does not offer `bots`: "<host> does not offer Bots to the
desktop app yet." No roster is requested in those states. The banners are
generic (`scopeAccess(p, scope)` / `ScopeAccess`, `PlatformScopeBanner` and
`PlatformNotOfferedBanner` with a feature name); Apps keeps its texts.

**CLI.** `astonish bots` on a sign-in without `bots` prints "your sign-in
does not include Bots; run 'astonish login' again".

`connect.sh bots` covers the engine against the fake platform: the sign-in
holds `bots`; create, list, get, pause, resume, file upload / list / content,
routines and the team view through `/remote-bots`; the browser status; a VNC
ticket loading an HTTP page (no `X-Frame-Options` or `Set-Cookie`, the
engine's `frame-ancestors`) and a WebSocket echo; unknown tickets and foreign
Origins refused; `/remote/bots` refused locally; tickets dropped on a new
sign-in; and a platform that does not offer `bots` answered `missing_scope`
locally. `connect-live.sh` creates a real Bot on k8s-local, waits for its
computer, lists it and its files, starts its browser, loads the VNC page
through an engine ticket and deletes the Bot.

Not verified: the click-through in the real Tauri window and the live VNC
WebSocket inside WKWebView.

## Code Cloud in the Code tab (Phase 6a)

Signed in, the Code tab's sidebar has two groups: **Local** (the repositories
and their sessions, unchanged; the former "Repositories" header) and
**Cloud** (the platform's Code Cloud). It is the web's Code Cloud, next to the
local repositories: both the web's `CodeApp` and the desktop use one data hook
(`useCodeCloud`: session and project lists, polling while sessions start or
run, optimistic new sessions, starting a session, the direct lookup of a
deep-linked session) and one main-area switch (`CodeCloudMain`: project,
session, import, Process Studio, home). The web's `CodeApp` is now
`CodeSidebar` + `CodeCloudMain` and unchanged for users; the desktop's Cloud
group (`web/src/desktop/CloudGroup.tsx`) renders the same rows
(`codeSidebarParts.tsx`, `codeSidebarStatus.ts`).

**Sidebar.** The Cloud header has a **+** menu (New session, Import
repository, Process Studio). Projects list their sessions nested, each with
a spinner while it runs and its age, and a per-project **+** (enabled once the
repository exists). Sessions without a project sit under "Other sessions".
Loading, empty and error states match the web. One search filters both groups
(project names and session titles in the Cloud group), and both groups
collapse (`SidebarGroupHeader`; the choice is kept in `localStorage`). The
header badge shows the connection (Connected, Signed out, Sign in again;
"This Mac" before the platform state is known). Switching team reloads the
Cloud group (`reloadKey`).

**Main area.** Clicking a Cloud item shows the web's page in the main area
(`useCloudSelection`: the Local/Cloud choice and the Cloud selection last for
the window in `sessionStorage`). Links inside those pages (`#/code/...`) stay in
the Cloud area (`cloudSelectionFromPath`); clicking a Local repository or
session switches back. The Cloud selection is typed (`CloudView`: Home,
Project, Session, Import, Processes; `cloudSelection.ts`).

**States.** Signed out: one row, "Sign in to use Code Cloud". Expired: "Sign in
again to \<host\>". Signed in without `code` (an older sign-in): "Sign in again
to use Code Cloud". A platform that does not offer `code`: "\<host\> does not
offer Code Cloud to the desktop app yet". No list is requested in those states.

**Permission.** Code Cloud has its own OAuth scope, `code`
(`docs/architecture/oauth-authorization.md`, "OAuth route table";
`docs/architecture/code-cloud.md`, "OAuth clients (desktop/CLI)"). Its
catalog description says what it grants: "Lets the client use your Code Cloud projects and sessions, including a shell in their containers where the project's secrets are available. GitHub connections and secrets are managed in the browser only." The engine requests
`chat chat:tools apps bots code` (`client.DesktopOptionalScopes`) when the
platform lists them in `astonish_cli_scopes`; `astonish login` requests the
same set without `code` (`client.CLIOptionalScopes`), since the CLI does not
use Code Cloud. The platform also refuses Code Cloud sessions
(`astonish_cloud`) on the generic Studio session routes and Code Cloud chat
turns to OAuth tokens without `code`. **Breaking change:** a sign-in made
before the platform offered `code` must sign in again for Code Cloud.

**Gateway.** A fourth family, `/local/v1/remote-code/*` → `/api/code/*`
(`gatewayFamilies`), with the same rules as the other families (no bare
root: `/api/code` has no root route). Without `code` the engine answers 403
`{"code":"missing_scope","scope":"code","error":"Sign in again to use Code
Cloud"}` itself, and maps the platform's `insufficient_scope` (`scope="code"`)
to the same answer without marking the sign-in expired. The platform's 403
on the credential routes (`this route needs a Studio session`) is relayed
unchanged. `studioRouter` maps the web's `/api/code/*` there
(`REMOTE_FAMILIES`); Code Cloud chat turns and history already go through
`/local/v1/remote/chat` and `/local/v1/remote/sessions/*` with
`appName: "astonish_cloud"`.

**Panes that need the browser.** Terminal (a WebSocket built from
`window.location`), Preview (a preview host and cookie) and Computer (VNC)
need ticketed engine paths (P6b). The host seam `web/src/code/codeHost.ts`
(`setCodeHost`, installed by `installDesktopStudio`) turns them off on the
desktop: the panes show "Open in browser" (`BrowserOnlyNotice`), linking to the
same page on the signed-in platform (`desktopBrowserUrl`). GitHub sign-in,
token connect and disconnect, secret values and the secret declarations (Add,
Edit, Remove; the statuses stay visible read-only) show "Manage in browser";
the platform refuses those routes to OAuth bearers anyway. `desktopBrowserUrl`
links only to an `http:` or `https:` platform URL; any other scheme renders no
link. A deep-linked session whose lookup fails with anything but 404 shows
"Couldn't load the session: <error>" with Retry instead of "Session not
found". The web keeps every
pane (`WEB_CODE_HOST`).

**Smoke.** `connect.sh code` covers the engine against the fake platform
(`tests/desktopsmoke/fakeplatform/code.go`): the sign-in holds `code`;
sessions, projects, files and git through `/remote-code`; the credential
routes refused, including `PUT projects/{id}/secrets` (declarations); `missing_scope` locally when the platform does not offer
`code`. `connect-live.sh` creates a real Code Cloud session on k8s-local, waits
until it runs, lists its files and git status, runs one chat turn through
`/remote/chat`, checks that GitHub sign-in and secret declarations are refused
and deletes the session.

**Known gaps (not verified).** The click-through in the real Tauri window.
Since P6b the "Open in browser" / "Manage in browser" links no longer rely on
plain `target="_blank"` anchors in the webview: they call
`codeHost.openExternal`, which opens them in the system browser through the
engine (`POST /local/v1/open-url`, "Code Cloud panes (Phase 6b)"). That this
works when clicked in the Tauri window has still not been checked.

## Code Cloud panes (Phase 6b)

A running Cloud session's **Terminal**, **Preview** and **Computer** tabs now
work inside the app, with the web's own components. Each needed something the
webview cannot do through the gateway (a WebSocket built from
`window.location`, a cookie on a preview host, an iframe that cannot send a
token), so each gets the smallest engine path that lets the component run
unchanged behind a resolver seam. The webview never holds a platform token
or a preview cookie; the engine always adds them.

```
Terminal  SandboxTerminal ─ws─► /local/v1/code-terminal/<t> ─(bearer)─► /api/code/sessions/<id>/terminal
Preview   PreviewPane iframe ─► http://127.0.0.1:<lp>/__astonish/enter?k=<key> ─► / (gate, cookie jar, Host=p…-preview)─► preview host ─► app port
Computer  BrowserPane iframe ─► /local/v1/vnc/<t>/ (scope code) ─► /api/browser/vnc/<sid>/ (own Code Cloud session)
Links     openExternal ─► POST /local/v1/open-url (platform origin or loopback only) ─► system browser
```

**Terminal** (`pkg/desktop/engine/code_terminal.go`):

```
POST /local/v1/code-terminal-tickets {sessionId}  (engine token) -> {"path":"/local/v1/code-terminal/<ticket>"}
GET  /local/v1/code-terminal/<ticket>             (ticket only; WebSocket upgrade)
     -> <platform>/api/code/sessions/<sessionId>/terminal  with the bearer and the team header
```

- **Ticket.** The VNC ticket store with a ticket kind (`ticketTerminal`; Bot
  and Code viewers are `ticketVNC`): the same 256 random bits, one session,
  one platform and the team, the same idle (30 minutes) and maximum (12 hours)
  lifetimes, the same cap. A ticket is valid only on the route of its kind: a
  terminal ticket never opens a viewer and a viewer ticket never opens a
  terminal. Without `code` a ticket is refused with `missing_scope`. Every
  sign-in change drops the tickets and closes the open tunnels, as for VNC.
- **Engine token exemption.** Only the exact `/local/v1/code-terminal/`
  prefix is exempt from the engine bearer (`requireLocalClient`), next to the
  VNC one; the loopback Host check still applies and the Origin must be absent
  or an app origin. An unknown or expired ticket, or an extra path after it,
  is 404; anything but a GET WebSocket upgrade is 405.
- **Proxy.** Cookie, Authorization, Referer, the team header and **Origin**
  from the webview are dropped; the engine sets the bearer and
  `X-Astonish-Team`. No Origin is sent upstream: the platform's terminal
  accepts Origin-less clients (a CLI) and refuses foreign ones
  (`docs/architecture/code-cloud.md`, "Terminal origin check"). Upstream
  redirects are refused; `Set-Cookie` and `WWW-Authenticate` are stripped.
- **Web.** `SandboxPanel` passes `SandboxTerminal` a per-connect `resolveUrl`
  (`resolveCodeTerminalWsUrl` in `web/src/api/code.ts`), so every connect and
  Reconnect gets a fresh ticket; a failure shows "Could not connect:
  <reason>" with Reconnect.

**Preview** (`pkg/desktop/engine/code_preview.go`). The platform serves a
session's app port on its own preview host (`p<hash>-<port>-preview.<domain>`),
opened by a token exchange that sets the `astonish_preview` cookie on that
host. The webview cannot hold that cookie (macOS WebKit blocks third-party
cookies in iframes) and must never see it, so the engine serves each preview
on its own loopback address:

```
POST /local/v1/code-previews {sessionId, port}  (engine token)
     -> {"url":"http://127.0.0.1:<lp>/__astonish/enter?k=<key>","origin":"http://127.0.0.1:<lp>","port":<lp>}
GET  http://127.0.0.1:<lp>/__astonish/enter?k=<key>  (answered by the engine: a page that navigates to /)
http://127.0.0.1:<lp>/...                      (no engine token; loopback Host, then the request gate)
     -> https://p<hash>-<port>-preview.<domain>/...  with the engine's preview cookie and the listener's cookie jar
```

- **Address from the platform.** The engine reads the port's `previewUrl`
  from `GET /api/code/sessions/<id>/ports` itself (bearer, team, one refresh
  after a rejected token) and never trusts a URL sent by the webview. The
  address must be https (http only for an http platform), without user info,
  with a `p<16 hex>-<port>-preview` first label, the `/__astonish_preview`
  path and a `t` query; a port that is not listed is 404 "that app is not
  running".
  A refused address is logged with a reason that names at most its first
  host label, never the token or the full URL.
- **Preview cookie.** The engine performs the exchange (it expects the `302`
  with the cookie) and keeps the cookie on its side; it is never logged or
  sent to the webview. Each request drops the client's own `astonish_preview*`
  cookies and adds the engine's.
  **Re-exchange:** a 403 from the platform's preview gate ("Preview access
  required" / "Preview link expired", for example after a pause) makes the
  engine read the address again and exchange a fresh token once (serialised;
  refused if the preview host changed); a GET or HEAD is then retried once.
- **The app runs at the root.** Every request is forwarded to the preview
  host with its Host header and TLS SNI (a `*.localhost` preview host of a
  local platform is dialled at the platform's address), over HTTP/1.1, so
  absolute paths, the app's own cookies and its WebSockets (for example Vite
  live reload) work. Upstream redirects are not followed.
- **Per-listener cookie jar.** Every preview listener is its own origin but
  they all share the browser's `127.0.0.1` cookie jar (cookies ignore
  ports), and WKWebView likely blocks the app's cookies in the third-party
  iframe anyway. So each listener keeps a server-side jar
  (`net/http/cookiejar`, keyed to the upstream preview origin): every
  upstream `Set-Cookie` (but `astonish_preview*`) is stored in it and still
  relayed to the client (see below), and every upstream request carries the
  client's cookies (but `astonish_preview*`) with any cookie the jar holds
  replaced by the jar's value, then the jar's cookies the client did not
  send, then the engine's preview cookie. So two previews that both set
  `sid` each get their own, and a cookie WebKit blocked is still replayed.
  The jar is dropped with the listener. Residual: cookies the app's own JS
  reads or writes (`document.cookie`) still live in the browser's shared
  `127.0.0.1` jar.
- **Header rewriting.** Requests: Authorization and the team header are
  dropped; an `Origin` equal to the local address becomes the preview host's
  origin and a `Referer` under it is rewritten the same way, so the app's
  same-origin checks pass (any other Origin is forwarded unchanged).
  Responses: `astonish_preview*` cookies are dropped and the `Domain`
  attribute of every other `Set-Cookie` is removed (so it lands on the
  loopback host); `X-Frame-Options` is always removed. On an HTML document
  (not a `101`, `Content-Type` `text/html`/XHTML or none) any CSP
  `frame-ancestors` is removed (other CSP directives are kept) and the engine
  adds `Content-Security-Policy: frame-ancestors <app origins>`, so only the
  app may frame the preview; other responses (scripts, images, JSON) get no
  engine CSP. An absolute `Location` on the preview host is rewritten to the
  local address.
- **Request gate.** The threat: the listener attaches the engine's preview
  cookie to whatever reaches it, so any web page in any of the user's
  browsers could otherwise send cross-site requests (form POSTs, images,
  `fetch`, navigations, WebSockets) to `http://127.0.0.1:<lp>/` and act on
  the session's app as the user. A cookie gate cannot work: the pane's
  iframe is itself cross-site from the app's document (`tauri://localhost`)
  and macOS WebKit blocks third-party cookies, so the iframe would never send
  it back. The gate uses Fetch Metadata instead, which browsers set
  themselves and web pages cannot forge. The listener binds `127.0.0.1`
  only and first accepts only its own Host (`127.0.0.1:<lp>` or
  `localhost:<lp>`; anything else is 403, against DNS rebinding). Then a
  request passes only if one of:
  1. it is a WebSocket upgrade whose `Origin` is exactly the listener's own
     origin (`http://127.0.0.1:<lp>` or `http://localhost:<lp>`); another or
     a missing Origin is 403;
  2. it is not an upgrade and `Sec-Fetch-Site` is `same-origin` (with an
     `Origin`, it must be the listener's own) or `none` (a navigation the
     user typed, bookmarked or reloaded, which a web page cannot produce);
  3. it is `GET /__astonish/enter?k=<key>` with the listener's key: 256
     random bits (64 hex) made when the listener is created, compared in
     constant time, the same for a reused listener, handed only to the
     webview and never logged. The engine answers it itself (it is never
     proxied): `200 text/html` with `Cache-Control: no-store`,
     `Referrer-Policy: no-referrer` and `Content-Security-Policy:
     default-src 'none'; script-src 'sha256-<hash>'; frame-ancestors <app
     origins>`, a page whose only (hash-pinned) inline script does
     `location.replace('/')`. That navigation is initiated by the
     now-same-origin document, so it carries `Sec-Fetch-Site: same-origin`
     and passes rule 2. A wrong or missing key is 403, another method 405.

  Everything else — `cross-site`, `same-site` (another `127.0.0.1` port is
  same-site, not same-origin), a missing `Sec-Fetch-Site` — is 403 "Open
  this preview from Astonish"; the gate fails closed. Residual risk: a
  non-browser local process (for example of another OS user on the Mac) can
  forge any header and reach an open preview, the same exposure as any local
  dev server on `127.0.0.1`.
- **Lifecycle.** One listener per (platform, team, session, port), reused
  while open. It closes after 15 minutes without a request (an open
  WebSocket counts as in use), on every sign-in change (a new sign-in or a
  disconnect) and on engine shutdown; open requests and WebSockets end with
  it. At most 16 are open; the least recently used is closed first.
- **Web.** `PreviewPane` asks the seam (`setCodePreviewResolver` in
  `web/src/code/previewSource.ts`) for a `PreviewSource {src, external}` and
  loads `src`; "Open in new tab" opens `external` (the same local address)
  through `codeHost.openExternal`. Reload re-resolves. While it resolves the
  pane shows "Connecting to the preview…"; a failure shows "Couldn't open the
  preview: <reason>" with Retry. The desktop resolver (`desktopCodePreview`)
  accepts only an entry URL matching
  `^http://127\.0\.0\.1:\d+/__astonish/enter\?k=[0-9a-f]{64}$`.

**Computer.** The Bots VNC tickets ("Bots (Phase 5d)") take a scope:
`POST /local/v1/vnc-tickets {sessionId, scope}` with `scope` `bots` (the
default, a Bot's computer) or `code` (a Code Cloud session's computer); any
other value is 400. The engine answers `missing_scope` locally when the
sign-in is known to lack it. The platform decides which sessions each scope
opens: its VNC route accepts `bots` or `code`, and under OAuth the handler
(`vncOAuthSessionGate`) opens the caller's own Bot with `bots` and the
caller's own Code Cloud session with `code`, refusing every other session
(`docs/architecture/oauth-authorization.md`, "OAuth route table"). The
Computer pane reads its status from the owner-checked
`GET /api/code/sessions/{id}/browser` (the web too) and passes
`BrowserViewerKind.Code` to the viewer resolver (`browserView.ts`;
`desktopBrowserViewerUrl` maps it to the `code` scope). The Bots view is
unchanged (`BrowserViewerKind.Bot`, scope `bots`).

**Links** (`pkg/desktop/engine/open.go`). `POST /local/v1/open-url {url}`
(engine token) opens a URL in the system browser only when it is a loopback
http(s) URL (`localhost` or `127.0.0.1`, as the local open route) or an
http(s) URL whose scheme and host equal the signed-in (connected or expired)
platform's exactly (`openableURL`); URLs with user info, other schemes,
hosts or ports are 400. Signed out, only loopback URLs open. It is the
desktop's `codeHost.openExternal` (`openExternalUrl` in `studioRouter.ts`),
so "Open in browser", "Manage in browser" and the preview's "Open in new
tab" open the default browser. If the engine refuses or cannot be reached,
the app falls back to `window.open`.

**Web seams.** The web stays identical by default; the desktop installs
engine-backed resolvers in `installDesktopStudio`:

| Seam | Web default | Desktop |
| --- | --- | --- |
| `setCodeTerminalResolver` (`web/src/api/code.ts`) | same-host `codeTerminalWsUrl` | `desktopCodeTerminalUrl` (a terminal ticket) |
| `setCodePreviewResolver` (`web/src/code/previewSource.ts`) | the port's token URL on the preview host | `desktopCodePreview` (a loopback listener) |
| `setBrowserViewerResolver` kind argument (`web/src/code/browserView.ts`) | same-host viewer URL | `desktopBrowserViewerUrl` (a VNC ticket, scope by kind) |
| `setCodeHost` (`web/src/code/codeHost.ts`) | `WEB_CODE_HOST` | `terminal`, `preview`, `computer` on; `credentials` off; `openExternal` = `openExternalUrl` |

The credential screens stay browser-only ("Manage in browser"), and the P6a
`codeBrowserOnly` routes are unchanged.

**Sign-in changes.** A sign-out or a new sign-in drops every terminal and VNC
ticket (closing open terminals and viewers) and closes every preview
listener. A sign-in without `code` shows the P6a Cloud-group messages.

**Smoke.** `connect.sh code` covers the engine against the fake platform: a
terminal ticket and an echo through the tunnel, a preview entry page, a page,
an asset, a cookie (relayed and replayed by the listener's jar) and a
WebSocket through a local listener, the preview gate's refusals (cross-site,
same-site, no `Sec-Fetch-Site`, a foreign Origin, a WebSocket with a foreign
or missing Origin, a wrong entry key), a code-scoped VNC page,
`open-url` refusals, and everything closed after a disconnect.
`connect-live.sh` drives a real Code Cloud session on k8s-local: its terminal
echoes a command, a server started in it through the services route is listed
and its page loads through an engine preview listener, and its browser starts
and its VNC page loads through a code ticket.

**Known gaps (not verified).** The click-through in the real Tauri window
(including whether `open-url` opens the system browser from it), and the
embedding inside WKWebView: the terminal WebSocket, the preview iframe on a
loopback origin and the live VNC WebSocket.

## Continue in Cloud (Phase 6c)

A local session's work can move to Code Cloud without leaving the app. The
Local and Cloud groups stay separate and are never merged; the Local side only
offers a button when a Cloud project has the same repository. The local
session is left as it is, apart from one commit when it had uncommitted
changes. There is no move from Cloud to local.

```
Local session ──[Continue in Cloud]──► engine: commit + push HEAD → origin astonish/<slug>-<id8>   (user's git credentials)
                                   └──► engine → child: handoff summary (local model, redacted)
          ──► /local/v1/remote-code/projects/{p}/sessions {title, branch} ──► platform: check branch, checkout + upstream
          ──► setPendingDraft(newSession, summary) ──► Cloud area opens the session, summary in the composer (unsent)
```

**Matching** (`web/src/desktop/cloudMatch.ts`, pure functions). A repository
matches a Code Cloud project when its `origin` remote (`Repository.remote`,
already returned by the engine) and the project point at the same git host,
owner and repository. The remote is parsed from `git@host:owner/repo`,
`ssh://[user@]host[:port]/owner/repo` or `https://host/owner/repo`, lower-cased,
with `.git` and trailing slashes dropped. The project's host is its `gitHost`,
else the host of its `repoUrl`, else `github.com`. Only projects that can start
sessions count: a `cloneUrl` is required and `failed` projects are skipped. Of
several matches the most recently updated wins. The match uses the Cloud
project list the desktop already loads; it adds no sidebar state.

**Buttons.** Both show only when the sign-in holds `code` (the Cloud group is
enabled) and a project matches the selected repository. Signed out, without
the scope or without a match, neither appears.

- The repository page (`LocalHome`) shows **"Open in Cloud · \<project\>"**.
  It starts a plain project session on the project's default branch
  (`createProjectSession(project.id)`, no branch), refreshes the Cloud lists
  and opens the session in the Cloud area (`selectCloud`). A failure is shown
  under the button.
- A local session's header (`LocalSessionView`) shows **"Continue in Cloud"**.
  It is disabled while a turn runs ("Available after this turn") and when the
  session is read-only, and opens the dialog below.

**Push route** (`pkg/desktop/engine/handoff.go`):

```
POST /local/v1/repositories/{rid}/sessions/{sid}/handoff/push {branch}
     -> {"branch":"astonish/<slug>-<id8>","head":"<sha>","committed":true|false}
```

- The branch is `astonish/<slug>-<id8>`: the session title lower-cased with
  runs of other characters turned into `-` (at most 40 characters, `session`
  when empty) and the first 8 characters of the session id
  (`handoffBranchName`). The engine accepts only
  `^astonish/[a-z0-9][a-z0-9._-]{0,80}$` that git accepts as a ref name
  (no `..`, no trailing `.` or `.lock`, no `/.`); anything else is 400.
- In the session's folder (its workspace or the repository) it commits the
  uncommitted changes, untracked files included, as `astonish: continue in
  cloud`. Only that folder's paths are committed, even when other paths are
  staged. Then it pushes `HEAD:refs/heads/<branch>` to `origin`.
- It uses the engine's git runner with the user's login-shell environment
  (`LoginEnv`), so the user's own credential helpers and SSH agent apply. No
  token passes through the app or the webview.
- The local branch, its checkout and its upstream are not changed.
- Refused: a detached HEAD ("Check out a branch first"), no `origin` ("This
  repository has no origin remote"), a branch without commits, a running turn
  (409 "Wait for the agent to finish") and a read-only session. A git failure
  (authentication, a rejected non-fast-forward) answers with git's message.

**Summary route.**

```
POST /local/v1/repositories/{rid}/sessions/{sid}/handoff-summary {branch}   (engine; resumes the child if needed)
POST /session/v1/handoff-summary {branch}                                     (child)
     -> {"summary":"…"}   409 {code: busy | no_model | empty}   501 without support
```

- The child asks the session's own model, with its configured provider, for
  a handoff summary of the session's events (the compaction tip's lineage, as
  `/compact` sees them): the goal, decisions, what is done, what is left,
  known problems and the branch (`session.SummarizeForHandoff`, next to the
  compaction summarizer; 120 s timeout).
- It runs under `RunExclusive`, so it never runs during a turn (409 `busy`).
  No model configured is 409 `no_model`; a session without a conversation is
  409 `empty`.
- The transcript is rendered like a compaction prompt (role/text lines, 500
  characters per part). A long one keeps its start (6 KB, where the goal is
  usually stated) and its end, up to 30 KB in all, and drops the middle, so
  the most recent work and open problems always reach the model
  (`capHandoffTranscript`; compaction itself still keeps only the head).
- The engine accepts the summary request only with a valid `astonish/…`
  branch, the same check as the push route (400 otherwise), since the branch
  is written into the prompt.
- The output is trimmed, cut to 8000 bytes on a rune boundary and passed
  through the session's redactor. A session without a redactor refuses the
  summary (500) instead of returning it unredacted.
- It is never sent automatically. The transcript never leaves the machine;
  only the summary the user chooses to send reaches the platform.

**Sessions on a branch.** The Cloud session is created through the gateway
with `{title, branch}`. The platform checks that the branch exists on GitHub
(404 "Branch not found on GitHub" otherwise), checks it out with upstream
tracking and keeps it on a startup retry (`docs/architecture/code-cloud.md`,
"Project sessions (P2)").

**Composer draft seam** (`web/src/code/pendingTurn.ts`).
`setPendingDraft(sessionId, text)`, next to `setPendingTurn`, leaves text for
a new session's composer. `CodeSessionView` takes it once
(`takePendingDraft`) as the composer's initial value and never sends it; the
user edits and sends it, or clears it. The draft is the summary followed by
"Continue from branch \`<branch>\`.", or only "Continue the work on branch
\`<branch>\`." without a summary (`handoffDraft`). The web app never sets a
draft, so its composer starts empty as before.

**Dialog** (`ContinueInCloudDialog`). It names the project and the branch
and lists the session folder's uncommitted files that Continue will commit
and push, with a count and how many are untracked (new), noting that
gitignored files are not included. If the changes cannot be read it says that
every change in the folder, new files included, will be pushed. Continue is
enabled once the changes are read, and a second click while a run is in
flight does nothing. It has **"Include a summary of this session"** (on by
default), **Continue** and **Cancel**.

The commit runs the user's git hooks and commit signing as a normal commit
does; a failing hook or a missing identity shows git's message with Retry.

```
Confirm ──Continue──► Pushing ──► Summarizing (skipped without a summary) ──► Starting ──► closed, Cloud session opened
   │                     │                 │                                     │
   │                     ▼                 ▼                                     ▼
   │              Failed(Push)       Failed(Summary)                      Failed(Start)
   └─Cancel─► closed
```

| State | Shows | Buttons |
| --- | --- | --- |
| Confirm | project, branch, uncommitted note, summary checkbox | Cancel, Continue |
| Pushing / Summarizing / Starting | "Pushing your work…", "Writing a summary…", "Starting the Cloud session…" | Cancel (disabled); the dialog cannot be dismissed |
| Failed at Push | git's message | Cancel, Retry (pushes again) |
| Failed at Summary | the reason (for example "No model is configured for this session") | Cancel, Continue without summary, Retry |
| Failed at Start | the platform's error | Cancel, Retry (starts again, does not push again) |

On success the draft is set for the new session, the dialog closes and the
Cloud area opens the session while it starts; once it is ready its composer
holds the draft.

**Out of scope.** Creating a project when none matches, a move from Cloud to
local, carrying the full transcript, and marking, moving or reintegrating the
local session.

**Smoke.** `connect.sh code` covers a project session with a branch through
`/remote-code` and an engine handoff push to a local bare remote.
`connect-live.sh` needs a GitHub-backed project on the platform: a project
session pushes a throwaway `astonish/p6c-smoke-<rand>` branch from its
terminal, a second project session on that branch reports it with tracking,
a missing branch is refused with 404, and the branch and both sessions are
deleted.

**Known gaps (not verified).** The click-through in the real Tauri window and
a real summary from a live model through the dialog.

## Spike findings (Phase 0)

Observed:

- **macOS / WKWebView:** the bundled UI loads from `tauri://localhost` and
  calls the loopback engine cross-origin with a bearer header. WKWebView sends
  a CORS preflight (`OPTIONS`) for these requests; the engine answers it for
  allowed origins. Observed in the engine log of the debug app:
  `OPTIONS` then `GET /local/v1/health`, `/config/summary`, `/repositories`,
  all with `origin="tauri://localhost"`.
- The window must load `desktop.html` explicitly (`app.windows[].url`):
  Tauri's default `index.html` does not exist in `web/dist-desktop`.
- SSE (`spike/sse`) and WebSocket (`spike/ws`) were verified against the real
  engine with Go tests and `curl`, not yet from inside the WKWebView.
- The Go sidecar builds natively on macOS arm64 with CGO (tree-sitter) via
  `go build`; the unsigned debug bundle is ~250 MB because it is a debug build
  with an unstripped sidecar.

Not verified in Phase 0:

- SSE/WebSocket consumption from inside WKWebView, WebView2 (Windows) and
  WebKitGTK (Linux).
- Windows and Linux builds, per-OS/arch CGO cross builds, code signing and
  notarization, release bundle size.

## Later phases

1. Local Code sessions in the app — done, see "Local Code sessions (Phase 1)".
2. Local workbench: files, git, terminal, preview, workspaces; sessions shared
   with `astonish code` — done, see "Local workbench (Phase 2)".
3. Local provider/model setup, Settings and a macOS beta build — done, see
   "Self-sufficient local app (Phase 3)".
4. Connect to a platform, in sub-phases:
   - P4a: sign in / sign out, Keychain, compatibility check — done, see
     "Connect to a platform (Phase 4a)".
   - P4b: engine gateway `/local/v1/remote/*` → `/api/studio/*` (token
     refresh, SSE) — done, see "Platform gateway (Phase 4b)".
   - P4c: Studio chat in the app, and tool permission (`chat:tools`) for
     the first-party CLI client — done, see "Studio chat in the app
     (Phase 4c)". Chats sit in the Code sidebar for now.
5. Platform sections (D10): the platform's features as title-bar tabs next
   to Code, shown only while signed in. Each reaches the platform through the
   engine gateway only.
   - P5a: the section tabs (⌘1, ⌘2, …), each section keeping its state;
     platform chats moved from the Code sidebar to the Chat section — done,
     see "Platform sections (Phase 5a)".
   - P5b: Studio's own chat in the Chat section: artifacts and the report
     view, files and exports saved to Downloads, the model picker, network
     approvals, slash commands; the team switcher — done, see "Studio chat
     in the app (Phase 5b)".
   - P5c: Apps, with a dedicated `apps` OAuth scope and the
     `/local/v1/remote-apps/*` gateway family — done, see "Apps (Phase 5c)".
   - P5d: Bots, with a dedicated `bots` OAuth scope, the
     `/local/v1/remote-bots/*` gateway family and the Computer view through
     engine VNC tickets — done, see "Bots (Phase 5d)".
   - Next: Slides and Flows, one per phase, each with its gateway routes,
     smoke modes and a live check.
   - Not planned: Tutorials (D10).
6. One Code window for Code Local and Code Cloud (D5, D8): run location
   chosen per session ("This Mac" / "Cloud"), repositories matched by git
   remote (D9), the same transcript and workbench UI, behaving according to
   where the work runs. In sub-phases:
   - P6a: the Cloud group next to the Local repositories, the web's Code
     Cloud pages in the main area, a dedicated `code` OAuth scope (the server
     accepts OAuth bearers on `/api/code`; GitHub connections and secrets,
     declarations included, stay browser-only; the CLI does not request it) and the `/local/v1/remote-code/*`
     gateway family — done, see "Code Cloud in the Code tab (Phase 6a)".
   - P6b: Terminal, Preview and Computer of Code Cloud sessions in the app
     (a ticketed terminal tunnel, loopback preview listeners, code-scoped VNC
     tickets; OAuth `code` opens the user's own Code Cloud computers) and
     links opened in the system browser through `open-url` — done, see "Code
     Cloud panes (Phase 6b)".
   - P6c: repositories matched between Local and Cloud by git remote (D9),
     "Open in Cloud" and "Continue in Cloud" (push to an `astonish/…` branch
     with the user's git, a local handoff summary placed unsent in the new
     Cloud session's composer, project sessions on a branch) — done, see
     "Continue in Cloud (Phase 6c)".
7. Distribution: signing, notarization, Windows and Linux (auto-update and an
   ad-hoc signed macOS dmg arrived in Phase 3).
