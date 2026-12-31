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
make desktop-dmg          # ad-hoc signed release Astonish.app + Astonish_<version>_<arch>.dmg (host arch)
DESKTOP_UNIVERSAL=1 make desktop-dmg  # universal (arm64 + x86_64) dmg
make desktop-smoke        # tests/desktopsmoke/engine.sh + tests/desktopsmoke/app.sh
```

## Install (macOS beta)

1. Open `Astonish_<version>_<arch>.dmg` (from a GitHub release, or built with
   `make desktop-dmg`: `desktop/src-tauri/target/release/bundle/dmg/`, or
   `target/universal-apple-darwin/release/bundle/dmg/` with `DESKTOP_UNIVERSAL=1`).
2. Drag **Astonish** onto **Applications**.
3. First launch: beta builds are ad-hoc signed, not signed with an Apple
   Developer ID or notarized, so Gatekeeper blocks them. On macOS 15 and later
   Control-click → **Open** no longer bypasses this: open `Astonish.app` once
   (macOS refuses), then go to **System Settings → Privacy & Security** and
   click **Open Anyway** next to the Astonish message, and confirm. Alternatively
   remove the quarantine flag once (this skips the Gatekeeper check for that
   copy, so only do it for a dmg downloaded from the SAP/astonish releases):

   ```bash
   xattr -dr com.apple.quarantine /Applications/Astonish.app
   ```

   Ad-hoc signatures change with every build, so after an update macOS may ask
   again for permissions it already granted (folder access, notifications).

Only one Astonish window runs at a time: launching it again focuses the
running app. The window size and position are remembered.

The app menu has **About Astonish**, **Settings… (⌘,)**, **Check for Updates…**,
**Show Logs** (opens the engine log folder `<config dir>/astonish/logs`, i.e.
`~/Library/Application Support/astonish/logs` on macOS, or
`$XDG_CONFIG_HOME/astonish/logs` when `XDG_CONFIG_HOME` is set) and **Quit**.

## Connect to a platform

**Connect** in the title bar signs the app in to an Astonish platform through
your browser (SSO or password). The engine keeps the login in the macOS
Keychain (`com.sap.astonish.desktop.platform`); the web view never sees a
token. When `astonish login` is already signed in, the dialog offers
"Continue as …" with that server, but the app and the CLI keep separate
sessions. Servers older than the desktop API are refused. Sign out from the
account menu. Design: "Connect to a platform (Phase 4a)" in
[`docs/architecture/desktop-app.md`](../docs/architecture/desktop-app.md).

Signed in, the **Chat** tab is Studio's own chat: reports open in the side
panel, files in the Files panel, and Download / PDF / DOCX save into your
Downloads folder (never overwriting; the sidebar says where). You can pick the
model, approve or deny hosts a sandbox was blocked from, and use `/help`,
`/status`, `/new`, `/compact` and `/distill`. When you belong to several
teams, a Team select in the Chat sidebar switches the team the chats belong
to. Design: "Studio chat in the app (Phase 5b)".

## Updates

Updates use the Tauri updater with the feed
`https://github.com/SAP/astonish/releases/download/desktop-latest/latest-desktop.json`
(a fixed release, not the repository's "latest" release).
They are only active in builds made with `TAURI_UPDATER_PUBKEY` set:

- `desktop/scripts/build-dmg.sh` then passes a temporary `--config` with the
  public key, compiles the shell with `ASTONISH_UPDATER_CONFIGURED=1` and
  writes the updater archive `Astonish.app.tar.gz` **unsigned**. The build
  runs npm installs and the web build, so it refuses to run while
  `TAURI_SIGNING_PRIVATE_KEY` is set.
- `desktop/scripts/sign-updater.sh` signs the archive afterwards
  (`Astonish.app.tar.gz.sig`, bound to the app version). It reads
  `TAURI_SIGNING_PRIVATE_KEY` / `TAURI_SIGNING_PRIVATE_KEY_PASSWORD` and runs
  only the Tauri signer.
- Builds without a key never contact the network; **Check for Updates…** says
  "Updates are not configured in this build."
- **Check for Updates…** reports "up to date" or offers **Install and
  restart**, which downloads the signed update, stops the engine and restarts.

## Releases

Step-by-step release instructions, the one-time GitHub setup (signing key,
`desktop-release` environment, secrets, variable), the dry run and key
rotation are in [`RELEASING.md`](RELEASING.md).

- One tag releases everything: pushing `vX.Y.Z` runs *Release* (CLI
  binaries); when it succeeds, `.github/workflows/desktop-release.yml` builds
  the app and attaches it to the same `vX.Y.Z` release, then updates the
  feed. No approval or publish click. `scripts/set-version.sh` stamps the tag
  into `web/`, `desktop/` and the Cargo files in every release build, so the
  CLI, web UI and desktop app share one version.
- The workflow has four jobs:
  - **build**: read-only (`contents: read`, checkout with
    `persist-credentials: false`, `npm ci`) and **no secrets**. It runs the npm
    installs and the build and the dmg smoke, then uploads the dmg and the
    unsigned updater archive as artifacts.
  - **sign**: the only job with `TAURI_SIGNING_PRIVATE_KEY` /
    `TAURI_SIGNING_PRIVATE_KEY_PASSWORD`, in the `desktop-release` GitHub
    environment (deployments only from `main`). It runs on a fresh runner
    without a checkout: it downloads only the archive, installs the
    `@tauri-apps/cli` version pinned in `desktop/package-lock.json` from the
    registry with `--ignore-scripts`, signs (`--app-version`) and writes
    `latest-desktop.json`. Nothing from the build workspace runs next to the
    key. It does not detect an archive tampered with during the build.
  - **publish**: `contents: write`, no secrets. It uploads the dmg,
    `Astonish.app.tar.gz` + `.sig` and, last, `latest-desktop.json` to the
    existing `vX.Y.Z` release with `--clobber` (re-runs are safe). It never
    creates or edits a release.
  - **feed** (`.github/workflows/desktop-feed.yml`): copies
    `latest-desktop.json` to the fixed `desktop-latest` release (created on
    first use; do not delete it) after checking that the files it points to
    exist. It only moves forward; run it by hand with `force` to roll back.
- A manual run from `main` without a tag is a dry run (build + sign, nothing
  published).
- Release tags (`v*`) can only be created by admins and maintainers (tag
  ruleset), which is what protects the automatic signing.
- To sign by hand, `desktop/scripts/sign-updater.sh` (set `TAURI_SIGNER` to a
  separately installed signer) does the same as the sign job.
- `desktop-latest` is never marked as the repository's *latest* release:
  `install.sh`, the CLI update check and the router-weights download use
  `releases/latest` and expect the CLI release there. Desktop asset names
  never start with `astonish-` (the CLI asset names those tools look up).

Packaging smoke: `make desktop-dmg && bash tests/desktopsmoke/dmg.sh` mounts
the dmg, checks the ad-hoc signature, the main executable and sidecar and their
architectures, and launches the app from it with a fresh config.

## Layout

| Path | Purpose |
|---|---|
| `desktop/src-tauri/src/main.rs` | Tauri builder, commands `engine_info`, `engine_logs`, `restart_engine`, `quit_app`, `quit_ack`; quit confirmation via `app://quit-requested` |
| `desktop/src-tauri/src/engine.rs` | Spawns and supervises `astonish desktop-engine` (token on stdin, ready line) |
| `desktop/src-tauri/tauri.conf.json` | Window, CSP, sidecar (`externalBin`) |
| `desktop/src-tauri/capabilities/default.json` | Webview permissions (folder picker, quit dialog, notifications) |
| `desktop/scripts/prepare-sidecar.sh` | Builds the Go sidecar for the host triple (`--target <triple>`, `--universal`) |
| `desktop/scripts/build-dmg.sh` | Builds the ad-hoc signed app + dmg (`DESKTOP_UNIVERSAL=1`, `TAURI_UPDATER_PUBKEY`) |
| `desktop/src-tauri/src/menu.rs`, `updater.rs` | App menu; update check/install commands |
| `web/desktop.html`, `web/src/desktop/` | Local-first UI, built to `web/dist-desktop` |
| `pkg/desktop/engine` | The Go local engine (`/local/v1/*`) |

The app version in `tauri.conf.json`, `Cargo.toml` and `package.json` must
match `web/package.json` (`desktop/scripts/check-version.sh`); set all of them
with `scripts/set-version.sh vX.Y.Z`. Release builds stamp the tag version
themselves.

## Documentation and smoke tests

- Architecture, protocol and security rules: [`docs/architecture/desktop-app.md`](../docs/architecture/desktop-app.md)
- Engine smoke (real binary, temp config and CLI dir): `bash tests/desktopsmoke/engine.sh`
- App smoke (macOS, launches the debug bundle): `bash tests/desktopsmoke/app.sh`
- Connect smoke (real engine, fake platform): `bash tests/desktopsmoke/connect.sh [connect|persist|gateway|chat-open|chat-manage|chat-expiry|chat-reports|chat-models|chat-teams|chat|chat-extras|refuse|disconnect|all]` (`chat` runs the three platform-chat modes: open and continue, new/stop/delete, expiry; `chat-extras` runs reports and saves, models and network approvals, teams)
- Live connect smoke (real OAuth + gateway against the k8s-local stack on :9494): `bash tests/desktopsmoke/connect-live.sh`. It also runs a real chat turn, a turn that must use tools (write and read back a file) and a report turn (its content and PDF read back), checks the provider and team aliases and the team header, and deletes those chats, so the platform needs a model configured and must grant `chat:tools` to the CLI client.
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
  remote, no model): `bash tests/desktopsmoke/workbench.sh [files|git|ports|services|terminal|open|all]`
  (default `all`)
  - `files` — listing, text preview, `../` rejected, binary 415, no token 401
  - `git` — changes, diff, stage, commit with your identity, push publishes to
    the bare remote, pull
  - `ports` — `python3 -m http.server 8765` started in the repository is
    listed, then disappears when stopped (needs `python3` and `lsof`)
  - `terminal` — the login shell runs in the session folder over the
    WebSocket (`tests/desktopsmoke/wsprobe`); no token 401, foreign Origin 403
  - `open` — outside paths and non-local URLs are rejected
