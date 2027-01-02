package skills

// BuiltinInspectLiveSurface is the protocol for live session/sandbox/browser
// questions. Keep this short: the agent already has the tools; this teaches
// how to treat evidence so a PATH probe is not mistaken for a missing overlay.
const BuiltinInspectLiveSurface = `# Inspect a live surface

Use this when the user asks whether something is installed or working **in a running session** (sandbox, overlay, container, browser, CDP, "in the session", ` + "`shell_command`" + ` probes).

This is **not** ` + "`debug-regression`" + `. Do not start with ` + "`git log`" + ` / ` + "`git blame`" + `. Do not conclude the overlay is unmounted because a Debian package name is missing from PATH.

## 1. Identify the product path

The capability the user asked about has a product launch path (nested ` + "`AGENTS.md`" + `, architecture docs, codegraph, this skill). Use that path.

Sandbox browser is **installed standard Chromium**:

- Binary: ` + "`/usr/bin/chromium`" + ` inside the composed overlay, launched via ` + "`astonish-shell`" + `.
- Inspect the executable and PATH inside that overlay, not just the outer container or host. Installation evidence is not live browser proof.
- Chromium, KasmVNC and socat are installed at build time. Sandbox launch requires headed KasmVNC on display :0, Chromium CDP on 9223 bridged to 9222, and web VNC on 6901.
- Missing prerequisites fail with actionable diagnostics; there is no Xvfb/headless fallback or runtime download/install. Rebuild old base layers/images and start a new session; do not automatically mutate live sessions.
- Non-sandbox local runs auto-discover an installed Chromium/Chrome executable without downloading a browser. If none exists, install one or configure its executable path.
- To prove the browser works, call ` + "`browser_navigate`" + `.

## 2. Inspect the live session

Through the same ` + "`shell_command`" + ` / ` + "`astonish-shell`" + ` the user has:

1. Overlay: ` + "`findmnt /sandbox/rootfs`" + ` or ` + "`mount | grep overlay`" + `
2. Layer chain: ` + "`echo $ASTONISH_LAYER_CHAIN`" + `
3. Product binary exists and is executable
4. Session record: container name **or** pod name (Docker records ` + "`container_name`" + `; Kubernetes records ` + "`pod_name`" + `)
5. Process: is the session container actually running?

## 3. Use the product tool

- Browser → ` + "`browser_navigate`" + ` to a public URL (or ` + "`localhost`" + ` for in-container services)
- Overlay workspace → ` + "`ls`" + ` / a known file from the rebuilt layer
- Session → ` + "`docker ps`" + ` / backend session list showing ` + "`astonish-session-*`" + `

## 4. Only then conclude missing

If the **product** path is absent (installed Chromium executable missing, overlay not mounted, no session container), report that with actionable diagnostics. Lead with what **is** true (overlay mounted, Chromium executable present) before saying what is absent.

Do not open with "No, Chromium is not available."
`

// BuiltinVerifyLiveBehavior teaches how to prove a running surface with a
// repeatable harness (Playwright, tui-test, bats/go test/shell) or a live
// in-session observation, instead of unrelated package tests.
const BuiltinVerifyLiveBehavior = `# Verify live behavior

Use this when the outcome is a **running surface**: sandbox session, overlay, in-container browser, daemon, API, CLI, TUI, Studio UI. ` + "`go test ./pkg/...`" + ` of library code is not proof that a container exists or that a page renders.

Plan phases with ` + "`verify_kind=behavior`" + ` on ` + "`pkg/sandbox/`" + `, ` + "`pkg/browser/`" + `, ` + "`pkg/daemon/`" + `, ` + "`pkg/api/`" + `, ` + "`cmd/`" + `, ` + "`web/`" + ` need a verify command that exercises the user-visible outcome.

## 1. Choose a repeatable harness (lives in the user's repo)

- **Web UI** → a Playwright Test spec, run with ` + "`npx playwright test`" + `. Use Playwright's own browser by default. Attaching to the sandbox Chromium via ` + "`chromium.connectOverCDP('http://localhost:9222')`" + ` is optional and unverified — do not depend on it.
- **Interactive TUI** → ` + "`@microsoft/tui-test`" + ` (tui-test) driving the real binary in a pseudo-terminal.
- **CLI / daemon / API** → bats, ` + "`go test`" + ` that starts the real process, or a shell script with ` + "`curl`" + ` and exit codes.

Prefer extending an existing harness in the repo over inventing a new one.

## 2. One-off in-session proof

When a committed harness is overkill, observe the live process directly:

- Browser → ` + "`browser_navigate`" + ` + ` + "`browser_snapshot`" + ` (not ` + "`which chromium`" + `)
- Process / API → ` + "`shell_command`" + ` against the running process (` + "`curl -sf`" + `, exit code, log line)

Minimal sandbox-browser smoke: overlay mounted at ` + "`/sandbox/rootfs`" + ` (` + "`findmnt`" + `), installed Chromium executable at ` + "`/usr/bin/chromium`" + ` inside the overlay, then ` + "`browser_navigate`" + ` to a public URL succeeds.

## 3. The verify command must

- Exercise the user-visible outcome (page renders, command prints, endpoint returns)
- Fail before the fix and pass after it
- Exit non-zero on failure so the runtime gate can trust it

## 4. Video / screenshot proof

Use ` + "`browser_start_recording`" + ` / ` + "`browser_stop_recording`" + ` in-session, or Playwright ` + "`video: 'on'`" + ` / screenshots in the spec.

## Do not

- Claim a pass from unrelated package tests (` + "`go build`" + `, library unit tests)
- ` + "`apt-get install chromium`" + ` at runtime
- Treat a screenshot of the Studio UI as proof that the sandbox is up
`

// BuiltinWatchLongRunning maps long rebuilds/servers onto process_* tools.
// Starting the job is not done.
const BuiltinWatchLongRunning = `# Watch long-running work

Use this before you start, watch, or report on anything that keeps running after you launch it: base-layer rebuilds, docker builds, captures, ` + "`make`" + `, dev servers, SSE waits.

**Starting the job is not done.** Done is: the process exited successfully **and** the expected artifact exists (layer id on disk, ` + "`astonish-session-*`" + ` container, listening port, passing harness / verify command).

## How to watch (Astonish tools)

1. Launch with ` + "`shell_command(command, background=true)`" + `
2. Read output with ` + "`process_read`" + ` — heartbeats and logs, not a tight LLM sleep loop
3. List with ` + "`process_list`" + `; stop with ` + "`process_kill`" + ` only when replacing or finishing
4. On stall: read the log **before** retrying the same install step. A 504, ENOSPC, or SIGILL is a different bug than "apt is slow"

## Definition of done

- Exit code 0 **and** the artifact the user can check (layer id, container, URL, file)
- If the stream drops, poll the status endpoint / process list before claiming failure
- If verify is a 10-minute ` + "`bash -c`" + ` that cannot cover a 30-minute rebuild, watch the job with ` + "`process_*`" + ` and use a short harness / verify command afterward to prove the artifact

## Do not

- Claim "stuck" with no log tail
- Busy-wait by calling ` + "`shell_command(sleep N)`" + ` in a loop
- Mark a plan phase complete because the command was *started*
`
