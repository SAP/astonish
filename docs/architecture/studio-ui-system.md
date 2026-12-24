# Studio UI System

## Bot floating title and files-only workspace

`BotFilesWorkspaceShell` is shared by the Bot conversation and the dev-only
`src/test/fixtures/bot-files-workspace.html` fixture. Its centered 40px title pill
sits in a 56px top region; opening it adds a 320px independently scrolling right
pane at desktop widths (768px+), without a scrim. Smaller workspaces use a
workspace-contained modal sheet, inert conversation and contained keyboard focus.
Preview replaces the list; Escape anywhere in the workspace returns to Files before
closing and restoring title focus (after removing mobile inert state). Closing or
changing Bot/team/Home clears selection. Loading is not
empty, errors mark last-known rows non-actionable, and unavailable/deleted state
never exposes stale previews. Semantic tokens preserve light/dark and brand packs.

This entry point intentionally no longer mounts the mixed Details modal, settings,
personality files or activity management, and does not eagerly fetch version,
runs or goals. Run hashes still resolve to their Bot Home conversation, initially
with Files closed. Conversation questions, approvals, sends, ownership and progress
continuation retain their existing contracts. Exported work-detail projections
remain available for other consumers. The library accepts typed ready-artifact
entries from the paged committed artifact registry across runs. Opening reconstructs
the list from the scoped API, closing only aborts pending reads, and committed ready,
review/reconnect refreshes reload an open library. Stable IDs keep revisions independently
selectable; path labels disambiguate duplicate basenames and Back restores list position.
Chat and library use `BotArtifactView` for the same immutable ID/hash and native
download tickets. Raster previews use authenticated Blob URLs, aborted/revoked on
replacement, unmount or scoped workspace invalidation. Review failure does not remove
availability; HTTP authorization/deletion failures disable stale file actions.
It is not a filesystem browser and contains no hidden-file toggle or breadcrumbs.

Live headful acceptance (installed Chrome only, no browser downloads): the runner
keeps its inspected headed tab focused via CDP so Escape/Tab reach the DOM across
fixture navigations. Artifact mode first generates the fixture from the exact scoped
Go API contract test; it compares Chat/library/restored image SHA-256 before final
Employee text is released, and checks both native download-ticket destinations.

```sh
node tests/scenarios/bot-files-ui.mjs --fixture --start-vite --port 5178 --artifact-events --restore --viewports 1440x900,390x844 --themes dark,light
```


## Bot Chat interaction contract — 2026-11-07

A simple title creates and starts one durable Chat turn without an activation panel. Queued/running persisted run state drives the existing thinking indicator, including before tokens and after reload; connectivity never signals completion. Waiting `ask_user` replaces thinking with shared Chat question cards (yes/no, selected option IDs and supported custom text), never prose-derived controls. No is input, not permission denial. Empty Home is idle unless queued state exists; terminal state clears thinking; failed submissions retain retryable answers and read-only views cannot submit. Retries reconcile canonical events rather than duplicating titles/questions. Terminal clients consume the same durable run/question contract. Legacy control-only turns and ordinary Chat remain compatible; schedules retain separate consent. Fresh real-provider title-first acceptance remains pending, independent of historical control-conversation receipts.

## Bot action approval presentation

Saved action approvals in `BotReviewCard` use `BotActionDescription` in both the
Home transcript and recovery inbox. The default view names the action in plain
language (for example, “Load skill verify-live-with-drill” or “Resize browser to
1440 × 900”) and shows labelled saved parameters, not a JSON block. Generic tools
use a readable tool name; missing or malformed parameters are stated neutrally.
An unknown effect is not presented as a danger classification. Parameters are
bounded to eight rows and 240 characters per label/value, with full public values
available in a collapsed, keyboard-accessible **Technical details** disclosure.
The same public-field/redaction projection supplies both views, including encoded
arguments; private checkpoints and credential fields never become display data.
Friendly text never substitutes for the server's saved descriptor or digest.
Pending, approved, consumed, expired and read-only decisions retain their existing
controls and receipts. Typed questions and durable answers retain the shared Chat
question presentation, without action-approval chrome.

For isolated browser verification without changing a Bot or restarting a daemon:

```sh
cd web
npm run dev -- --host 127.0.0.1 --port 5178 --strictPort
```

Open `http://127.0.0.1:5178/src/test/fixtures/bot-approval-review.html`. Verify the
skill and resize descriptions, all technical disclosures initially collapsed,
all decision buttons disabled, and expansion reveals the exact public tool and
arguments while `SECRET_FIXTURE` is absent. This is a dev-only source fixture,
not a shipped route or backend approval test. Terminal approval rendering also
consumes saved actions; its parity formatter belongs to `pkg/tui/bots.go`.