- Settings smoke (real binary, temp config, a local fake OpenAI-compatible model
  `tests/desktopsmoke/fakemodel`): `bash tests/desktopsmoke/settings.sh [providers|setup|auth|turn|extensions|all]`
  (default `all`)
  - `providers` — add/edit/test/delete a provider; it is saved to
    `config.yaml` like `/provider` does, and the key is in no response; models
    list; default model
  - `setup` — a fresh config goes from `needsSetup` to a configured default
  - `auth` — device-code sign-in states (engine tests with injected flows)
  - `turn` — a fake-model turn, a live model switch, the next turn on the new
    model, and an idle session restarting after a settings change
  - `extensions` — MCP add/test/disable/delete, skills, CodeGraph status,
    terminal theme, code intelligence
- dmg smoke (macOS): `make desktop-dmg && bash tests/desktopsmoke/dmg.sh`
- The app offers to install the `astonish` command (a link in `/usr/local/bin`
  to the bundled binary) so `astonish code` in a terminal uses the same binary
  and configuration.

## App icon

`bash desktop/scripts/build-app-icon.sh` regenerates every icon from
`images/astonish-logo-only.svg` (the robot on a white tile). macOS 26 and later
draw `icons/Assets.car`, compiled by Xcode's `actool` (26+) from the Icon
Composer source `icons/AppIcon.icon`; with only an `.icns`, Finder shows the
app as a legacy icon (lighter and soft). `icon.icns`, `icon.ico` and the PNGs
are kept for older macOS, Windows and Linux. `Assets.car` is committed, so
builds need no Xcode. `src-tauri/.taurignore` keeps icon changes from
relaunching `tauri dev`.
