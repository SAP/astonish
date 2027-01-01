# Terminal App (TUI)

## Overview

Astonish ships a **fullscreen terminal chat app**. It has two entry points that share the same `pkg/tui` presentation layer:

- **`astonish chat`** — platform-backed. Even a local installation requires authentication (`astonish login <url>`); the agent runs on the platform and the TUI streams Studio SSE.
- **`astonish code`** — **local code mode**. The single binary runs the agent loop **in-process** and executes its compiled-in tools directly on the host filesystem in the working directory. There is no daemon, no HTTP, and no login.

**Entry:** `astonish chat` (requires login) or `astonish code` (no login). Bare `astonish` opens local code mode when stdin/stdout are TTYs, regardless of login.

## Code color palettes

`DefaultTheme` and `ResolveCodeTheme("")` select `CodeThemeBlueGray` (`blue-gray`), preserving the current orange-on-blue-gray design. `dark-orange` uses the former near-black canvas and dim-white/orange colors **on exactly the same components**. All ten palettes share borders, spacing, glyphs, table layout, syntax bold/italic weights and interactions; they do not select a historical layout. Additional IDs are `tokyo-night`, `catppuccin-mocha`, `nord`, `dracula`, `gruvbox`, `rose-pine`, `solarized-light`, and `github-light`. The latter two are light palettes. Colors are Astonish adaptations of documented upstream palettes; muted/status colors are adjusted where needed to meet 4.5:1 against canvas/cards. Diff bands are palette-specific, including light green/red backgrounds for light themes. The original two palettes remain unchanged.

Launch precedence is explicit `astonish code --theme <palette-id>`, then a valid saved preference, then Blue-gray. `--theme` overrides this launch only and never rewrites the saved choice. Bare TTY `astonish` uses the saved/default choice too. Unsupported CLI names fail before backend setup. Each dual-backend slot keeps its effective theme; Code selection never recolors Platform chat, Studio or Bot surfaces.

### /themes and independent persistence

In local Code, `/themes` (also in slash completion/help) opens a height-bounded, scrolling ten-option picker showing current, saved and default markers. Opening loads the saved choice asynchronously; arrows or j/k move the cursor without preview or writes. Enter saves first, then applies and closes. Esc cancels loading/ready/error states without changing the current palette. Saving blocks duplicate input and Esc says “Saving; please wait”: a dispatched write cannot be cancelled. Load errors retain selectable built-ins and offer r to retry; save errors leave the applied palette unchanged and offer r to retry the same choice, arrows to choose again, or Esc to close. Stale replies cannot recolor another session/backend, although an already-dispatched write may still finish on disk. Streaming events and resize continue while selection is open.

Preferences live at `GetConfigDir()/code-ui-preferences.json` (normally `$XDG_CONFIG_HOME/astonish/code-ui-preferences.json`, or the platform configuration-directory fallback), independently of `config.yaml`, sessions and permissions:

```json
{"version":1,"theme_id":"dark-orange"}
```

Missing/unknown saved IDs fall back to Blue-gray. Malformed JSON, unsupported versions and I/O errors fall back with a nonfatal notice; loads never create or repair files. An explicit save can replace invalid older state, but refuses a future-version record. Writes use a private 0600 same-directory temporary file, checked write/sync/close and atomic rename, cleaning up failures. Concurrent readers see complete records and the last successful rename wins; this does not promise cross-process merging or directory-sync crash durability. No theme editor/import, remote theme API, font change, turn cancellation or user-process restart is included. Repainting preserves drafts, selections, transcript identity, mode and all transcript/viewer/plan offsets.

| Semantic role | RGB | Use |
|---------------|-----|-----|
| Canvas | `#101922` | Full-screen background, transcript and chrome |
| Card | `#18232e` | Inset phase cards and document surfaces |
| Border | `#344552` | Restrained rules and frames |
| Text | `#e2edf5` | Primary prose and phase descriptions |
| Muted | `#9cafbf` | Metadata, hints, gutters and secondary copy |
| Accent | `#ff8700` | Markdown/welcome/header/plan titles, table headers, numbers and decorative/syntax emphasis |
| Success | `#38df92` | Completion and Ask-mode indication |
| Warning | `#e5b766` | Plan mode and caution |
| Danger | `#ff7f87` | Errors and failures |

Code's Shift+Tab cycle is Normal → Plan → Ask → Normal: composer **outline and embedded label** both use neutral `#344552`, muted amber `#e5b766`, green `#38df92`, then neutral again. Plan reads the dedicated `InputBorderPlan` border role, not `PlanSection`/brand headings; Ask reads `AskBorder`. Platform retains its existing cyan/blue styling and Normal ↔ Plan behavior.

`Theme.RenderStyles` supplies Markdown, plan, table, code and diff roles to both live and restored render paths. Code syntax highlighting uses the palette; Platform retains its legacy tables and syntax fallback. Reset repair restores the canvas after full/short ANSI resets without overwriting explicit card or added/removed diff bands. Spinner, textarea, approvals, loading/error/empty states and overlays consume the same theme rather than independent chrome colors. `NO_COLOR` removes palette colors while retaining borders, glyphs, labels, numbered gutters and hierarchy; terminal-native bold/cursor attributes may remain in the full-screen view.

Dark orange uses canvas `#111416`, card `#1a1e21`, border `#444444`, text `#d0d0d0`, muted `#8a8a8a`, accent `#ff8700`, success/Ask `#87d787`, warning/Plan `#af8700` and danger `#ff5f5f`; both retain subtle added/removed diff bands `#1a3320`/`#3d1f1f`.

Spacing and weight are cell-based: inset padding, wrapped descriptions, bold titles, muted metadata and consistent rules establish hierarchy without extra chrome rows. The terminal owns **font family, font size, cell metrics and window/tabs**; the app does not force a font or reproduce screenshot pixels. Both palettes reuse these components; orange emphasis remains part of the current blue-gray palette.

**Acceptance scope.** `TestCodeThemesPickerPTYAcceptance` drives no-preview/cancel/save, saved launch/CLI override and populated live/restored switching in isolated real CLI PTYs (truecolor and `NO_COLOR`), checking current cell colors, identical stripped document frames, 72/120-column tables/code, expanded/folded writes, active/completed sidebar and Ctrl+G full-list canvases. Full-list phase text intentionally remains terminal-default foreground in both palettes, unlike inset sidebar card text. `TestCodeThemePickerViewerOffsetsAndPhaseTransition` proves all five viewport offsets and live phase state survive repaint; picker model tests cover errors/retries, stale reply identities, drafts/selection, streaming admission, completion and Code/Platform isolation. `TestCodeThemePaletteOnlyInvariants` compares noncolor style attributes, every configured syntax token's weights and stripped Markdown/table/code/diff geometry; copy tests exclude component chrome/padding. Config tests inject create/write/short-write/sync/close/rename failures and race concurrent atomic readers/writers. `TestCodeThemePTYAcceptance` retains default-color regression coverage and drives isolated real CLI subprocesses with a loopback scripted provider in truecolor and `NO_COLOR`: bare/default/explicit launch welcome and Shift+Tab mode-cycle outline/label foregrounds, orange prominent headings, Markdown/code/tables, a write-file diff, plan approval/progress/completed restore, permissions and folder prompts, Ctrl+G/Esc, resizing and transcript scrolling. The sidebar PTY regressions additionally exercise independent navigation and active-plan restore. `TestCodeThemeLiveRestoredStates` checks empty/error/populated rendering and a new loading operation after history restore at model level; `TestCodeThemeBackendSlots` checks Code/Platform palette isolation and switching, not a deployed remote session. Terminal screenshots, exact font fidelity and separate ANSI-16/256-only devices are not established by those checks.

## Persistent Code plan progress

The sidebar uses the shared blue-gray Code palette: a terminal-native rounded frame on the canvas with inset card surfaces, an orange PLAN PROGRESS heading sourced from `Theme.PlanHeader` and a muted Ctrl+G hint, semantic status icons, a prominent completion percentage and solid progress bar. Tall panes separate lifecycle, progress and three aligned running/pending/failed counters from PHASES with rules and whitespace; there is no redundant CURRENT block above the phase cards. Phase cards use contrasting subtle surfaces, status-colored icons and bold wrapped human descriptions (falling back to the phase name only when no description exists). Sidebar, compact current-title summaries and Ctrl+G details share `planPhasePresentation`: ✓ complete, ● running, ○ pending, ✗ failed and ? unknown. Separate phase IDs, group labels and repeated per-phase status words are omitted; recorded running phases without live streaming retain “recorded, not live”. Full details still include ordinals, summaries and verification evidence. Short panes compress the header to preserve usable phase-list space; extremely short panes retain essential counts and status. NO_COLOR removes palette colors but retains the frame, glyphs and structural hierarchy; terminal-native bold/cursor attributes may remain. Styling lives in `plan_sidebar_style.go`; layout and hit testing share header sizing. `conversationBody` uses the existing `theme.Border` for every row of the vertical body/sidebar divider, matching the horizontal chrome separators in normal and approval layouts without changing panel or card fills.

Local Code keeps the latest plan visible in Normal, Plan and Ask modes. At **101 columns or wider**, a **28-column right sidebar plus one divider** shares the transcript/sticky-header body, leaving at least 72 columns for conversation. Header, composer and approval chrome remain full width. Below that threshold a pinned **two-row summary** replaces the sidebar. No plan or a remote Chat session means no progress panel.

**Ctrl+G** toggles a read-only full phase list; **Esc** closes it. Arrow/Page Up/Page Down keys and the mouse wheel scroll that list without changing the conversation offset, composer draft or focus. The sidebar phase list scrolls independently under its pinned goal, lifecycle and counts. Current-phase names remain in the compact summary and full-list header. Clicking the sidebar header or compact summary opens the full list, which includes recorded verification evidence. Existing modal screens take precedence; Ctrl+C retains normal cancel/clear/quit semantics. Plan approvals still use their existing card controls, with the composer suppressed while pending.

`plan_progress.go` projects the latest ordered `ItemPlan`; `plan_sidebar.go` presents that projection. There are no extra execution counters, polling or persisted UI state. Overall percent is **completed phases / total phases**, not effort or elapsed time. Every recorded running phase is listed, including concurrent waves. Individual phases show status without a progress placeholder or percentage because no measurable within-phase total exists; genuine plan-read/overall-progress errors still show unavailable. Idle/restored running phases are marked recorded, not live. Unknown or malformed state is not treated as completed, and a malformed latest plan never exposes an older plan as current.

100% phases is **Awaiting completion record** until Results is recorded. Completed, declined, changes-requested and review-paused plans remain visible until replaced or the session changes. A revision may lower progress when evidence is invalidated.

Initial display (including restored sessions) reveals the selected active phase. Selection prefers the first running phase in plan order, then the pending-review phase, then the first failed phase; concurrent workers do not rotate the selection. Completed, declined, changes-requested, awaiting-approval and unavailable plans have no target. Without a target, initial navigation starts at the top; losing a target does not move an existing browsing position. A newly selected target is minimally revealed in full, or top-aligned when its card exceeds the available height. Card spans are measured alongside wrapped rendering, including Unicode.

Users may browse freely between transitions: repeated snapshots, same-phase status updates and unrelated events do not pull the list back. Changing the selected phase reveals that new card even after manual scrolling; there is no auto/manual switch or permanent disable mode. Compact layout, an open Ctrl+G list or an unusably short card viewport defer the reveal until the sidebar is visible, using the latest target. Widening or closing the detail list without a target change preserves browsing. Same-target revisions preserve the first visible card by identity and its intra-card row (falling back to a clamped numeric offset if removed); resizing preserves the clamped browsing offset. Different session/transcript owners or latest-plan identities reset panel navigation and perform initial reveal again. None of these operations scroll the conversation or change the composer draft/focus.