## Shared Chat and Bot sidebar

The sidebar owns one expanded/collapsed state. Its top Bots header contains
creation and collapse controls; Chats retains fleet and conversation creation.
Both headings, icon actions, row typography, relative dates and delete affordances
use `chat/sidebarPresentation.ts`. Bot and Chat rows are single-line 36px rows
(`--app-row-height`) that show only the title; the message count and relative time live
in the row tooltip; the delete control appears on hover/focus. In the transcript only the
user's message sits in a bubble (`.chat-bubble-user`); assistant replies
(`.chat-bubble-agent`) render directly on the page with no background, border or padding. The collapsed rail contains only the
expand control; Bot items, creation actions, scope tabs and loading/error controls
are not mounted there.

Bot list responses optionally include `message_count` and `home_updated_at` from
the exact scope-owned Bot Home session. Linkage, owner, purpose and retention are
validated before exposing metadata, with no personal/team fallback. For Bot Homes,
scoped metadata counts indexed event rows without opening private payloads, since
older transcript writers did not maintain their counters. Counts describe stored
Home events, not only visible speech bubbles. Unavailable metadata is omitted;
the UI falls back to the Bot update date and never fabricates a zero count.
Execution, SSE and report-rendering semantics remain unchanged.

## Overview

Astonish Studio uses a source-owned UI system built on `shadcn/ui`, Tailwind CSS v4, and product CSS tokens. This document owns:

- Dual-axis theming (light/dark **mode** × **brand pack**)
- Shared primitives vs custom product surfaces
- Token usage rules so chrome and CTAs follow the active pack

**Read this before** changing Studio colors, shared controls, shell chrome, settings surfaces, or theme preference plumbing under `web/`.

Related docs:

- `web/src/themes/README.md` — how to add a brand pack / App Canvas tokens (cookbook)
- `docs/architecture/generative-ui.md` — Apps iframe runtime (not shell chrome)
- `docs/architecture/chat-rendering-pipeline.md` — Chat SSE / report gates (structure, not colors)

## Non-negotiable invariants

1. **Dual axis only.** Mode is `html.dark` (or absence). Brand pack is `html[data-theme="…"]`. Never collapse mode + pack into one enum or one storage key.
2. **Product default brand pack is `neutral`** (monochrome, ChatGPT-style light/dark). Code: `DEFAULT_BRAND_THEME` in `web/src/themes/brandTheme.ts` and `defaultBrandTheme` in `pkg/api/brand_theme.go`.
3. **Preference cascade:** user `brand_theme` → platform `default_brand_theme` → `neutral`. Empty user preference means inherit platform (then product default).
4. **Prefer tokens, not hex.** Semantic Tailwind (`bg-primary`, `text-muted-foreground`, `border-border`) and product CSS vars (`var(--brand)`, `var(--brand-strong)`, `var(--brand-muted)`, `var(--node-*)`) for chrome, CTAs, focus rings, and flow accents.
5. **Do not hard-code brand colors** in product UI. Forbidden for brand chrome / primary actions: legacy purple hex (`#a855f7`, `#7c3aed`, `#805AD5`, `#6B46C1`, `#c084fc`, …), Tailwind `purple-*`, and purple→blue CTA gradients. **Allowed fixed colors:** semantic status (error red, success green, warning amber) and multi-agent *identity* palettes when they distinguish roles, not brand the app shell.
6. **Do not rebuild components per pack.** A new pack is another CSS variable dictionary (`html[data-theme="x"]` + `.dark`) with the same names as `REQUIRED_THEME_TOKENS`.
7. **Do not change Studio Chat SSE handling or the three-signal report gate** as part of visual refresh work. See `chat-rendering-pipeline.md`.
8. **Do not replace React Flow node/edge/canvas behavior** with generic widgets. Tokenize and restyle only.
9. **Server and client allowlists must stay in sync** when shipping a pack: `web/src/themes/brandTheme.ts` ↔ `pkg/api/brand_theme.go`.
10. **Shared logo** uses `AstonishLogo` (brand-token fill/mask). Do not reintroduce hard-coded purple wordmarks in header, home, or chat.

## Layers

1. **Design system**
   - Local shadcn primitives: `web/src/components/ui/*`
   - `cn()` helper: `web/src/lib/utils.ts`
   - Tokens: `web/src/index.css` (pack dictionaries + `@theme inline`)
   - Import alias: `@/*` → `web/src`

