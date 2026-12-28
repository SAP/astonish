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
  CORS responses echo only allowed origins and never allow credentials.
  `--dev-origin=http://localhost:1420` is added **only by debug builds**
  (`cfg!(debug_assertions)` in Rust).
- **CSP** (`tauri.conf.json`): `default-src 'self'`; `connect-src` allows only
  `ipc:`, `http://ipc.localhost`, `http://127.0.0.1:*` and `ws://127.0.0.1:*`;
  no remote scripts.
- **Capabilities** (`capabilities/default.json`): window `main`, bundled
  origin only, `core:default` + `dialog:allow-open`. JavaScript cannot spawn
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
  deleted."). Footer: `Model: provider · model`, "No model configured — run
  `astonish setup`", or "The Astonish configuration could not be read" when
  `config.yaml` exists but is invalid; and a disabled "Connect to a platform…".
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

1. Local Code sessions in the app (one child process per session, Studio SSE
   vocabulary, approvals and folder prompts).
2. Local workbench: files, git, terminal, preview, workspaces; sessions shared
   with `astonish code`.
3. Local provider/model setup in the UI.
4. Connect to a platform (gateway, OAuth PKCE, keychain, version handshake).
5. Code "Run on: This Mac / Cloud", then full platform parity.
6. Distribution: signing, notarization, auto-update, Windows and Linux.