`plan_sidebar_test.go` and `plan_atomic_test.go` cover geometry, modal/input isolation, evidence, approvals, anchor/reset semantics and quiet snapshot updates; real CLI PTY acceptance lives in `cmd/astonish/code_plan_sidebar_pty_test.go` and `code_plan_sidebar_style_pty_test.go`, including current-cell divider color checks with NO_COLOR and resizing.

## Delegation detail adapters

Both backends implement `backend.DelegationDetailBackend`. Platform detail requests use
`GET /api/studio/sessions/{parent}/subtask-events` with `child_session_id`, `batch_id`,
`task_id`, `attempt`, and `task_name`, preserving authentication and tenant headers.
Local detail reads verify the `astonish_code` parent's project owner and persisted
child membership before reading through the session service. Child reads use the
indexed app/user identity: code-owned children and shared-runner `astonish` children
under the project owner or system fallback are supported within the local code store.
This does not change delegate creation, model selection, or platform authorization.
Supplied attempt selectors must match available state. After restart, FileStore may
lack initial-state keys; an exact authorized child ID still selects that attempt,
while tuple-only lookups require those keys. Ambiguous name-only selection fails closed.
Studio `subtask_execution` tasks/events and local persisted `attempt_history` are
normalized into the same terminal delegation events; individual attempts remain selectable.
Interleaved child tool results pair by call ID, not tool name. Completed restored summaries
fetch child detail even when a summary text activity is already present.

### Activity and Handoff views