2. **Product-specialized**
   - Domain components stay custom React
   - They **consume the same tokens**; they are not rewritten as generic shadcn widgets

## Agent UI kit (web/src/agents)

Domain-neutral components for agent-team workspaces (one lead agent plus pack roles). Code Cloud (Factory runs, lead "Orchestrator") and Bots (lead "Employee") share them. The kit never imports a product API: each product maps its view into `types.ts` (Code: `web/src/code/agentView.ts` `fromCodeProcess`).

| File | Role |
|------|------|
| `types.ts` | `AgentRunView`, `AgentRoleView`, `AgentItemView`, `AgentHandoffView`, pack roles/kinds; typed constants `AgentRunStatus`, `AgentItemGroup`; pure `groupItems(run)` |
| `AgentTabs.tsx` | Lead tab (`LEAD_TAB`) + role tabs; disabled "Not involved yet", pulsing dot while running, ArrowLeft/ArrowRight between enabled tabs |
| `ActivityBoard.tsx` / `ActivityItemRow.tsx` | Items grouped In progress / Waiting on you / Blocked / Open / Done / collapsed Cancelled; restarted, redirected-by-lead and stopping badges; "Recovered after a server restart" for 10 minutes; "Interrupted: reason" with an action slot; loading skeleton, error + Retry, `emptyState` slot |
| `TeamStrip.tsx` | Roles with status, working line, turns, tokens, Open |
| `RunStatusBar.tsx` | "Waiting for your reply to the {lead}" and last refusal |
| `AgentWorkspaceLayout.tsx` | Header, tabs, transcript, composer, resizable right panel (`panelTabs`, min 320 / default 420, width in localStorage under `panelWidthKey`, panes stay mounted) |
| `useAgentChat.ts` | Event reducer, history → messages, live attach (2 s poll), stream generations, read-only; parameterized by `appName` and mode hooks. `useCodeChat` is a thin Code wrapper |

## shadcn/ui usage

Use shadcn primitives for standard application UI:

- Buttons and icon buttons
- Inputs, textareas, selects, switches, checkboxes, radio groups, labels
- Dialogs, confirmation modals, sheets, popovers, dropdown menus, tooltips
- Cards, panels, badges, alerts, separators, skeletons
- Tabs, tables, empty states, loading states, error states

Files under `web/src/components/ui/*` are **source-owned**. Edit them intentionally for product-wide behavior or style. Do not treat them as opaque vendored code. Do not let shadcn CLI overwrite `web/src/index.css` without manual review.

## Custom surfaces

Tokenize rather than blindly rewrite with shadcn:

| Surface | Primary paths |
|---------|----------------|
| Flow builder / React Flow | `FlowCanvas.tsx`, `nodes/*`, `edges/*`, node/edge editors, flow preview |
| Studio Chat | `StudioChat.tsx`, `chat/*` (SSE, tool grouping, harness) |
| Embedded viewers / media | `chat/EmbeddedFileViewer.tsx`, FilePanel |
| Team container terminal | `TeamContainerTerminal.tsx` |
| Browser handoff / view | browser components |
| App preview iframe | `AppPreview`, `sandbox-runtime.ts` |
| Markdown / Mermaid | chat renderers |

Use shadcn only for standard subpanels, forms, menus, or dialogs **inside** these surfaces.

## Theme tokens

`web/src/index.css` defines shadcn-compatible tokens and Astonish product tokens. Pack selectors:

```css
html[data-theme="classic"] { /* light tokens */ }
html[data-theme="classic"].dark { /* dark tokens */ }
```

`--primary` is aliased to `--brand` so `bg-primary` / `text-primary` follow the pack.
In Neutral, `--brand` is the foreground color (near-white in dark, near-black in light),
so **text on a primary fill must always use `text-primary-foreground`** — never `text-white`.

### Layout scale (all packs)

Defined once in `:root`; packs change colors, not sizes.

| Token | Value | Used by |
|-------|-------|---------|
| `--app-header-height` | 48px | `TopBar` |
| `--app-sidebar-width` | 260px | Chat, Bot and Flows sidebars |
| `--app-row-height` | 36px | `sidebarRowClass` |
| `--text-ui` / `--text-ui-sm` / `--text-ui-xs` | 14 / 13 / 12px | body + controls |
| `--text-chat` / `--leading-chat` | 15px / 1.6 | `.markdown-body`, composer |
| `--code-background` / `--code-inline-background` | per pack/mode | markdown code |
| `--header-background` | `var(--shell-background)` | every chrome/header bar: TopBar, harness panel, App/report/file/slides viewer toolbars, Apps/Slides views, Code sandbox panel |

