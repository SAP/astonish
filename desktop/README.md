# Astonish Desktop (Tauri v2)

Local-first desktop app for Astonish. It opens with no platform, no daemon and
no login, and uses the same Astonish install and configuration as the
`astonish code` terminal app. See `docs/architecture/desktop-app.md`.

## Prerequisites (macOS, Phase 0)

- Rust stable via [rustup](https://rustup.rs)
- Xcode Command Line Tools (`xcode-select --install`)
- Node.js 24+ and npm
- Go (same version as the repository `go.mod`)

## Commands (from the repository root)

```bash
make desktop-sidecar      # build desktop/src-tauri/binaries/astonish-<host triple>
make desktop-dev          # run the app with the Vite dev server on :1420
make desktop-build-debug  # unsigned debug bundle: desktop/src-tauri/target/debug/bundle/macos/Astonish.app
make desktop-smoke        # tests/desktopsmoke/engine.sh + tests/desktopsmoke/app.sh
```

## Layout

| Path | Purpose |
|---|---|
| `desktop/src-tauri/src/main.rs` | Tauri builder, commands `engine_info`, `engine_logs`, `restart_engine`, `quit_app`, `quit_ack`; quit confirmation via `app://quit-requested` |
| `desktop/src-tauri/src/engine.rs` | Spawns and supervises `astonish desktop-engine` (token on stdin, ready line) |
| `desktop/src-tauri/tauri.conf.json` | Window, CSP, sidecar (`externalBin`) |
| `desktop/src-tauri/capabilities/default.json` | Webview permissions (folder picker, quit dialog, notifications) |
| `desktop/scripts/prepare-sidecar.sh` | Builds the Go sidecar for the host triple |
| `web/desktop.html`, `web/src/desktop/` | Local-first UI, built to `web/dist-desktop` |
| `pkg/desktop/engine` | The Go local engine (`/local/v1/*`) |

The app version in `tauri.conf.json`, `Cargo.toml` and `package.json` must be
kept in sync with `web/package.json`.

## Documentation and smoke tests

- Architecture, protocol and security rules: [`docs/architecture/desktop-app.md`](../docs/architecture/desktop-app.md)
- Engine smoke (real binary, temp config and CLI dir): `bash tests/desktopsmoke/engine.sh`
- App smoke (macOS, launches the debug bundle): `bash tests/desktopsmoke/app.sh`
- Session smoke (real binary, temp config, no model):
  `bash tests/desktopsmoke/session.sh [child|lock|engine|manage|workspace|live|all]` (default `all`)
  - `child` — `astonish desktop-session` protocol over its Unix socket (ready
    line, auth, turn SSE ends with `done`, history, exit on stdin EOF, empty
    session removed)
  - `lock` — a session held by one child cannot be opened by another
  - `engine` — `astonish desktop-engine` supervising children: parallel
    sessions, list/history, read-only 423, children exit with the engine
  - `manage` — rename (PATCH) and delete (DELETE) through the engine: the
    child stops, nothing is left on disk, unknown ids give 404
  - `workspace` — a session in a new managed workspace: `git worktree list`
    shows the `astonish/ws-*` checkout, Files and Git work in it, DELETE
    removes the checkout and branch, and an empty workspace session's checkout
    is removed when the engine exits
  - `live` — opt-in real model turn: `ASTONISH_DESKTOP_SMOKE_LIVE=1 bash
    tests/desktopsmoke/session.sh live` uses your real Astonish config, runs an
    auto-approved "Create a file named desktop-hello.txt containing hello" in a
    temp git repo (up to 180 s) and checks the file exists. Without the
    variable it prints `live: skipped (set ASTONISH_DESKTOP_SMOKE_LIVE=1)`.
- Workbench smoke (real binary, temp config, temp git repo with a local bare
  remote, no model): `bash tests/desktopsmoke/workbench.sh [files|git|ports|terminal|open|all]`
  (default `all`)
  - `files` — listing, text preview, `../` rejected, binary 415, no token 401
  - `git` — changes, diff, stage, commit with your identity, push publishes to
    the bare remote, pull
  - `ports` — `python3 -m http.server 8765` started in the repository is
    listed, then disappears when stopped (needs `python3` and `lsof`)
  - `terminal` — the login shell runs in the session folder over the
    WebSocket (`tests/desktopsmoke/wsprobe`); no token 401, foreign Origin 403
  - `open` — outside paths and non-local URLs are rejected
- The app offers to install the `astonish` command (a link in `/usr/local/bin`
  to the bundled binary) so `astonish code` in a terminal uses the same binary
  and configuration.