For the selected owned child, both adapters prepend a `Type: "handoff"` detail row whose `Text` is the saved versioned JSON from `astonish_delegation_handoff`. Readers validate its identity and reapply current credential redaction. Empty text denotes unavailable capture; older sessions remain readable without inventing context from the parent conversation, current plan or repository-root PLAN.md. The row is a detail projection of state-only metadata, not ordinary child conversation text. The [immutable handoff protocol](code-agent-investigation.md#immutable-delegation-handoff) defines capture, retry and fail-closed persistence.

The detail overlay (`pkg/tui/delegation_view.go`, key handling in `app.go`) starts on **Activity**. **Tab** or **h** toggles **Activity / Handoff**, keeping a separate scroll offset for each view; normal viewport keys and the mouse wheel scroll the selected view. **d** toggles bounded diagnostic output previews (off by default); raw payloads are not dumped into Activity. Default tool rows use the main thread's `ToolDetailLine` plus `collapsedToolLine`: one width-clipped line containing status, tool name and subject, with no blank separators between consecutive tools. Full command/path detail appears only with diagnostic output; edit diffs, errors and assistant text remain separate blocks. **Home/End** jump to the top/bottom. Rendering is cached on the Update path using activity identity and scalar state, not serialized payload hashes; View does not rebuild the child transcript. The request box, margins, styled assistant Markdown and signed file diffs remain visible independently of output previews. Child user-role execution scaffolding is not presented as assistant activity. **r** retries the detail fetch, not the delegated task. **Esc** (or **q**) returns to the transcript. Loading and fetch errors are explicit states. Missing capture is unavailable, not a successful empty handoff; invalid/unsupported capture and selected-attempt identity mismatches also render unavailable. Empty Activity shows **No activity yet…**.

Handoff renders allowlisted captured fields as plain text: effective task/instructions (and originals when different), work directory, tool preferences/initial availability, captured plan identity and assigned phase definition. Unknown fields cannot expose a system prompt or parent history. A source-mirror path is provenance only, never an instruction to read mutable plan contents or a filesystem grant. Preferred tools are not an authorization boundary.

Activity has one ordered projection: child Markdown text stays between tool executions; call IDs pair interleaved results with their calls, including results received before calls. Paired results do not add duplicate execution rows; legacy ID-less pairing is limited to adjacent unambiguous call/result records. Handoff rows are excluded. Successful `edit_file` and `write_file` executions use the same `render.DiffFromToolStep` as the main transcript, preferring result `verification_context` and falling back to arguments. The shared renderer preserves file paths, line context and colored changes. Failed/pending edits keep status and result detail rather than displaying a successful diff. The argument fallback is a rendering fallback, not proof of verification. Deferred `execute_tool` edits are unwrapped for the same presentation.

Adapter regression coverage uses HTTP test servers and a real local FileStore. These tests
are not proof of a deployed server or interactive PTY acceptance.

## Architecture

```mermaid
flowchart TB
  subgraph cmd [cmd/astonish]
    bare[bare astonish TTY entry]
    chat[chat command]
    login[login]
  end
  subgraph launcher [pkg/launcher]
    RunTUI[RunChatTUI]
    PlatformBE[platformBackend]
  end
  subgraph tui [pkg/tui]
    App[bubbletea App]
    Events[events.Transcript]
  end
  subgraph platform [Astonish platform]
    API["/api/studio/chat SSE"]
    Grants["/api/studio/sessions/{id}/network-grants/*"]
    Agent[ChatAgent / tools / sandbox]
  end
  login --> chat
  bare --> LocalCode[RunCodeTUI: host tools, no login]
  chat --> RunTUI
  RunTUI --> PlatformBE
  RunTUI --> App
  PlatformBE -->|HTTP + SSE| API
  PlatformBE -->|approve / deny grants| Grants
  API --> Agent
  Grants --> Agent
  PlatformBE -->|events.Event| App
  App --> Events
```

### Packages

| Package | Role |
|---------|------|
| `pkg/tui` | bubbletea UI (header, viewport, input, status, theme) |
| `pkg/tui/events` | `Event` kinds + pure `Transcript` reducer |
| `pkg/tui/backend` | `Backend` interface |
| `pkg/launcher/tui_chat.go` | `RunChatTUI`, `platformBackend` (SSE → events) |
| `pkg/launcher/tui_code.go` | `RunCodeTUI`, `localAgentBackend` (in-process ADK runner → events) |
| `pkg/client` | Authenticated HTTP + SSE client |

### Auth requirement

If `client.IsRemoteMode()` is false (no `~/.config/astonish/remote.yaml` / login), `astonish chat` exits with instructions to run `astonish login <url>`. Bare `astonish` launches local code only when stdin/stdout are TTYs, independent of login; otherwise it keeps normal help/error behavior for scripts. **`astonish code` has no auth requirement** — it never contacts a platform.

## Code mode (local, in-process)

`astonish code` runs the entire agent locally in the same process. It reuses the same `pkg/tui` presentation and event model as platform chat; only the backend differs.

**Flow:** `cmd/astonish/code.go:handleCodeCommand` → `launcher.RunCodeTUI` →

1. `config.LoadAppConfig()`.
2. `forceHostExecution(appConfig)` — sets `Sandbox.Enabled = false`. This is the defining line of code mode: with the sandbox off, every filesystem/shell tool resolves against the process working directory instead of a sandbox backend.
3. Resolve the physical working directory (`--dir`/`-C`, else `os.Getwd()`) and any managed workspace/session binding **before** model/tools initialization. Independent mode creates a local detached linked worktree and acquires its exclusive writer lease; Current mode keeps the ordinary checkout. `os.Chdir` happens only during initialization, never as a hot-switch of an active agent.
4. Resolve the model: explicit `-m` flag wins, else the configured cascade default (`general.default_provider` / `default_model`).
5. Build the persistent Code session store: `session.FileStore` under `<sessionsDir>/code/` (`codeSessionsDir`), passed to the factory via `ChatFactoryConfig.SessionService`. Transcript identities remain directory-scoped; managed project aliases group discovery without moving old files.
6. `NewWiredChatAgent(ctx, …, PlatformMode: false, AllowMissingProvider: true, SessionService: fileStore)` — the same wiring choke point Studio uses, minus sandbox wrapping.
7. Build `localAgentBackend` (with the store and a directory-scoped `userID`) and hand it to `tui.Run`.

### Managed independent workspaces

Local Code optionally creates private **detached linked Git worktrees**, not remote repositories or sandboxes. `--workspace current` remains the launch default; `--workspace independent` creates a checkout, and `--workspace ask` opens the choice. Code `/new` distinguishes a fresh conversation in Current workspace from Independent workspace, then asks for committed HEAD or current staged/unstaged/untracked work. `/workspaces` offers resume, change review/apply, new local branch creation and explicitly confirmed safe checkout removal. `/sessions` groups registered project owners so the original checkout can discover managed conversations without changing legacy user hashes or transcript paths.

Cross-workspace resume/new uses a same-terminal **fresh-process handoff after runtime cleanup**, resolving the destination before agent/tools/project guidance initialization. Saved history/plan/theme are reloaded; process-local tool/full-access grants, browser sessions and jobs are not migrated. Existing durable owner-validated broad-folder consent is restored only for its owning resumed session; explicit launch `--yolo` remains explicit. Exit retains files/history and releases the writer lease. Apply is reviewed, binary-safe whole-file integration into the original working tree, preserving target staging, with optimistic preconditions and an explicit recovery journal—not an automatic commit or merge.

See [Managed Local Code Workspaces](code-workspaces.md) for registry/locks, baselines, aliases, recovery APIs, retention and limitations. Non-Git Current mode remains available; bare/unborn repositories, submodules and sparse checkouts are unsupported for independent creation. Git refs/configuration, ports, databases, Docker and external services remain shared. Windows runtime is unverified.

### Local browser testing

With the sandbox off, Code mode selects `tools.GetBrowserToolsForCode` in
`chat_factory.go`. Both `browser_navigate` and new tabs share a navigation guard
that permits HTTP(S) to exact `localhost` and literal loopback IPs (`127.0.0.0/8`,
`::1`); navigation normalizes localhost/`::1` to IPv4 for IPv4-only dev servers.
LAN, link-local/metadata addresses, and arbitrary DNS names resolving to private
or loopback IPs remain blocked. This is a Code-only exception: normal host tools
retain the default SSRF guard, and sandbox tools retain their existing policy.

### Starting without a model

Code mode opens even when no provider/model is configured. When provider resolution yields nothing, `NewWiredChatAgent` (with `AllowMissingProvider: true`) installs a **placeholder LLM** (`provider.NewPlaceholderLLM`) so the full agent — tools, MCP, session, sandbox-off wiring — is still built, and reports `ProviderConfigured: false`.

While unconfigured:

- `Info().Notices` includes a hint to run `/model`.
- `RunTurn` short-circuits with a system message ("Type /model …") instead of attempting generation.

The user picks a provider/model through the existing `/model` picker (`pkg/tui/model_picker.go`). Applying a selection calls `localAgentBackend.SetModelPin`, which:

1. Builds the real LLM via `provider.GetProvider` and hot-swaps it into the `SwappableLLM` (tools/MCP/session survive).
2. Marks the backend configured and updates the footer.
3. **Persists** the choice to `~/.config/astonish/config.yaml` (`general.default_provider` / `default_model`) via `config.SaveAppConfig`, so the next `astonish code` starts with that model. A save failure is non-fatal — the in-memory swap already took effect.

The `/model` picker lists provider *instances* from `AppConfig.Providers`. When none exist yet, the user adds one inline through the `/models` overlay (below) without leaving the app.

### Managing providers through `/models`

Code mode is **file-only**: it reads and writes provider configuration in `~/.config/astonish/config.yaml` and never connects to a platform database. Provider management is integrated directly into the `/models` overlay (`pkg/tui/model_picker.go`), which lists, adds, and removes provider instances alongside model selection. The former `/provider` command has been removed; all provider administration is now part of `/models`.

This capability is exposed through an **optional** backend interface, `backend.ProviderAdminBackend` (`ListProviderInstances` / `ProviderTypes` / `AddProvider` / `RemoveProvider`), implemented only by `localAgentBackend`. The platform backend does **not** implement it — platform provider management stays in the database via Studio settings. The TUI type-asserts for the capability: inline provider management (add/delete with confirmation) in the `/models` overlay is only offered when the active backend implements `ProviderAdminBackend`, so platform chat is unaffected.

**Code mode never surfaces platform providers.** `ListProviderInstances` returns **only** the local config.yaml providers. Platform providers are intentionally *not* fetched or displayed in code mode: their credentials live on the platform and must never transit to a local surface, and a read-only "phantom" entry the user cannot use would add no value. The direction that *does* merge is the opposite one — the **platform** merges config.yaml providers into its own runtime and effective view (see below and `multi-tenant-platform.md` / `api-studio.md`): the daemon captures `AppConfig.Providers` at bootstrap, `cascadePlatformProviders` merges them with the DB cascade (config.yaml is the base layer, DB wins on a name collision) so both are runnable, and it also publishes them via `api.SetLocalProviders` so `GET /api/settings/providers/effective` returns them under `provider_sources[name].source == "local"` with `read_only: true`, deduped to one entry per instance name regardless of pod count. **Secrets are always masked in that HTTP view** (`maskValue` over `providerSecretKeysForType`); the real keys stay in the trusted daemon process and never cross the API boundary.

The catalog of provider types offered by the overlay is `codeProviderTypes()` in `pkg/launcher/tui_code.go`. It mirrors the full set of providers Astonish supports (`provider.ProviderDisplayNames`) so anything configurable from a plaintext config file can be added through `/models`: **OpenAI, Anthropic, Google GenAI (Gemini), Groq, xAI, xAI (OAuth), OpenRouter, Poe, SAP AI Core, LiteLLM, OpenAI Compatible, Ollama, and LM Studio.** Each entry declares the input fields it needs via `backend.ProviderField` (label, `Secret`, `Default`, `Optional`), and the overlay form renders those fields generically — most providers need only an `api_key`, while SAP AI Core collects OAuth credentials (`client_id`, `client_secret`, `auth_url`, `base_url`, `resource_group`) and LiteLLM/OpenAI-Compatible add a `base_url`. xAI (OAuth) uses the RFC 8628 device-code flow (`backend.XAIOAuthBackend`) so the overlay can display the user code while waiting for browser approval. A drift-guard test (`TestCodeProviderTypes_CoversAllSupportedProviders`) fails if a newly-supported provider is not added to this catalog.

`AddProvider` writes the instance (`type` + fields such as `base_url`) into `AppConfig.Providers`, stores the API key directly in `config.yaml` under `providers.<name>.api_key`, and calls `config.SaveAppConfig`. Because `GetProvider` reads `api_key` straight from the instance map, the new provider is usable immediately — the user can then pick it in `/model`. `RemoveProvider` deletes the instance and clears `general.default_*` if it pointed at the removed provider.

> **Config vs. database boundary.** Local `code` mode loads and persists only from the config file — it needs no database connection. Platform mode continues to use its database (and can also read config). Do not couple the code-mode provider path to `entstore` or any platform store.

**Per-turn driving.** `localAgentBackend.RunTurn` builds an ADK agent + `runner.Runner` around the wired `ChatAgent` and iterates `runner.Run(...)`. It is a slim version of Studio's `ChatRunner.Run`: it handles text (with partial-streaming dedup), tool calls/results (redacted, `announce_plan` skipped), usage, and approvals via the same state-delta + turn-suspension protocol. Studio-only surfaces (network-denial prompts, tutorial blueprints, app previews) are intentionally omitted because there is no sandbox and no platform.

**Event bridge (Option B).** Rather than duplicate SSE→event mapping, `RunTurn` emits the exact `(type, data)` payloads `ChatRunner.emitEvent` produces, marshals each into a `client.SSEEvent`, and feeds it through the shared `mapSSEToEvents` translator in `tui_chat.go`. There is exactly one translator; new event kinds are added there, never in a code-mode-only path.

**Sessions.** Code-mode sessions are **persisted to disk** via a `session.FileStore` (wrapped by `common.NewAutoInitService`) rooted at `<sessionsDir>/code/`, under the app name `astonish_code`. They survive restarts and are isolated from Studio/chat sessions two ways: the distinct app name, and the dedicated `code/` subdirectory. Transcript storage identities remain **directory-scoped**: `codeUserIDForDir` hashes the trimmed absolute invocation path to `local_user_<16 hex characters>` without changing legacy hashes/paths. For Git projects, managed workspace bindings and registered invocation/original/canonical owner aliases group `/sessions` across the project; discovery does not scan arbitrary local owners. Non-Git Current mode retains directory-only discovery. **Startup is always a fresh session** — code mode does not auto-resume the last conversation. `ListSessions` enumerates persisted sessions for registered project owners (or the current directory without Git), newest-first with titles/message counts and managed workspace context; `ResumeSession` loads same-workspace history or requests a fresh-process handoff for a different recorded directory, powering the `/sessions` picker. A new session's title is derived from its first user message (`deriveSessionTitle` → `FileStore.SetSessionTitle`). All session-service calls route through `effectiveUserID()` (falling back to the base `local_user` when unscoped, e.g. in tests). Because the store is a `FileStore`, code-mode transcripts also get on-disk credential redaction wired by the factory.

**Plan history chronology.** `localAgentBackend.loadHistory` is shared by resume and rollback. It anchors each plan identity at its successful `announce_plan` response when retained (including legacy responses), otherwise at its first retained snapshot event—even when that event has no message content. Later snapshots update the original card in place; they do not append another card after the final answer. Rejected announcements do not establish plan anchors. Inherited session state with no retained anchor is projected before the retained conversation, never after it. After local rollback, the adapter ignores FileStore's pre-truncation state cache and uses retained event snapshots, so removed plans/revisions cannot reappear on same-process resume. This changes transcript projection only; execution state, lifecycle persistence, and PLAN.md sidecars are unchanged. `pkg/launcher/plan_history_order_test.go` covers real FileStore reopen/rollback and the shared linear transcript projection.

**Safety model.** Tools run unsandboxed with the user's own permissions. Safety comes from two code-mode authorization gates (see [Tool & folder authorization](#tool--folder-authorization-code-mode)): non-read-only tools require per-tool authorization, and paths outside the project working directory require folder-access authorization. `--auto-approve` / `--yolo` bypasses both gates.

**Project guidance (AGENTS.md).** Code mode follows the [agents.md](https://agents.md) convention: at startup it loads project instructions into the system prompt. `RunCodeTUI` builds the agent with `LoadProjectContext: true`, and the factory calls `agent.LoadProjectContext(workspaceDir)`, which:

- walks **upward** from the working directory to the project root (the first ancestor containing `.git`), reading the nearest `AGENTS.md` at each level (falling back to `CLAUDE.md` when a directory has no `AGENTS.md`);
- prepends the global `~/.config/astonish/AGENTS.md` (honoring `XDG_CONFIG_HOME`) at lowest precedence;
- concatenates them **root-first so the nearest file appears last** (highest precedence), skips empty files, tags each block with a provenance comment, and caps the total at ~32 KiB.

The merged Markdown is injected as a `## Project Guidance` section in `SystemPromptBuilder` (near the top, after INSTRUCTIONS.md), so conventions, build/test commands, and gotchas are always in view. Platform chat does **not** load these files — it uses per-team instructions from the database — so the behavior is gated behind `ChatFactoryConfig.LoadProjectContext`.

**MCP tools use the fixed bridge in code mode.** As in Studio/platform, configured MCP servers remain catalog entries rather than provider-visible declarations. The agent uses `search_tools`, `describe_tools`, and `execute_tool`, keeping the declaration prefix stable even when MCP configuration is large. See [mcp.md](mcp.md#tool-surfacing-through-the-fixed-bridge).

**Log isolation.** Because code mode runs the agent in-process while the bubbletea alt-screen owns the terminal, `RunCodeTUI` redirects the standard `log` writer and slog's default handler away from the terminal for the TUI's lifetime (`redirectLogsForTUI`). This prevents background log lines — notably ADK's `runner` `log.Printf("Event from an unknown agent: …")`, emitted for every event whose author (`chat`/`system`/`knowledge`) differs from the runner's root agent name — from corrupting the display. Studio chat never hit this because its logs go to the daemon log file. In `--debug`, the logs are written to `<configDir>/code-debug.log` instead of being discarded, and the previous logging config is restored on exit.

**Native prerequisites are self-provisioning.** Code mode runs on the user's own machine, not in a sandbox container, so the two native prerequisites are handled automatically rather than assumed pre-installed. The tree-sitter shared library (`libastonish-treesitter.{so,dylib}`) is **compiled from embedded C sources and cached on first use** when it is not already present — see [code-intelligence.md](code-intelligence.md#library-resolution-and-local-auto-build). This needs a C compiler (Xcode Command Line Tools on macOS); without one, the structural tools return an actionable error and the agent falls back to `grep_search`/`find_files`. **ripgrep is provisioned too:** `pkg/tools/ripgrep.ResolvePath` prefers an `rg` on `PATH` and otherwise downloads the pinned, SHA256-verified official release into `<config-dir>/astonish/bin/` (kicked off in the background at startup). `grep_search` is **ripgrep-only** — the naive pure-Go grep was removed, so if `rg` cannot be resolved the tool errors rather than silently returning worse results. So `astonish code` works out of the box on a stock machine, with tree-sitter navigation and full ripgrep search lighting up after the one-time setup.


**Context usage in the header (estimated fallback).** The header shows `Context <used>/<window> (<pct>)` from `usage` events. Some providers — notably local OpenAI-compatible proxies — return no token usage metadata, which would leave the figure at `Context 0`. In that case `driveTurn` calls `emitEstimatedContext`, which estimates the current context fill from the session's accumulated contents (via `session.EstimateTokens`, the same ~3 chars/token heuristic the compactor uses) and emits a `usage` event flagged `estimated`. Estimated readings update the context-occupancy figure (`Transcript.ContextTokens`, tracked as a max) but are **not** accumulated into cumulative session usage, since each estimate represents the whole current context rather than a per-call delta.

**Context on resume.** Both the estimate above and real provider usage only arrive *during a turn*, so a freshly resumed session would otherwise show `Context 0` until the next message. To avoid that, `ResumeSession` estimates the loaded session's context occupancy up front (`estimateContextTokens`, shared with `emitEstimatedContext`) and exposes it via `backend.Info().ContextTokens`. The TUI seeds `Transcript.ContextTokens` from `Info().ContextTokens` when resuming (`sessions.go`) and when opening into a resumed session (`newModel`), so the header reflects real utilization the moment the transcript loads. `Info().ContextTokens` is distinct from `Info().Usage` (which stays *cumulative* session usage); mixing the estimate into cumulative usage would over-count.

### Shell execution: interactive but non-paginating

`shell_command` runs commands in a real PTY (`pkg/tools/process_mgr.go`), so interactive programs work: when a command idles on a prompt the tool returns `waiting_for_input=true` + a `session_id`, and the agent responds via `process_write` / inspects with `process_read` / ends with `process_kill`. To make this usable directly from the top-level coding agent (as in chat mode), `process_read`/`process_write`/`process_kill`/`process_list` are on `mainThreadToolAllowlist`.

Because a PTY looks like a terminal, git and other CLIs would otherwise auto-launch a **pager** (`less`) that blocks forever waiting for keypresses — this hung `git diff`/`git status`/`git log` in session `ff25d217-7`. The child env therefore sets `PAGER=cat`, `GIT_PAGER=cat`, and `GIT_TERMINAL_PROMPT=0` (alongside `EDITOR/VISUAL=true`). This suppresses only the *unwanted auto-pager*; genuine interactivity is unaffected.

`shell_command` is also **cancellable**: `waitForShellSession` selects on `ctx.Done()`, so pressing Esc (which cancels the turn) kills the child process and returns promptly instead of waiting out the 120s timeout.

### UI never blocks on the backend

The TUI event loop must stay responsive even when the backend streams a burst of large tool outputs. Two mechanisms in `pkg/tui/app.go` ensure this:

- **Per-item markdown cache** (`renderAgentMarkdown`, keyed by width+content). `renderTranscript` runs on every event; without caching it re-ran goldmark + chroma syntax highlighting over the *entire* history each time, so per-event cost grew with the transcript and the loop fell behind (session `ff25d217-7`: the UI froze and stopped even accepting Esc while the backend kept committing/pushing in the background). The cache makes re-render O(changed item); it is cleared on resize because width is part of the output.
- **Event coalescing** (the `eventMsg` handler). A single `Update` applies the delivered event plus any already-buffered events (bounded, non-blocking drain up to `maxCoalescedEvents`) and repaints once, so a flood of output produces one repaint per batch instead of one per event. The drain is bounded so key messages (Esc/cancel) are never starved.

### Compaction visibility and `/compact`

Context compaction is automatic (threshold-based) and **durable in code mode**:

- **Child-session chain.** When the active session exceeds the threshold at a turn boundary, code mode creates a **child session** (`StateKeyParentID`) whose first events are the summary + recent turns, then switches to that child. The parent transcript is **never rewritten**, so `/rollback` can still reach pre-compaction turns after a reload. Resume follows `LatestDescendant` so the model always replays the tip (`[latest summary]+tail`), never raw 600k of history.
- **Visible.** A transcript notice (`Compacted context: X → Y tokens…`) and an estimated usage reading drop the header figure. Estimated readings are authoritative (may decrease).
- **Manual `/compact`.** Gated by `backend.CompactionBackend`; runs compaction **immediately** (creates the child session, updates the header). Studio's `/compact` still arms `ForceNextCompaction()` for the next model call (no child-session path there yet).

See [smart-compaction.md](smart-compaction.md#persistent-compaction-code-mode-child-session-chain).


### Rollback (`/rollback`)

Code mode can revert both the conversation and the working-directory file changes back to an earlier user message. Like `/models`, this is an **optional** backend capability — `backend.RollbackBackend` (`ListRollbackPoints` / `RollbackTo`), implemented only by `localAgentBackend`. The platform backend does not implement it (there is no host filesystem to snapshot), so `/rollback` (command, help entry, and slash-completion) is only offered when the active backend advertises the capability. The picker overlay lives in `pkg/tui/rollback.go` and mirrors the `/sessions` picker, including a confirmation step because rollback is destructive.

Two mechanisms combine, both keyed off **event position** so they stay consistent:

- **File revert — snapshot-on-write (`session.CheckpointStore`).** Before each turn runs, `RunTurn` records the turn's checkpoint boundary as the session's current event count and calls `CheckpointStore.BeginTurn`. During the turn, `driveTurn` sees each `write_file` / `edit_file` `FunctionCall` **before** the tool executes and calls `captureToolTargets`, which snapshots the target file's current content (or records that it did not exist) via `CheckpointStore.Capture`. The first capture of a path in a turn wins, so repeated writes in one turn still restore the pre-turn content. Snapshots are stored as `<sessionsDir>/code/checkpoints/<sessionID>/turn-<NNNN>.json`. The set of mutating tools (`write_file`, `edit_file`) mirrors the transcript's file-diff detection — no domain-specific special casing. Capture is best-effort and never blocks a turn.
- **Chat revert — transcript truncation (`FileStore.TruncateEvents`).** Rolling back to the user message at event index `P` truncates the session to its first `P` events and rewrites the on-disk transcript (via `Transcript.Rewrite`), updating the index message count. This is the one sanctioned exception to the package's "never delete a transcript entry" rule (see `pkg/session/AGENTS.md`): it is user-initiated and rewrites rather than silently dropping lines.

`ListRollbackPoints` enumerates the session's user-authored text events (oldest first), annotating each with the number of files a rollback would restore (`CheckpointStore.FileCountFrom`). `RollbackTo(pointID)` restores files with a turn index `>= P` **newest-turn-first** (so the earliest pre-image for an overlapping file wins), then truncates the conversation, clears accumulated usage, and returns the rebuilt history — which the TUI applies via `Transcript.Reset` + `LoadHistory`. Deleting or resetting a session also discards its checkpoints (`CheckpointStore.DeleteSession`).

### Event model

All UI state is driven by `events.Event`. The platform backend maps Studio SSE types (`text`, `tool_call`, `tool_result`, `approval`, `network_denial_hint`, …) into the same kinds. Unknown / Studio-only events soft-degrade to `system` notices.

### Transcript reducer

`Transcript.Apply(Event)`:

- Sticky agent bubble for streaming text (Studio); code mode uses a linear thread (`LinearThread`, see [Linear thread (code mode)](#linear-thread-code-mode))
- Tool activity folds for call/result pairs
- Approval sets `Awaiting`; next user message is the approval response
- Network denial prompts set `Awaiting`; the selected allow/deny key calls the Studio network-grant API directly

## UI chrome

```
Astonish · https://… · user@example.com     Context 20.0k/200.0k (10%) · Usage 4.6k
────────────────────────────────────────────────────────
transcript viewport
────────────────────────────────────────────────────────
[live status / spinner]
╭──────────────────────────────────────────────────────╮
│ ❯  Message Astonish…                                 │  ← bordered composer
╰──────────────────────────────────────────── Normal ──╯
provider / concrete-model                auto-approve
Enter send · … · ctrl+c quit            ← idle
esc cancel · ↑↓ scroll · ctrl+c cancel  ← while a turn is streaming
```

**Cancel keys.** While a turn is streaming, both **Esc** and **Ctrl+C** call `cancelInFlightTurn` (`pkg/tui/app.go`): they fire `turnCancel` (the per-turn context passed to `Backend.RunTurn`), clear streaming state, and append a `Turn cancelled.` system line. Esc never quits the app when idle; Ctrl+C still quits when nothing is running. Overlays (sessions, model picker, rollback, file viewer) and the approval card continue to own Esc when open (close / deny).

The header intentionally stays a single row: the left side identifies the connected Astonish platform URL and logged-in user from the remote login config (in local code mode it shows `Astonish · code`); the right side shows **context utilization** — the primary metric when coding. `Transcript.ContextTokens` tracks the largest per-call token reading in the latest turn (an LLM tool loop grows the prompt each call, so the max reflects current context-window fill), fed by live `usage` SSE events (`headerUsageText` in `pkg/tui/app.go`). When the active model's context window is known (`contextWindowFor`, a domain-agnostic family-substring lookup), it renders as `Context <used>/<window> (<pct>%)`; otherwise just `Context <used>`. A compact cumulative session `Usage <total>` is appended after the context figure. Both fall back gracefully (`Context 0` only for a brand-new session before its first turn; resumed sessions seed `ContextTokens` from `Info().ContextTokens` so they show real utilization on load). The layout consumes the full reported terminal height so the footer help line lands on the final row instead of leaving a blank strip below the TUI.

The footer metadata is a **single row** under the composer (`renderFooterMeta`). Left is the active provider and resolved concrete model when the platform reports them through model-status or `model_changed` events. It deliberately avoids displaying the raw model label `default`, because that is a cascade placeholder rather than useful runtime context; until a concrete model is known, the footer shows the provider with `model resolving…`. In **code mode** the same row also shows the abbreviated project folder from `backend.Info.WorkingDir` (home prefix collapsed to `~` via `abbreviateHomePath`, the same helper the welcome card uses). The folder is glanceable only — no `Working in` prefix, no extra chrome row — and is left-truncated (`truncatePathLeft`) or dropped entirely when the terminal is too narrow; Code prioritizes complete Folders/Tools indicators before model/path text. Platform mode leaves `WorkingDir` empty on purpose and must not fall back to process CWD. `/status` is the unambiguous place for the full folder path (`Folder: …`). The welcome card still shows `Working in <path>` once at session start; that is not a substitute for the persistent footer.

Composer styles live in `theme.go` (`ApplyTextareaStyles` clears default
AdaptiveColor cursor-line backgrounds that break dark alt-screen UIs).

## Rendering

| Surface | Implementation |
|---------|----------------|
| Empty state | Centered welcome card inside the viewport for new/empty chats, with an orange centered Code title (Platform retains its own theme) and concise onboarding copy; it is not a transcript item and disappears as soon as the first user message starts the conversation |
| User messages | Full-width neutral blue-gray outline bubble in Code; long prompts are height-capped and use a bottom-border `double-click to expand/collapse` affordance |
| Agent markdown | `pkg/tui/render.Markdown` — headings, lists, inline code/bold |
| Markdown tables | Code uses `TableLayoutFramed`: aligned outer/header/row rules, one-cell padding, emphasized headers, wrapped inline-formatted cells and Unicode cell-width accounting. Identifier columns get space first; when columns cannot fit, labeled stacked rows preserve every cell rather than truncate content. Ragged rows, escaped pipes and incomplete streamed tables retain readable content. Platform keeps `TableLayoutLegacy`. |
| Code fences | `pkg/tui/render.CodeBlock` — chroma highlight + numeric gutter |
| Tool activity | `pkg/tui/render.ActivitySummary` + `StatsFromSteps` (`+N/−M`); click-to-expand reveals **raw request args and response JSON** (not file diffs) |
| Network authorization | Inline transcript notice plus a focused approval card for OpenShell proxy denials; `enter`/`y` allows the blocked host, `b` allows the suggested broader pattern, and `n`/`esc` denies |
| File diffs | **Main-thread** `ItemFileDiff` single-gutter editor view (one line-number column colored to match the line — neutral for unchanged context, red for a removed line, green for an added line — plus the ± marker and content) on successful `edit_file`/`write_file`. Prefers `verification_context`; falls back to args. **Both paths render a line-level diff of the replacement**: the tool's `verification_context` (built by `buildVerificationContext` in `pkg/tools/edit_file.go`) runs a line-level LCS diff (`diffMatchLines`) between the removed and added blocks, so identical lines inside a multi-line replacement render as unchanged context (space marker) rather than as a churned `-`/`+` pair — only the lines that actually differ carry a marker. The args fallback (`edit_file` with `old_string`/`new_string`) mirrors this with its own LCS diff (`rowsFromOldNew` → `diffOps`) and keeps a few unchanged context lines around each hunk (git-style), collapsing longer unchanged runs to a `…` gap. Neither path dumps the whole old block as removed and the whole new block as added. The `+N/−M` badge counts only changed lines (`diffLineStats` / `statsFromVerification` over the `+`/`-` markers), so it matches the rendered diff (the web transcript's `activityStats` applies the same line-level count). The header shows the file path **relative to the workspace root** (the process CWD, threaded from the model as `workDir` and passed into `render.RenderVerificationDiff`/`DiffFromToolArgs`); absolute paths outside the root or paths without a resolvable root are shown as-is |
| Generated files / reports | `artifact` SSE events render as a compact “Files generated” list in the transcript. Clicking a file opens a full-screen file viewer; `Esc` returns to the main chat. Markdown artifacts render through the same terminal markdown renderer as agent responses, while other extensions render as scrollable raw/code content with line numbers. |

Streaming: unclosed fences render as incomplete code blocks (header shows `…`).

### Sticky agent (Studio parity)

During a turn with tools, there is **one** agent bubble:

1. Interstitial text between tools **replaces** the previous text (not stacked).
2. While `Provisional`, it renders as **Thinking** (muted), not the final response style.
3. Tools fold into activity blocks, but a **code change closes the current fold**: any tool that runs *after* an `ItemFileDiff` starts a **new** activity fold so it renders below the change instead of merging back into the fold above the diff. Consecutive tools with no diff between them still share one fold (`reusableActivityInTurn` returns the last fold only when no `ItemFileDiff` follows it).
4. Layout order interleaves folds and diffs chronologically, with the sticky agent last: `user → (activity → file_diff?)* → agent`. Each `ItemFileDiff` is inserted immediately after the activity fold that produced it (`fileDiffInsertIndex`), and `ensureAgentAfterActivity` keeps the agent bubble after the final tool surface.
5. On `done`, provisional is cleared and the last text is rendered as the full agent response (markdown/code).

### Linear thread (code mode)

Code mode (`astonish code`) opts out of the sticky-agent collapse and renders a **chronological reasoning trail** instead. `Transcript.LinearThread` is set from `info.Mode == "code"` in `newModel`; Studio/platform chat leaves it `false` and keeps the sticky behavior above.

When `LinearThread` is true:

1. Each run of agent text becomes its **own permanent message**. Streaming text appends to the current bubble only while that bubble is still the last item; once a tool fold (or anything else) follows, the next text starts a **new** `ItemAgent`. Messages are never `Provisional` (they render as regular markdown immediately) and are never replaced or reordered below tools — `nextTextReplaces` and `ensureAgentAfterActivity` are bypassed.
2. Tools still group into activity folds, but a **message between tool groups breaks the group**: a fold is reusable only when it is the trailing item in the turn (`trailingActivityInTurn`), so `tools → message → tools` produces two separate folds. The Studio "close the fold on a code change" rule is subsumed by this stricter check.
3. The resulting layout is chronological: `user → agent → activity → agent → activity → …` as events arrive.
4. `LoadHistory` mirrors the live behavior on resume: the `agent` branch skips `nextTextReplaces` when `LinearThread` is set, so each historical agent message is preserved as its own bubble rather than collapsed into one per turn.

## Rendering roadmap

| Phase | Surface |
|-------|---------|
| Done | Composer, markdown/code/tables, sticky Thinking, activity + diffs |
| Done | Approval overlay (`y`/`n`), sessions picker (`/sessions`, `ctrl+l`), resume history, `/new` |
| Done | Bare `astonish` TTY entry and local `@file` mention completion/context injection |
| Done | Terminal plan mode (`/plan`, `shift+tab`) via per-turn `systemContext` |
| Later | Deeper reconnect polish |

### Approvals

When SSE emits `approval`, the TUI shows a focused card (tool name + args preview).
Keys: `y` / `enter` approve, `n` / `esc` deny, `1`–`9` pick option. Response is sent as a
follow-up `RunTurn` message (same as Studio).

### Network authorization prompts

When OpenShell blocks outbound network access, Studio emits `network_denial_hint`. The terminal backend maps that into `KindNetworkDenial`, preserving the session id, sandbox name, blocked host/port, binary, rationale, security notes, and suggested broader pattern. If the SSE hint carries only a session id, the backend polls `GET /api/studio/sessions/{id}/network-denials` to hydrate pending draft-policy details before rendering the prompt. The event is emitted generically for any blocked `http://` or `https://` endpoint the backend can identify, including shell-command/curl failures where the failed output is generic but the original command contains URLs.

The UI mirrors Studio Chat’s `NetworkDenialPrompt` in terminal form:

- `enter` / `y` approves the specific chunk when a `chunk_id` exists; stdout-derived denials without a chunk use the broader host/port approval endpoint.
- `b` approves `broader_pattern` when the backend suggested one.
- `n` / `esc` denies or acknowledges the pending denial.

Approvals and denials call the network-grant REST endpoints directly instead of sending a normal chat message. The prompt is dismissed immediately when the user presses an allow/deny key; the REST call and optional retry run asynchronously so the UI can repaint with an “Approving network access…” progress state instead of leaving the dialog visible. After a successful approval, the terminal sends the same retry instruction Studio uses: “I just approved network access to <host>. Please retry the previous command that was blocked by the proxy.”

### Tool & folder authorization (code mode)

Because code mode runs tools **unsandboxed on the user's machine**, two authorization gates make it safe-by-default. Both are code-mode only (`ChatAgent.EnforceAuthorization`, set from the launcher) — Studio/platform keep their existing behavior — and both are fully bypassed by `--auto-approve` / `--yolo`. The policy is `agent.SessionAuthPolicy` (in `pkg/agent/tool_authorization.go`), one per session, stored on the `ChatAgent`. The two `BeforeToolCallbacks` run **after** the credential/secret callbacks and **before** the Plan-mode gate, so Plan mode still hard-blocks first.

### Code verification progress

Child completion and phase acceptance are separate: successful children retain their own final execution durations, and Code phase completion is requested explicitly after the delegate join. During verification, the local runtime emits ephemeral `code_plan_verification` updates (start, one-second elapsed heartbeats, finish) bound to plan ID/revision/phase. The Code TUI displays a separate verification timer in live status, sidebar, compact progress and Ctrl+G detail; detail includes the command. A retry projects its phase as running while preserving saved failed evidence until the next verified snapshot. Completion only follows passing persisted evidence; failure does not stop parent recovery. These local-only events are not a new Studio/SSE API contract and are not restored as live work.

The default verifier retains an 8-KiB output prefix, enforces its ten-minute deadline, kills the Unix process group on timeout, and bounds inherited output-pipe waits to one second. Non-Unix platforms use a direct-process fallback. Detached descendants that deliberately escape a Unix process group are not guaranteed to be terminated. Recent command output remains available in the settled tool result/evidence, not streamed live.

### Code permission lifetimes and controls

Plan approval offers explicit safe and full-access actions for each cadence: run to completion or pause for review after each verified phase. There is no **p** permission toggle. Arrows/Tab change only the highlighted action and its single explanation; Enter, a displayed number or a label click submits that action. The safe run is the default and **y** always selects it. Full-access approval permits eligible tools and outside folders without further consent prompts for this plan; it changes consent, not OS privileges, sandbox isolation, authentication or tool availability. Required questions and phase-review checkpoints still pause. The selected full-access explanation states “Not sandboxed”; the permission screen retains the OS-account and external-service risk warning.

Full access is a trusted, process-local lease bound to the saved session, plan identity and approved invocation. Main, deferred `execute_tool`, child and verification paths recheck live authority. It survives internal continuation, retry, correction, ordinary Normal-mode definition revision, cancellation/resumption and same-process compaction. Completion with passing evidence **and Results**, replacement, a fresh Plan/Graph-Plan revision or explicit revocation retires it. A reopened process restores cadence/progress but **not** this lease. **Ctrl+P** or **/permissions** opens the Code-only permission screen: inspect effective grants, revoke a plan lease or broad session-folder grant, or explicitly re-enable plan access for the displayed current identity. Errors are shown without claiming a changed grant. The permission screen uses the same bordered, padded picker layout, highlighted `›` row and bounded up/down navigation as `/models`. Folders, Tools and Plan access are always selectable rows, including in new sessions. A short status appears beside each row and only the selected row's explanation appears below. Enter switches Folders and Tools between session-wide consent and approval-required mode, independently. Enabling folder access saves a session first if necessary without starting an LLM turn; broad folder consent is durable, while tool consent remains process-local. Plan access retains identity-bound enable confirmation and revocation; without an active plan it explains that requirement. Navigation never changes authority. Session-picker restore uses the backend's active descendant ID, not the selected root ID, for the header, transcript and permission reads. CLI `--auto-approve` / `--yolo` remains a separate override and cannot be revoked by this screen.

Folder prompts offer **1 Allow**, **2 Always Allow** (this directory), **3 Always allow any folder for this session**, **4 Deny**. Tool prompts remain **1 Allow**, **2 Always Allow**, **3 Deny**. Numeric responses decode the displayed option list; historical three-option folder requests retain 3=Deny. The broad folder choice is saved as owner-validated session metadata before retrying, persists across process restart/compaction/rollback, and is revocable independently of tool grants. It does not grant every tool (only the existing one-shot authorization for the approved call), change the project root to `/`, or leak to a different session. Failed persistence leaves permission unchanged. Rollback uses latest consent, not old transcript consent. Ordinary per-directory/tool grants remain process-policy grants, distinct from this durable broad-folder setting.

The single-row Code footer keeps **Folders** and **Tools** in fixed order, including during pending plan approval: **○** means broad access requires approval, **✓** means effective broad access is currently granted, and **?** means permission state is unknown/loading or unavailable. A check does not mean permanent access: scope, CLI override and revocation details belong in **/permissions**. Session-wide folder consent affects only Folders; all-tools consent affects only Tools; an active matching plan lease or CLI override affects both. Highlighting a full-access choice never changes these indicators. Narrow terminals prioritize the indicators and truncate the model/path as needed. Completed plans remain visible in history/sidebar but provide no execution authority: later questions and unrelated delegation run in Normal mode without old phase requirements. Tools/outside paths prompt again unless independently allowed. All-complete-without-Results remains active awaiting acceptance. Completion never resets independent session grants. This workflow is local Code only; remote Chat, Studio and Bot policy are unchanged.

Coverage combines policy/race tests, real FileStore launcher tests and scripted-provider **real CLI PTYs** (`TestCodePlanPermissionsPTYAcceptance`, `TestCodeSessionFolderPermissionsPTYAcceptance`). Temporary HOME/state and isolated external directories prove consent mechanics, not arbitrary model judgment or prevention of all shell escapes.

**1. Tool-execution authorization (Normal mode only).** The read-only / navigation baseline is `agent.SafeTools` — the *same* allow-list Plan mode uses. In Plan mode that list is a hard allow-list and non-safe tools are refused outright (no prompt). In Normal mode the list is reused as the **auto-allow baseline**: safe tools run freely, but any other tool (`write_file`, `edit_file`, `shell_command`, `memory_save`, `delegate_tasks`, …) pauses for authorization. `RequiresToolAuthorization(name, planMode)` decides; grants are:

- **Allow** — authorizes a single upcoming execution of that tool (consumed on use).
- **Always Allow** — authorizes every not-whitelisted tool for the remainder of the **session** (`GrantAllToolsSession`), surviving `ResetForNewTurn` so the user is not re-prompted on subsequent turns. (An iteration-scoped variant, `GrantAllToolsThisIteration`, still exists for callers that want turn-only breadth, but the "Always Allow" prompt maps to the session grant.) Folder scoping is independent: an out-of-scope path still prompts via the folder gate.
- **Deny** — returns `AuthorizationDeniedMessage` as the tool *result* (not an error) so the model self-corrects instead of aborting.

**2. Folder-access authorization.** By default tools may only touch the project working directory (`ChatAgent.WorkingDir`, resolved absolute + symlink-resolved) and its subtree. `OutOfScopePaths` inspects only declared path-bearing arguments — `path`, `file_path`, `working_dir`, `dir`, `search_path`, and the list key `paths` — rather than recursively scanning arbitrary argument values. Consequently task descriptions/instructions, URL strings, and slash-bearing prose or glob patterns are not mistaken for filesystem access. **Free-form command args are also inspected:** for the `command` key (`shell_command`), `pathscope.ExtractCommandPaths` heuristically pulls path-shaped operands out of the command string — absolute (`/…`), home (`~`/`~/…`), and parent-escape (`../…`) tokens — and feeds them through the same containment check. This closes the bypass where `shell_command(command:"cat ~/Downloads/x")` or `ls /` would otherwise read outside the project root without ever tripping the gate. The extractor is intentionally conservative (default-deny biased) and its limits are documented on `pathscope.ExtractCommandPaths`: shell is not fully parseable (command substitution, variables, `eval`, here-docs, nested shells can hide paths), so an *empty* extraction is **not** proof a command is in-scope — it is a best-effort surface for the common escape shapes. The tokenizer is **quote-aware**: a single- or double-quoted span is one atomic token, so literal data inside quotes (commit messages, prose, patterns) is only flagged when the quoted content *itself* is path-shaped — a command that merely *contains* a `/`, `~/`, or `../` inside a quoted string (e.g. `git commit -m "fixes A / B"`) does **not** trigger a prompt, while `cat "/etc/passwd"` still does. Containment uses `filepath.Abs` + `filepath.EvalSymlinks` + `filepath.Rel` and rejects `..` escapes; paths are normalized with `~` expansion and deepest-existing-ancestor symlink resolution so a not-yet-created `write_file` target still resolves correctly. All path/containment primitives live in **`pkg/pathscope`** (the single source of truth shared by the agent gate and the `shell_command` runtime guard below). Any path outside the root pauses for authorization:

- **Allow** — authorizes a single upcoming access to that path.
- **Always Allow** — authorizes the directory (its subtree) for the rest of the process's session policy.
- **Always allow any folder for this session** — saves broad folder consent for this owned session, surviving reopen; independent tool checks remain.
- **Deny** — returns `FolderAccessDeniedMessage`; the model stays in-project or asks the user.

**Implicit in-scope: Astonish's own state directory.** Beyond the project root, the policy is constructed with the Astonish config/state directory (`config.GetConfigDir()` — e.g. `~/Library/Application Support/astonish` or `~/.config/astonish`) as an **extra allowed root** (`NewSessionAuthPolicy(root, extraRoots...)` → `allowedRoots`). Paths under it — session transcripts, the session `PLAN.md`, per-session workspaces, config — are always in-scope and never prompt, because the agent writes there routinely as part of normal operation and that directory is owned by Astonish, not the user. These allowances are fixed at construction, do not depend on a user grant, and are checked by both `PathAllowed` and `OutOfScopePaths`. Genuinely unrelated out-of-project paths are still denied.

**Implicit in-scope: well-known harmless special paths.** A small fixed set of special filesystem paths is **always** allowed regardless of the project-root boundary, via `pathscope.IsAlwaysAllowedPath` (the single source of truth shared by both `PathAllowed` and `pathAllowedNoConsume`/`OutOfScopePaths`). This covers two categories: (1) exact paths like `/dev/null` — agents routinely redirect output to it, and prompting is pure friction since it discards data; and (2) directory trees like `/tmp` and `/private/tmp` — agents routinely write temporary files there, and the contents are ephemeral with no security sensitivity. The check runs against the normalized (absolute, symlink-resolved) path; for exact entries forms like `/dev/./null` that resolve to `/dev/null` are covered while genuinely different device nodes (`/dev/zero`, etc.) are not; for directory entries any path equal to or under the directory is covered (via `PathWithin`) while similarly-named paths like `/tmpdata` are not. Like the state-directory allowance, this is not a consumable grant and does not depend on any user approval.

**Single prompt per call (folder grant subsumes the tool grant).** The folder-access gate runs *before* the tool-execution gate. Without coordination, a not-whitelisted tool that also touches an out-of-scope path (e.g. `shell_command`) would prompt **twice** — once for the folder, then again for the tool on the retry. To avoid that, when a folder grant is applied for a tool that still requires tool-execution authorization, `ApplyAuthorizationDecision` also records a one-shot `GrantToolOnce(tool)` for the immediate retry. The single approval the user gave therefore covers both gates for that one call; the tool gate still guards every other call in the session. The folder-access gate runs *before* the tool-execution gate. Without coordination, a not-whitelisted tool that also touches an out-of-scope path (e.g. `shell_command`) would prompt **twice** — once for the folder, then again for the tool on the retry. To avoid that, when a folder grant is applied for a tool that still requires tool-execution authorization, `ApplyAuthorizationDecision` also records a one-shot `GrantToolOnce(tool)` for the immediate retry. The single approval the user gave therefore covers both gates for that one call; the tool gate still guards every other call in the session.

**Defense-in-depth: `shell_command` runtime guard (reserved for non-interactive callers).** `pkg/tools` carries a secondary, **grant-blind** guard: when `tools.SetScopeRoot(root)` is set, `ShellCommand` hard-rejects any command whose extracted operands resolve outside that root (an `access denied` error, not a prompt), reusing the *same* `pathscope` extraction + containment logic as the agent gate so the two enforcement points cannot drift. This guard is **deliberately NOT wired in the interactive code-mode launcher.** In the interactive loop the folder-access gate above is the authoritative, *grant-aware* enforcer: it prompts, and once the user approves an out-of-scope path it records a grant so the retry succeeds. Engaging the grant-blind guard there would re-reject a path the user just approved (the "approved but still fails" regression). `SetScopeRoot` is therefore reserved for genuinely non-interactive callers that cannot surface a prompt (e.g. the ReAct planner or scheduler auto-approve); a future wiring there will pass the same `workspaceDir`. When no scope root is configured (personal/CLI, Studio, interactive code mode, tests) the guard is a no-op, preserving existing behavior.

**Grant lifetimes.** Tool grants come in two breadths. A per-tool "once" grant and the iteration-scoped allow-all (`GrantAllToolsThisIteration`) are **iteration-scoped**: `ResetForNewTurn()` clears them when a genuinely new user message begins — not when resuming after an approval pause (the backend distinguishes the two via an `IsApprovalResponse` turn flag). The **session** allow-all grant (`GrantAllToolsSession`, what the tool gate's "Always Allow" records) and folder "for session" grants both persist for the life of the policy and survive `ResetForNewTurn`, so the user is not re-prompted on later turns. A "once" path grant is *preserved* across `ResetForNewTurn` (it is issued during the approval pause and must survive into the resumed turn where the tool actually runs) and is **consumed at execution time** by `ConsumePathGrants`: when the folder gate decides a call may proceed (`OutOfScopePaths` returns empty), it deletes any one-shot grant that covered a path arg, so a later access to that same out-of-project path prompts again. Without this consume step an "Allow" would silently behave like "Always Allow".

**Suspend / resume protocol.** When a gate needs authorization it atomically claims the session's single pending-owner slot with a `PendingAuthorization` (kind `"tool"` or `"folder"`, the tool name, and any out-of-scope paths) before emitting an overlay. A concurrent callback cannot replace that owner; duplicate or distinct requests remain suspended until the current decision is consumed. `ApplyAuthorizationDecision` claims and clears the owner atomically, so repeated key events cannot apply one response twice. Main-thread authorization then suspends the turn using the same `awaiting_approval` state-delta the run loop already reads. The state delta carries `approval_kind` (`tool`/`folder`), the option list (`ToolApprovalOptions()` / `FolderApprovalOptions()`), and — for folder requests — the requested path(s). The user's choice arrives as the next turn's message; `ApplyAuthorizationDecision` maps the response (exact label, numeric `1`/`2`/`3`, or `y`/`n`) to the right grant and either re-drives the tool or returns the denial message. Option label strings (`Allow`, `Always Allow`, `Deny`) are the contract between the TUI overlay and `ApplyAuthorizationDecision` — `Always Allow` is the broader, **session-scoped** grant (all not-whitelisted tools for the session for tool requests, the directory for the session for folder requests), disambiguated by the pending request's kind.

The TUI renders these as an approval overlay branch keyed on `ApprovalKind`, presenting a **cursor-navigable vertical list**: three tool choices and four folder choices (including broad session-folder consent). ↑/↓ (or `j`/`k`) move the cursor, **Enter** submits the highlighted option, and the cursor defaults to the first option (**Allow**) so a bare Enter accepts the safe default. Number keys `1`/`2`/`3` and `y`/`esc` remain accelerators. Folder prompts additionally show the requested path and the allowed project root.

**Sub-agent authorization (blocking gate — distinct from the main-thread protocol).** Tools run by delegated sub-agents (`delegate_tasks`) execute on **separate goroutines while the parent turn is still in flight**, so they cannot use the main-thread "return `pending_authorization`, end the turn, resume via the next `RunTurn`" protocol above — the parent turn's event channel is still open. Instead the sub-agent path is a **blocking channel gate**: the `SubAgentManager`'s `AuthorizationGate` / `GetAuthPolicy` callbacks (wired in `chat_factory.go` only when the parent has `EnforceAuthorization && !AutoApprove`) call `ChatAgent.SubAgentAuthGate`, which the code-mode launcher (`tui_code.go`) implements by emitting an `approval` event (carrying `sub_agent: true` and the task name) and then **blocking the sub-agent goroutine** on `localAgentBackend.subAgentAuthRespCh` (select-with-`ctx.Done()` so a cancelled turn cleanly denies). The sub-agent gate applies the same `SafeTools` tool-execution and `OutOfScopePaths` folder checks against the **parent's** `SessionAuthPolicy`, and applies "Always Allow" grants there so both threads share one policy.

When the user answers, `submitApproval` (`pkg/tui/approval.go`) calls `backend.RespondSubAgentAuth(choice)`. Sub-agent prompt/response lifecycles are serialized by `subAgentAuthMu`, so only one child can own the overlay and response channel at a time. `RespondSubAgentAuth` is the **routing discriminator** between the two protocols: it returns `true` (and delivers the decision on the channel) only after atomically claiming the mutex-guarded `subAgentAuthPending` flag. Repeated key events therefore cannot deliver a second decision. When it returns `true` the TUI must **not** call `RunTurn` — the sub-agent resumes the still-running parent turn on its own, and the TUI just re-arms `waitEvent` on the existing channel. When it returns `false` (no sub-agent blocked) the approval belongs to the main thread and flows through `RunTurn(choice)` as above. Non-code backends (platform chat) implement `RespondSubAgentAuth` as a no-op returning `false`.

### Delegation liveness (terminal)

The local backend forwards `SubTaskProgressEvent` metadata through the existing terminal event bridge; this is intentionally a terminal-local contract and does not change Studio/API behavior. The transcript reducer preserves each task's `queued`, `running`, `waiting_on_model`, `retrying`, `complete`, or `failed` state together with elapsed duration, last-activity age, attempt count, retry/failure reason, and the inactivity-watchdog flag. The delegation card renders those states directly, shows explicit waiting/retry/no-activity text instead of a perpetual generic “Thinking…”, and keeps tool/text activity available in the task detail overlay.

The agent emits heartbeat metadata while blocked on provider output. Tool calls/results, visible non-thought text and **a tool call that is still running** (tests, builds) count as activity; the `task_state` heartbeat carries the running tool in `tool_name`. Delegated tasks (Studio, channels and the Code TUI share `pkg/agent/sub_agent.go`) have **no short per-task or per-batch timeout** (the former 10-minute task and 25-minute fan-out deadlines are removed; `sub_agents.task_timeout_sec` is ignored and logs a deprecation warning). These rules stop a child instead:

- **Inactivity**: no activity of any kind for the inactivity window (default two minutes), e.g. a stalled provider call.
- **Progress check** every `progress_check_interval_sec` (default 10 minutes, `SubAgentConfig.ProgressCheckInterval`): the tool calls started since the previous check are compared; when one identical call (same tool and arguments) was repeated at least `LoopRepeatThreshold` times (default 15) and makes up nearly all of them, the child is stopped as a loop. Otherwise it continues and is checked again at the next interval.
- **Tool time limit** (`tool_timeout_sec`, default 30 minutes, `SubAgentConfig.ToolTimeout`): a running tool call counts as activity only up to this limit; a call running longer (a hung tool) stops the child. Stopping cancels the child's context: a local `shell_command` then kills its process group (`waitForShellSession` → `ProcessManager.Kill`), but a call already dispatched to a sandbox node is not interrupted and ends at its own `timeout` (at most 3600 s).
- **Maximum task duration** (`max_task_duration_sec`, default 90 minutes, `SubAgentConfig.MaxTaskDuration`): an absolute backstop per attempt for a child that keeps varying its calls without finishing. A child stopped by it is not retried.

Either stop interrupts the child runner, releases its semaphore slot, and returns the reason in the final `delegate_tasks` result; the existing outer retry occurs once only if the failed attempt had meaningful progress. Parent cancellation (Stop) always ends children immediately, and fleet agents keep their explicit execution timeout (`TimeoutOverride`).

### Sessions

- `ctrl+l` or `/sessions` — list sessions, `enter` resume, `d` delete with confirmation, `n` new, `esc` close
- `ctrl+n` or `/new` — clear local session id; next message creates a new server session
- Click a tool activity block to expand/collapse detailed execution rows; `ctrl+o` toggles the latest activity
- Click a generated file row to open it in the terminal file viewer; `Esc` returns to the chat thread
- Drag across transcript text to select it; releasing the mouse automatically copies the selected plain text to the system clipboard
- `astonish chat --resume <id>` — loads history via `GET /api/studio/sessions/{id}` on open
- In code mode, resuming a session that is open in another Astonish process (another `astonish code` or Astonish Desktop) fails with "session is open in another Astonish window — close it there first": `/sessions` shows it as an error line and keeps the current session, and `astonish code --resume <id>` fails at startup. See the session lock in [code-workspaces.md](code-workspaces.md).

### Paste handling

Pastes of up to three lines are inserted into the composer as-is and the composer grows vertically for multi-line typed input (up to four visible rows). A paste is collapsed to `[Pasted: N lines]` only when **that paste payload itself** contains four or more content lines; lines already in the composer are never counted. Pasting one line at a time (even until the composer has many lines) therefore stays expanded. When a multi-line paste collapses, only the newly inserted span becomes a placeholder, so surrounding typed text is preserved. Explicit multi-line editing with `Shift+Enter` / `Alt+Enter` / `Ctrl+J` is left expanded. Pressing enter expands the placeholder back to the full pasted content for history, transcript, `@file` expansion, and the platform turn. Each `[Pasted: N lines]` token is atomic: left/right (and word-motion) keys jump over the whole token, typing cannot insert inside it, and Backspace / `Ctrl+W` / `Alt+Backspace` / Delete remove the entire token in one step.

### Composer auto-grow

The composer height is computed by `composerTextHeight` from the **visual** (soft-wrapped) line count of the real textarea value, not just the number of explicit newlines. `visualLineCount` (`pkg/tui/wrap.go`) splits the value on `\n` and, for each logical line, adds the number of display rows it occupies when word-wrapped to `composerWrapWidth` — the terminal width minus the composer border/padding minus the 2-cell prompt, matching the width the textarea actually wraps at. As a result the field grows both when the user presses `Shift+Enter` **and** when a single typed line becomes long enough to soft-wrap onto a second row, so wrapped input behaves identically to an explicit newline. Growth is still capped at four visible rows (`composerMaxRows`), and a collapsed `[Pasted: N lines]` placeholder stays one row because it is a single short token. When the terminal size is not yet known (`width <= 0`), `visualLineCount` falls back to counting logical lines.

Because `bubbles/textarea` repositions its **internal** viewport while it processes a keystroke — and it does not re-clamp its scroll offset when its height later grows — a naive "resize after Update" would let the first wrapped row scroll out of view on the 1→2 transition (the row would only reappear after pressing Up). To avoid this, `Update` pre-grows the textarea to `composerMaxRows` **before** calling `ta.Update`, so its internal viewport is always tall enough and never scrolls an earlier row away; it then reconciles the textarea height to the exact `composerTextHeight` afterward (via `layout()` when the composer height changed, or a direct `SetHeight` when a keystroke did not change the wrapped line count, so the field never stays padded at the cap).

### Image paste

Pasting an image from the system clipboard (`Ctrl+V` / Super+V, and empty text pastes that only contain image data) inserts an atomic placeholder such as `[image #1]`. Multiple images increment the index (`#2`, `#3`, …). Image tokens share the same atomic navigation/delete behavior as text-paste placeholders. On submit, remaining image tokens are sent as multimodal `attachments` (base64 PNG/JPEG/GIF) while the user transcript keeps the `[image #N]` markers.

Both backends must forward these attachments to the model, or the placeholder appears but the image is silently dropped. The platform backend (`platformBackend.RunTurn`) forwards them over the HTTP chat API. Code mode (`localAgentBackend.RunTurn`) converts the raw attachment bytes to base64 and builds the user message with `agent.NewTimestampedUserContentWithAttachments`, which emits the same `InlineData` genai parts the platform path produces — so pasted images reach the LLM in local `astonish code` sessions as well. The conversion happens in `agentAttachmentsFromBackend`.

Clipboard image reads are platform-specific:

- **macOS**: `NSPasteboard` via JXA (`osascript -l JavaScript` + AppKit). Reads `public.png` directly, and re-encodes any other image representation (TIFF, etc.) to PNG via `NSBitmapImageRep`. This replaced the older `the clipboard as «class PNGf»` AppleScript coercion, which silently failed for some images (large, or lacking a `public.png` representation) — the tell-tale symptom was that resizing an image made paste start working.
- **Linux**: Wayland `wl-paste --type image/*` first, then X11 `xclip -t image/*`
- Other platforms: image clipboard read is unavailable (text paste still works)

### `@file` mentions

Typing `@` plus part of a local relative path opens a fuzzy file picker above the composer. Selecting a file inserts `@path/to/file`. On submit, the terminal app reads each mentioned file from the current working directory and appends a bounded `<context from @file mentions>` section to the message sent to the platform, while the transcript keeps showing the user's original text. Absolute paths, directory mentions, workspace escapes, and oversized files are rejected before the turn is sent.

### Model selection

`/model` (alias `/models`) opens a two-step picker overlay:

1. **Provider** — lists configured provider instances from `GET /api/settings/providers/effective`, plus a `(cascade default)` option that clears the session pin.
2. **Model** — lists models for the selected provider via `GET /api/providers/{id}/models`.

↑↓ move, type to filter, Enter selects, Esc goes back/closes. Applying a model calls `PATCH /api/studio/sessions/{id}/model` when a session exists, or stores a pending pin applied on the first chat turn (via `provider`/`model` on the Studio chat request) when the session has not been created yet. The footer updates to the effective provider/model after the pin is applied.

**Session- and mode-scoped models.** A model choice belongs to the current session and the current mode only; `/model` never writes `general.default_provider`/`default_model` (only Settings and `astonish setup` change the default). Each session keeps one model per mode (`normal`, `plan`, `factory`, `backend.ModelMode`). A new session snapshots the current default as its Normal model, so later default changes never move it. A mode without its own model uses the session's Normal model. Backends that implement `backend.ModeModelBackend` get `SetModelMode` on every Shift+Tab / `/plan` toggle, so the header shows that mode's model, and `RunTurn` switches to the turn's mode model before it runs (`TurnOptions.ModelMode`; continuations such as approval replies carry no mode and keep the active one, an approved plan execution runs on Normal). When a swap happens the turn first emits `model_changed` so the header follows. If the stored model cannot be built (its provider was removed or lost its credential), the backend falls back to the session's Normal model and then the default with a system notice; a new pick replaces the broken pin without rebuilding it first. In code mode the pins live in the local session index (`SessionMeta.ModelPins`) and are restored on resume; in platform mode they are the server's per-mode session pins (`PATCH .../model` with `mode`, `GET .../model-status?mode=`).

Starting a new chat (`/new`, `ctrl+n`, or deleting the active session) clears any session/pending pin display and reloads cascade defaults into the footer. Resuming a session always reloads that session's model-status so switching between pinned and default sessions keeps the footer accurate.

### Plan mode

`/plan` or `shift+tab` toggles a terminal-only plan mode, matching the convention used by coding-agent CLIs. Mode changes are UI state only: they do not append system messages to the transcript. The current mode is embedded in the composer bottom border (`Normal` on a softened gray border, `Plan` on a warm-accent border). While enabled, each normal user turn carries **both** a hidden per-turn `systemContext` (instructing the agent to produce a concise plan) **and** a `planMode` flag that enables a **hard runtime gate**. The gate is enforced server-side in `pkg/agent/chat_agent_run.go` as a `BeforeToolCallback`: when plan mode is active, `delegate_tasks` and any tool not in `agent.SafeTools` (the read-only allow-list) are refused before execution and the model receives a `blocked_plan_mode` result (via `agent.PlanModeBlockedMessage`) reminding it that it is in Plan mode. Read-only tools (`read_file`, `grep_search`, `find_files`, `file_tree`, `memory_search`, …) still run so the agent can investigate to build an accurate plan. This means plan mode is a guarantee, not a suggestion — a model that ignores the prose still cannot write files, run commands, or spawn sub-agents. The flag threads through `backend.TurnOptions.PlanMode` → `client.ChatRequest.PlanMode` / `agent.PromptOverrides.PlanMode` for both code mode and platform chat (and the Studio SPA via `connectChat({ planMode })`). Approval responses deliberately do **not** inherit the plan-mode `systemContext` because they are part of an already-running approval protocol. Starting or resuming a session clears the toggle so mode does not leak across conversations. Future modes can reuse the same composer-border affordance (for example deep research, report, or build-oriented modes).

**Plan persistence and approved execution.** Initial `announce_plan` remains Plan-mode only, not available for replacing an active execution plan in Normal/Ask. Code mode persists its definition, statuses, evidence and identity in `<sessions-dir>/<app>/<userID>/<sessionID>.PLAN.md`. `PlanRuntime` commits snapshots through atomic sidecar replacement; failed persistence does not publish a new authority. `RenderPlanMarkdown` / `ParsePlanMarkdown` retain the document for restore and compaction. Each phase requires implementation details, files, outcome, verify and verify_kind; running surfaces need behavior verification, not just build/test/lint.

`submitPlanApproval` starts Normal execution with `ApprovedPlanExecution`; subsequent approved Normal turns restore and inline the same plan. `update_plan` keeps its `{step, status}` interface (optional `action: "status"`) and accepts `{action: "revise", revision: {...}}` in Normal and Plan/Graph-Plan modes. Normal-mode revisions apply immediately and stay quiet, preserving unaffected progress and invalidating affected evidence. In Plan mode, a changed definition clears execution approval in the same durable commit, keeps its plan identity, and is presented again at the current conversation position with the normal four Code approval variants (safe/full access for each cadence), Request changes and Decline. The launcher ends that turn at presentation, just like an initial announcement. Request changes restores the planning composer; no-op/error/stale revisions do not reopen approval. Replayed snapshots do not duplicate the card or steal scroll. Ask revisions remain blocked. See [plan revision](code-agent-investigation.md#normal-mode-plan-revision) for schema, validation and conflict rules.

Sub-agent finish leaves work requiring verification; `CompleteAll` does not bulk-complete phases. `update_plan(complete)` must record current passing evidence. `announce_completion` requires every phase complete with that evidence, no active verification/delegates, and initial execution approval; it records Results without new commands. Legacy status remains readable but absent status defaults to pending, and tool calls/prose/turn completion never imply acceptance. Session deletion removes the code-mode sidecar. Platform chat uses session snapshot state instead of this local file.

### Graph-Optimized Plan mode (code mode only)

`shift+tab` cycles through three modes: **Normal → Plan → Ask → Normal** (Plan mode: composer border amber, label `Plan`; Ask mode: composer border green, label `Ask`). Plan mode is a **no-changes** mode — `write_file` / `edit_file` / `shell_command` are blocked in every phase — and it enforces a fixed **"plan-for-the-plan"** flow driven by [codegraph](https://github.com/colbymchenry/codegraph), an external knowledge-graph tool exposed over MCP as the read-only `codegraph_explore` query tool. Codegraph pre-computes symbols, call edges, dependencies and blast-radius, so most structural questions resolve in 1–4 calls instead of many broad `grep_search` / `find_files` passes — faster, cheaper, more complete plans. Ask mode is a **research-only** mode — all mutating tools are disabled and the agent answers questions using read-only tools only.

**Phased gate.** A per-session phase state machine (`pkg/agent/graph_plan_state.go`, `GraphPlanState`) tracks the current phase; the phase determines the runtime allow-list. The model advances phases via three always-allowed **transition tools** (`gplan_reads`, `gplan_gaps`, `gplan_finalize`) that only mutate phase state. Enforcement is a `BeforeToolCallback` in `pkg/agent/chat_agent_run.go` (the same mechanism as the Plan-mode gate), so the model *physically cannot* call `grep_search` in the Graph phase. Blocked tools return a `blocked_graph_plan` **result** (not an error), with phase-aware guidance (`GraphPlanBlockedMessage`) so the model self-corrects and advances phases legitimately.

Phase → additive allow-list (`GraphPlanPhaseTools`, single source of truth; the three `gplan_*` tools and `update_plan` are always allowed; `announce_plan` is PLAN-phase only):

| Phase   | Adds |
|---------|------|
| `graph` | `codegraph_explore` |
| `read`  | + `read_file`, `read_pdf`, `filter_json` |
| `gap`   | + `grep_search`, `find_files`, `file_tree`, `repo_map`, `code_definition`, `code_references`, `web_fetch`, `memory_search`, `memory_get`, `skill_lookup`, `delegate_tasks` (read-only `tools` filters) |
| `plan`  | + `announce_plan` |

`gplan_reads(read_list)` advances `graph → read`; `gplan_gaps(gaps)` advances `read → gap` (an **empty** list is a legitimate skip straight to `plan`, and a `graph → gap` skip is allowed when codegraph has no coverage); `gplan_finalize` advances to `plan`. `graphPlan` and `planMode` are **mutually exclusive** — when `graphPlan` is set the phased gate replaces the plan-mode gate and the code-mode folder/tool authorization gates are skipped (the mode is read-only by construction). `codegraph_explore` and the three transition tools are in `agent.SafeTools` so they auto-approve; **no mutating tool is ever allowed in any phase**.

**Codegraph as a native standard MCP server.** Codegraph is registered in `pkg/config/standard_servers.go` — the same registry that ships Tavily / Brave / Firecrawl — as a **keyless** (`EnvVars: []`), non-web entry (new `"codeintel"` category) with command `codegraph serve --mcp` and `FixedEnv{CODEGRAPH_MCP_TOOLS: "explore"}` so only the read-only `codegraph_explore` tool is exposed. Because it is keyless + non-web, `mergeStandardServersWithConfig` always injects it, `filterInactiveStandardWebServers` never strips it, and `SaveMCPConfig`'s standard-ID stripping keeps it out of `mcp_config.json` — so it appears in code mode's main-thread MCP injection with **zero user config**.

**Bootstrap + fallback.** `launcher.EnsureCodegraph` (`pkg/launcher/codegraph_bootstrap.go`) runs before each Graph-Plan turn: `exec.LookPath("codegraph")` (installed only on explicit consent via `ASTONISH_CODEGRAPH_AUTO_INSTALL=1`, since a non-interactive turn can't round-trip a prompt), then `codegraph init` if `<workingDir>/.codegraph/` is absent. If the user declines or bootstrap fails, the turn **downgrades to free-form Plan mode** with a one-shot notice, so the user still gets a plan. Flag plumbing mirrors Plan mode: `backend.TurnOptions.GraphPlanMode` → `agent.PromptOverrides.GraphPlanMode`; `tui_code.go` runs the bootstrap, resets `GraphPlanState`, and wires `SetGraphPlanAdvanceCallback` to the active session's state. See `docs/plan-mode-enforcement-summary.md` → "Graph-Optimized Plan mode".

### Plan presentation (code TUI)

When the agent finalizes via `announce_plan`, the terminal renders one `ItemPlan` owning both document and initial approval controls, not a detached approval footer. Versioned `plan_snapshot` payloads map to `KindPlanSnapshot` through the shared `mapSSEToEvents` path for local code and remote chat. The transcript updates the matching `plan_id` only for a newer sequence; definition revision alone is insufficient to order runtime updates. The legacy atomic `plan` / `KindPlan` payload remains readable for older sessions.

The card (`pkg/tui/plan.go`) is a structured parse of PLAN.md via `agent.ParsePlanDocument`, not a generic markdown bubble. Layout: theme-accent frame (Code uses cool-blue `PlanBorder`/`PlanHeader`; platform stays steel-blue 75, while the Code Plan-mode composer uses the warning role) with numbered phases, status glyphs (`[○]`/`[●]`/`[✓]`/`[✗]`), `+`/`~`/`−` file kinds, a label-free overview whose `##` headings render as full-width bars (title, rule, blank, body), WHAT NOT TO CHANGE / VERIFY bands, and a `k/n ready|running|done` footer. Chat markdown leaves heading bars off (`HeadingBar` is plan-card only). While pending, the selectable approval controls are rendered inside this same frame. After a decision, the document remains and the controls are replaced in place by `Approved`, `Changes requested`, or `Declined`. Unparseable documents use the same lifecycle section in the markdown fallback, so the plan never goes blank.

Approval actions live in `handlePlanApprovalKey` (called from `handleApprovalKey` before generic y/n/esc, the same way network denials are). Local **Code** initial approval has six choices, in this order:

- **Approve and run** (default, `1`/`y`): continue through verified phases using current approvals.
- **Approve and run with full access** (`2`): the same cadence without tool/folder consent prompts for this plan.
- **Approve and review each phase** (`3`): pause after each verified phase using current approvals.
- **Approve and review with full access** (`4`): the same review cadence without tool/folder consent prompts for this plan.
- **Request changes** (`5`/`r`): stay in Plan mode; the composer placeholder becomes "Describe the changes to the plan…".
- **Decline** (`6`/`n`/`Esc`): return to Normal.

Up/Down wrap through the choices; Enter submits the highlighted choice, and clicking an option label submits that same choice. `planApprovalOptions` is the ordered source for rendering, keys and hit testing. Pending plan-card cache keys include the cursor and option list so a keyboard selection repaints immediately, including restored snapshot cards. Each option occupies one line with an aligned shortcut column; one selected-choice explanation below the list updates on navigation and wraps in narrow frames. Navigation never grants access or launches execution; saving blocks duplicate submissions and shows “Saving approval…”. Errors preserve the pending choice and draft for retry, while a changed plan identity/revision resets to safe run and stale asynchronous replies cannot consume the newer approval. Narrow frames truncate labels rather than wrapping them; keyboard and mouse selection remain available. Remote/platform chat retains its original three choices and shortcuts (`y`/`1` implement, `r`/`2` request changes, `n`/`Esc`/`3` decline); shared event option labels are unchanged. Do not route plan keys through `pickYes`/`pickNo`.

Code approval sends trusted `TurnOptions.CodePlanExecutionMode` only with the initial approved-execution turn; it is not inferred from user text or carried into ordinary turns. The runtime persists the cadence in the plan document. Decision state deltas reconstruct initial approval status on restore: a session closed while waiting resumes with the same in-card controls, while a settled session resumes with its permanent status and no prompt. `TestCodePlanApprovalPTYAcceptance` drives the real Code CLI at 72×26 with a local scripted model endpoint, checks arrow repaint/wrap and Enter dispatch for both modes, then reopens the FileStore and resumes the CLI to check durable cadence and absence of repeat approval.

### Direct revisions (Normal mode)

Every valid Normal-mode definition revision updates the matching plan card in place, including goal, outcome, files and document changes. There is no separate revision review screen, modal, keyboard decision handler or approve/reject/request-changes action. The composer stays in ordinary chat; snapshots must not steal focus or force transcript scroll to the plan. With no plan there is no revision UI. `requires_approval` is deprecated and ignored, even when true.

Local code and remote chat share `KindPlanSnapshot` projection for live updates, reconnect and restore. A newer committed snapshot updates one card with the same identity; errors preserve its prior accepted definition and appear as ordinary tool failures rather than a retryable decision prompt. Legacy persisted pending proposals are retired without applying obsolete candidates or blocking the next ordinary turn. Plan/Graph-Plan/Ask still cannot revise plans. Initial Plan-mode approval keys and execution consent, tool/folder authorization, stale/busy checks and current-evidence completion requirements remain unchanged. These are implementation contracts; actual PTY/browser harness output, not rendering unit tests, establishes live acceptance.

### Reconnect behavior

If the Studio SSE connection returns a read error after a session id is known, the platform backend checks `GET /api/studio/sessions/{id}/status`. If the server still has an active runner, the TUI reconnects to `GET /api/studio/sessions/{id}/stream` and continues mapping SSE events into the same transcript. A completed stream (`io.EOF`) remains the normal end-of-turn path.

## CLI behavior

| Invocation | Behavior |
|------------|----------|
| `astonish login <url>` | Authenticate to platform |
| `astonish` | Local Code TUI when stdin/stdout are TTYs, regardless of login; default blue-gray theme |
| `astonish chat` | TUI against platform |
| `astonish chat --resume ID` | Resume session |
| `astonish chat model provider:model` | Pin model via platform API |
| `astonish bots` | Lists your Bots with their team line, e.g. `Lead · Researcher working 3m · 2 open · 1 waiting for you` (`tui.BotTeamStatusLine`); remote only |
| `astonish bots team NAME` | The Bot's board (items, status, owner) |
| `astonish bots chat NAME [message]` | Sends a message to the Bot's Lead (an ordinary `/api/studio/chat` turn with app `astonish_bot` on the Bot session) and prints the reply; without a message reads lines from stdin |
| `astonish code` | Local in-process coding TUI (no login, sandbox forced off, host CWD) |
| `astonish code --theme blue-gray` | Explicit launch-only Code palette; default is blue-gray, unsupported names fail; no persisted preference |
| `astonish code -m provider:model` | Local TUI with a pinned provider/model |
| `astonish code -C DIR` / `--dir DIR` | Local TUI operating in DIR |
| `astonish code --auto-approve` / `--yolo` | Local TUI, bypass tool & folder authorization gates |
| `astonish code --resume ID` | Resume a code-mode session (within a run) |
| Without login | Error: run `astonish login` for `chat`; `code` and bare TTY `astonish` work regardless |
| Bare `astonish` with piped stdin or redirected stdout | Prints normal usage plus a hint that interactive chat requires a TTY |

## Invariants

1. TUI does not reimplement agent logic — the platform runs the agent for `chat`; `code` runs the *same* wired `ChatAgent` in-process (it does not fork a second agent implementation).
2. Two — and only two — CLI chat surfaces: platform-backed `chat` and in-process `code`. No third backend, and no code-mode-only event mapper (both share `mapSSEToEvents`).
3. Code mode always forces the sandbox off and runs tools on the host CWD; do not reintroduce sandbox wrapping in `RunCodeTUI`.
4. Code mode is file-only: provider config is read/written in `~/.config/astonish/config.yaml`, never a database. Provider management is part of the `/models` overlay, gated behind the optional `backend.ProviderAdminBackend` so platform chat never exposes it.
5. Code-mode sessions persist to `<sessionsDir>/code/`, scoped per working directory (`codeUserIDForDir` → session `userID`) and isolated from Studio sessions (`astonish_code` app name + `code/` subdir). Startup never auto-resumes; `/sessions` (backed by `ListSessions`/`ResumeSession`) is the only way to load a prior session.
6. `/rollback` is code-mode-only, gated behind the optional `backend.RollbackBackend`. File revert uses snapshot-on-write (`session.CheckpointStore`); chat revert uses `FileStore.TruncateEvents` (the sanctioned transcript-rewrite exception). Both key off event position so they stay in sync. Do not widen rollback to the platform backend or wire capture into the generic tools — capture lives in the code-mode driver.
7. Report three-signal gate remains a Studio SPA concern.
8. `cmd/astonish` stays thin — no bubbletea models there.
9. Single binary.

## Related docs

- `docs/architecture/remote-cli-client.md` — login, tokens, remote command routing
- `docs/architecture/chat-rendering-pipeline.md` — Studio SPA pipeline (UX reference)
- `docs/website/docs/cli/code.md` — user-facing Astonish Code documentation (VitePress)
- `pkg/tui/AGENTS.md`

### Delegation identity and detail

Local progress and remote `subtask_progress` frames pass through the same launcher
mapper. Transcript rows retain batch/task/child-session IDs, attempt and activity
call IDs/sequences. Identified retries create separate attempt rows; name-only
legacy events are accepted only when unambiguous. History entries carry the same
event envelope, including through resume and rollback, without importing the agent
runtime into `pkg/tui`.

The existing clickable activity overlay supports the optional
`backend.DelegationDetailBackend` capability: missing activity can be loaded with a
loading state, error plus `r` Retry, and request-identity stale-response protection.
Escape returns to chat without quitting. Backends without the capability retain the
live activity/empty view; detail transport implementations must authorize child
membership under the current parent session.