### CTA tokens

`.send-gradient` (send button, login, flow run) reads `--cta-background`, `--cta-foreground`
and `--cta-shadow`. Colorful packs get a brand→accent2 gradient with white text; Neutral gets
a flat primary fill with `--primary-foreground`. Do not add `text-white` next to
`send-gradient` or `bg-primary`. Neutral also flattens `.hero-card-nova`, `.text-gradient-nova`
and `.tile-gradient`.

### shadcn semantic (Tailwind via `@theme inline`)

`--background`, `--foreground`, `--card`, `--popover`, `--primary`, `--secondary`, `--muted`, `--accent`, `--destructive`, `--border`, `--input`, `--ring`, `--radius`, and matching `*-foreground` tokens.

Prefer classes: `bg-background`, `text-foreground`, `bg-card`, `border-border`, `bg-primary`, `text-muted-foreground`.

### Product tokens

- Brand: `--brand`, `--brand-strong`, `--brand-muted`, `--brand-foreground`, `--accent2`, `--accent3`, `--accent-glow`
- Shell: `--shell-background`, `--panel-background`, `--panel-border`, `--work-background`, `--work-sidebar`, `--bg-grad`
- Chat: `--chat-user-background`, `--chat-agent-background`, `--chat-thinking-background`, `--tool-background`
- Flow nodes: `--node-input`, `--node-llm`, `--node-tool`, `--node-output`, `--node-start`, `--node-end`
- Status: `--success`, `--warning`, `--danger`, `--info`
- Elevation: `--shadow-soft`, `--shadow-elevated`

### Compatibility tokens

`--bg-primary`, `--text-primary`, `--border-color`, etc. remain for legacy surfaces. Prefer semantic / product tokens for new code.

Full checklist when adding a pack: `REQUIRED_THEME_TOKENS` in `web/src/themes/brandTheme.ts`.

## Brand packs

| Pack | Tone | Notes |
|------|------|--------|
| **neutral** | clean · monochrome | One flat background for sidebar, header and body (`#0f0f11` dark / `#fcfcfc` light), Inter, primary = text color; the only accent is the user chat bubble (`#181a33` dark / `#ede5fc` light); **product default** |
| **classic** | classic · indigo | Pre-rebrand slate navy + indigo |
| **aster** | bold · purple | Bold violet |
| **nova** | bold · playful | Hot pink / amber / lilac |
| **sage** | calm · fresh | Soft sage / teal |
| **ember** | calm · warm | Dusty clay / sand |

Reserved (not shipped): **amethyst**. UI combobox order: Neutral, Classic, Aster, Nova, Sage, Ember (`BRAND_THEME_SELECT_ORDER`).

Settings:

| Layer | Where | Purpose |
|-------|--------|---------|
| Platform default | Platform → General → Default theme | Login + fallback when user has no preference |
| User preference | Personal → General → Theme | Per-user override (`""` = inherit) |
| Product fallback | code | `neutral` |

### Upgrade behavior

Instances and users that never saved a pack resolve through the cascade to the product
default, so upgrading moves them from Classic to **Neutral** (intended: Neutral is the new
default). Saved user or platform choices are kept. A platform admin can pin the previous look
instance-wide with Platform → General → Default theme → Classic. Patching the platform default
with an empty value stores the product default (`neutral`) explicitly.

### Preference + API

| Endpoint / API | Role |
|----------------|------|
| `GET /api/brand-theme` | Auth-exempt; platform (or product) default for pre-auth paint |
| Personal settings `brand_theme` | User preference; empty inherits |
| Platform settings `default_brand_theme` | Instance default |
| `useTheme()` / `refreshBrandTheme()` | Client mode + pack; re-resolves after auth |

Resolution: `resolveBrandTheme(user, platform)` on both client (`brandTheme.ts`) and server (`pkg/api/brand_theme.go`).

### Adding a pack

Follow `web/src/themes/README.md`. Minimum:

1. Light + dark CSS blocks in `index.css` with **all** `REQUIRED_THEME_TOKENS`
2. `BRAND_THEME_META.<id>.shipped = true` and select-order entry if needed
3. Server allowlist in `pkg/api/brand_theme.go`
4. App Canvas light + dark entries in `appCanvas.ts` (`APP_CANVAS_BY_BRAND[pack].light` / `.dark`), including `onBrand`
5. `--cta-*` tokens (inherited from the colorful-pack default unless the pack overrides them)

## App Canvas (generated apps)

Generated Apps render in a sandboxed iframe and follow Studio **light/dark** and **brand pack** via the same dual axis as the shell. Parent posts `{ type: 'theme', mode, pack, tokens }`; sandbox sets `--color-*` used by `bg-surface`, `text-app`, `bg-brand`, etc.

| Piece | Location |
|-------|----------|
| Token dictionaries (light + dark per pack) | `web/src/themes/appCanvas.ts` |
| Parent → iframe | `buildAppCanvasThemeMessage()` via AppPreview postMessage |
| Sandbox apply | `applyAppCanvas` in `pkg/api/app_preview_sandbox.go` |
| LLM class guidance | `pkg/skills/builtin_content.go` (`bg-surface`, `bg-brand`, `text-danger` / `bg-danger-soft`, …) |

Primary actions in apps use `bg-brand text-on-brand`; `onBrand` (`--color-on-brand`) is the
readable text color on each pack's brand fill (dark text on Neutral's near-white dark-mode
brand). The sandbox remaps legacy `.bg-brand.text-white` to `--color-on-brand` so older apps
stay readable. Sandbox defaults (before the first postMessage) are Neutral dark.

Token-based apps retheme when `html[data-theme]` or `html.dark` changes. Hard-coded `bg-gray-900` apps do not. Runtime isolation: `generative-ui.md`.

## Shared logo

`web/src/components/AstonishLogo.tsx` applies brand gradients/fills via CSS variables over SVG masks. Use it for header, home hero, and chat empty states instead of static purple assets (except raw SVG sources under `web/public/` used as mask bases).

## Settings surface hierarchy

Settings content sits on `--work-background`. Section cards must read as elevated:

| Role | Tokens / classes |
|------|------------------|
| Page | `--work-background` |
| Section card | `bg-card` / `--panel-background` |
| Nested rows / inputs | `bg-background` or `--bg-secondary` |
| Secondary chrome / chips | `--bg-tertiary` |
| Primary actions | `--brand` / `bg-primary` |

Do **not** use near-black sidebar tokens for settings cards. Shared helpers: `web/src/components/settings/settingsApi.ts` (`settingsCardClass`, `settingsInheritedStyle`).

## File map

| Path | Role |
|------|------|
| `web/src/index.css` | Pack dictionaries, global chrome, node/edge CSS |
| `web/src/themes/brandTheme.ts` | Pack IDs, default, resolve, `REQUIRED_THEME_TOKENS` |
| `web/src/themes/appCanvas.ts` | App Canvas packs (light + dark per brand) |
| `web/src/themes/README.md` | Pack authoring cookbook |
| `web/src/hooks/useTheme.ts` | Light/dark + brand React API |
| `web/src/components/ui/*` | shadcn primitives |
| `web/src/lib/utils.ts` | `cn()` |
| `web/src/components/AstonishLogo.tsx` | Themed logo |
| `pkg/api/brand_theme.go` | Server normalize/resolve + public handler |

## Migration posture

Migration is incremental and opportunistic:

1. Foundation (primitives, tokens, dual-axis packs) is in place.
2. Shell, chat chrome, flow nodes, and high-traffic settings use tokens.
3. Remaining work: replace leftover hard-coded brand literals as files are touched; prefer tokens on every new control.
4. Fleet chrome (tabs, badges, setup chips, CTAs) uses brand tokens — not fixed cyan (`#22d3ee` / `bg-cyan-*`). Agent role identity colors in `fleetUtils` may stay multi-hue.

Do not treat visual work as a license to restructure SSE, report gates, or React Flow interaction models.

## Verification

```bash
cd web
npm run typecheck   # if present; else npm run build (runs tsc --noEmit)
npm run lint
npm test
npm run build
```

- Chat visual changes: keep three-signal report gate tests green; see scenario docs.
- Flow visual changes: Flow Canvas tests + manual check of selection, running state, forms, YAML drawer.
- New brand pack: unit tests in `brandTheme.test.ts` / `appCanvas.test.ts` plus allowlist sync.
- Live theme proof (installed headed Chrome, no downloads): renders the real TopBar, SessionSidebar,
  HomePage and controls from `src/test/fixtures/theme-gallery.html` per pack × mode, asserts
  computed styles (flat Neutral background, Inter, 48px header, 260px sidebar, 36px rows,
  36px/8px buttons, 18px bubble, 15px chat text, ≥4.5:1 Neutral button contrast) and writes
  screenshots to `/tmp/astonish-theme-gallery/`:

```sh
node tests/scenarios/studio-theme-ui.mjs --start-vite --port 5179 --themes dark,light --packs neutral,classic,aster,nova,sage,ember
```
