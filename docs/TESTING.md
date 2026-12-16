# Testing Guide

A comprehensive guide to Astonish's test suite — what exists, why it exists, and how to run it.

---

## Persisted Bot intake browser acceptance

Build the SPA with `cd web && npm run build`, then from the repository root run:

```bash
ASTONISH_BOT_BROWSER_ACCEPTANCE=1 go test ./pkg/api \
  -run '^(TestBotWorkspaceBrowserAcceptance|TestBotUnfinishedIntakeHTTPAcceptance)$' \
  -count=1 -timeout=8m
```

Set `ASTONISH_BOT_BROWSER_PATH` if Chromium is not auto-discovered. This opt-in
fails rather than skips when the built SPA or browser is missing. The browser
uses real scoped Bot HTTP handlers and temporary SQLite, with controlled auth
and readiness (no external provider or daemon worker).

The workspace acceptance enters incomplete blank/persona and Chat-promotion
forms, presses Escape, checks the persisted owner/scope/content via HTTP,
reloads, and verifies Resume intake restores exact values. Cancel alone retains
the saved copy; explicit Discard removes it, remains absent after another reload,
and leaves the Bot list unchanged. Browser local storage contains only the
scoped ID/scope pointer. Existing reviewed creation, promotion, exact approval,
source-Chat preservation, and workspace coverage remain in the same sequence.
The companion HTTP acceptance covers cross-owner/scope access, mutation races,
and reopen persistence; these are not claimed as browser account-switch tests.

## Quick Reference

```bash
# Full untagged suite (includes controlled integration, not all infrastructure tags)
make test                         # Full untagged Go + frontend Vitest
make test-unit                    # Compatibility alias, not unit-only
make test-pr                      # Selector self-tests + fast Go + frontend Vitest
make test-controlled              # Complementary controlled integration journeys

# Run specific areas
go test ./pkg/agent/...           # Agent package only
go test ./pkg/api/... -v          # API + integration tests (verbose)
go test ./pkg/tools -run TestFileTree  # Single test
cd web && npx vitest run src/test/scenarios/  # SSE scenario tests only

# Regenerate golden files after intentional prompt changes
go test ./pkg/agent -run TestSystemPromptBuilder_Golden -update

# With race detector (CI)
go test -race ./...

# Frontend with coverage
cd web && npm run test:coverage
```

---

## Untagged execution tiers

Build runs `python3 tests/testtiers/runner.py fast --count 1 --coverage coverage.out --report test-tier-results.json` on pull requests (including `goadk_migration`) and non-main pushes. Main pushes run the full untagged suite in the parallel `full-go-tests` job: `scripts/ci-go-test-shard.sh <shard> -v -timeout=20m -coverprofile=coverage.out -skip <physical Docker roots>` per shard, where `pkg/daemon`, `pkg/api` and `pkg/launcher` are split by top-level test name and `rest` runs every other package (each test runs in exactly one shard; physical Docker journeys are skipped because the runner has no Docker daemon). Plain `go test ./...` and `make test` / `make test-unit` remain full untagged execution.

Fast is the exact complement of `tests/testtiers/manifest.json`, initially 105 package-qualified controlled roots across four packages. Classification follows composed behavior (controlled HTTP + SQLite + worker/model journeys or process restart), not a duration cutoff, all HTTP tests, or broad test-name prefixes. Mixed files, shared helpers, existing assertions and narrow security/codec/guard and isolated-evidence contracts stay intact. Adding or renaming a controlled root requires updating its exact package/test/source/rationale entry; stale discovery and runtime execution of excluded roots fail closed.

```bash
python3 -m unittest discover -s tests/testtiers -p '*_test.py'
python3 tests/testtiers/runner.py controlled --list  # Validate/discover, no execution
python3 tests/testtiers/runner.py controlled --package ./pkg/daemon \
  --run '^TestBotAgentScheduleHTTPAcceptance$' --count 1 --report /tmp/controlled.json
```

`make test-pr` also runs selector self-tests and frontend Vitest. `make test-controlled` runs all complementary controlled journeys; use full `make test` when full untagged coverage is needed. Existing `integration`, `e2e` and `pty` infrastructure tags/targets remain separate and unchanged.

This intentionally reduces pre-merge integration coverage. New integration/E2E scheduling and mandatory pre-merge controlled-integration enforcement are deferred. A green review Build is **not full integration acceptance**. Uploaded `go-test-fast-evidence` contains fast-tier coverage and the selection/execution report only; `go-test-full-evidence-<shard>` artifacts on main contain that shard's untagged coverage and no tier report. Failure uploads can be partial; inspect report success and errors, not just artifact existence. Neither artifact proves real-provider, tagged infrastructure, browser or PTY acceptance. Runtime improvement must be measured; no under-five-minute promise is made.

### Bot lifecycle and learning acceptance boundaries

The selector pins the original 105 `(package, root, source)` identities plus six
existing extensions and six explicit lifecycle/learning/reclamation extensions
(117 roots total). Never derive the pinned fixture set from the live manifest.
New roots require exact package/source/rationale registration in both manifest and
explicit extension fixture; missing/replaced/duplicate/unregistered roots fail
closed. Raw root and descendant run/pass events, with no skips/failures, establish
controlled execution; listing or regex matches do not.

The six additions cover restarted terminal cleanup, causal HTTP corrections,
affected whole-file correction, paged reopened Chat recall, deleted refill cursors
with a started worker, and memory rewrite/rollback reclamation. These use controlled
providers and local SQLite, not real Docker, PostgreSQL, Kubernetes or paid models.

Physical opt-in roots remain separate, not controlled-tier substitutes. Select an
**existing local** `ASTONISH_SANDBOX_IMAGE` and an **absolute existing**
`ASTONISH_BOT_HOME_TEST_LAYERS`, then enable `ASTONISH_TEST_DOCKER=1` (and
`ASTONISH_TEST_TASK_WORKSPACE=1` for Task coverage) for the daemon/launcher Docker
acceptance roots. No image pulls, infrastructure provisioning or paid providers
are authorized. Require immutable container teardown and owned-helper absence,
not a skipped test. When these explicit physical prerequisites are absent, Docker
certification is blocked; controlled tests cannot certify it. Kubernetes fake-client
contracts are not live-cluster proof. Live Kubernetes/PostgreSQL, power-loss and
paid-model adherence require separate evidence. Frontend tests/typecheck/build are
unchanged-surface regression checks, not lifecycle proof.

### Preparation, scheduling and timing evidence

Coverage requests use atomic-coverage-compatible `go test -json -list '^Test' -covermode=atomic` discovery, without a discovery coverage profile. Plain listing stays non-coverage. Listing compiles and initializes binaries but runs no test bodies; names are freshly discovered, never stored in a custom cache inventory. Subsequent coverage execution reuses compatible Go compilation while `--count 1` forwards `-count=1` to disable test-result caching, not build caching.

Execution remains bounded to two concurrent command groups. The ordinary-package group and entstore are submitted first, then API, launcher and daemon; canonical selection and report command ordering are unchanged. This fixed scheduling order does not change selectors, Go package parallelism, test assertions or coverage.

The schema-version-1 report adds `timings` for `go_list_seconds`, `test_list_seconds`, `discovery_seconds`, `selection_seconds`, `execution_seconds`, `coverage_merge_seconds` and `total_seconds`. Legacy `wall_seconds` remains execution plus coverage merging, not end-to-end duration. Each command adds `submission_rank`, `submitted_offset_seconds`, and `timings` containing `start_offset_seconds`, `end_offset_seconds`, `queue_seconds`, `elapsed_seconds`, `first_package_start_offset_seconds` and `preparation_seconds`. Command offsets are relative to execution start; preparation is launch to first Go package-start event, not pure compiler CPU time. Unobserved starts/preparation are null, never invented zeroes. Concurrent command durations must not be summed as wall time. Stage timings are also printed in logs, including partial failure evidence.

Build enables setup-go caching keyed by `go.sum`. The frontend is rebuilt before Go build; Go's content-addressed build cache includes embedded asset contents, so changed `web/dist` invalidates the embedding build without touching `web/embed.go` or globally clearing the cache. This caches modules/compilation, not successful fast-tier test results.

```bash
# Real temporary-module proofs with isolated GOCACHE; opt-in, not a full fast campaign
ASTONISH_TESTTIERS_BEHAVIOR=1 python3 -m unittest discover -s tests/testtiers -p '*_test.py'
```

These subprocess proofs check listing runs no bodies, atomic coverage reuses fixture compilation, `-count=1` reruns bodies, and cached builds embed changed assets. Local timings/cache proofs are not observed Linux GitHub Actions acceleration. Compare discovery, queue/preparation, execution and total times with the saved PR/push baseline (17m43s/13m17s) only with environment/cache differences stated; a fresh pushed CI run is required before claiming CI improvement.

## Test Architecture

The test suite is organized in **four layers**, each catching a different class of bug. The taxonomy below describes **what kind of bug each test catches**; for the orthogonal **build-tag taxonomy** (`unit` / `integration` / `e2e`, run via `make test-unit/integration/e2e`) and for the e2e harness, see [`docs/architecture/testing.md`](architecture/testing.md). When deciding *which* test to add for a new feature or bug, start at the [Choosing the Right Test Type](architecture/testing.md#choosing-the-right-test-type) decision tree.

```
┌─────────────────────────────────────────────────────────────────────┐
│  Layer 4: E2E (Playwright) — future                                 │
│  Real browser + real server + mock LLM. CSS/layout/browser bugs.    │
├─────────────────────────────────────────────────────────────────────┤
│  Layer 3: Prompt Contract Tests (Go)                                │
│  Golden snapshots + structural assertions on system prompt output.  │
│  Catches prompt regressions that break frontend/backend contracts.  │
├─────────────────────────────────────────────────────────────────────┤
│  Layer 2: Backend Integration Tests (Go)                            │
│  Real ChatRunner + mock LLM (no HTTP). SSE event sequences,        │
│  state deltas, tool calls, truncation retry, multi-turn.            │
├─────────────────────────────────────────────────────────────────────┤
│  Layer 1: SSE Scenario Tests (Vitest + React Testing Library)       │
│  Simulated SSE streams from JSON fixtures → real component tree.    │
│  UI regressions, state management, event rendering.                 │
├─────────────────────────────────────────────────────────────────────┤
│  Layer 0: Unit Tests (Go + Vitest)                                  │
│  Individual functions, tools, utilities, API handlers, components.  │
└─────────────────────────────────────────────────────────────────────┘
```

---

## Layer 0: Unit Tests

### Go Unit Tests

**102 test files, ~1,345 test functions, 6 fuzz tests, 7 benchmarks**

These test individual packages in isolation. Each package directory contains `*_test.go` files.

#### Key packages and what they test

| Package | Tests | Focus |
|---------|-------|-------|
| `pkg/agent` | 155+ | Agent execution, prompt building, sub-agents, tool index |
| `pkg/api` | 95+ | HTTP handlers, auth, rate limiting, SSE replay, sandbox proxy |
| `pkg/tools` | 170+ | All 58+ built-in tools (shell, file ops, HTTP, credentials, etc.) |
| `pkg/memory` | 100+ | Vector search, BM25, chunking, MEMORY.md, SELF.md |
| `pkg/credentials` | 92+ | Encrypt/decrypt, secret scanning, redaction, credential store |
| `pkg/fleet` | 76 | Fleet YAML parsing, validation, agent roles |
| `pkg/session` | 73 | Session CRUD, compaction, transcript, thread indexing |
| `pkg/drill` | 86 | Test runner, assertions, artifacts, reports |
| `pkg/provider` | 80+ | Provider protocol tests (Anthropic, OpenAI, Vertex, Bedrock, SAP) |
| `pkg/config` | 32 | YAML loading, config merging, fuzz testing |
| `pkg/browser` | 60 | Account store, CAPTCHA detection, VNC handoff, containers |
| `pkg/sandbox` | 67 | Container management, overlay fs, session registry |
| `pkg/scheduler` | 14 | Cron jobs, execution tracking |
| `pkg/channels` | 32 | Telegram, email, command parsing, message routing |

#### Running Go unit tests

```bash
# Full untagged selection, including controlled integration (not unit-only)
go test ./...

# Fast review selection; see execution-tier limits above
python3 tests/testtiers/runner.py fast --count 1

# Single package
go test ./pkg/tools

# Single test function
go test ./pkg/tools -run TestFileTree

# Verbose output
go test -v ./pkg/agent -run TestChatAgent

# With race detector
go test -race ./pkg/api/...

# Fuzz tests (run for 30 seconds)
go test ./pkg/config -fuzz FuzzAgentConfig -fuzztime=30s
go test ./pkg/credentials -fuzz FuzzKeyFileParser -fuzztime=30s

# Benchmarks
go test -bench=. ./pkg/agent
go test -bench=. ./pkg/credentials
```

#### Writing Go tests

- Place tests in `*_test.go` in the same package
- Use table-driven tests for multiple cases
- Use `os.MkdirTemp` with `t.Cleanup` for file system tests
- Mock external dependencies (LLM calls, file system, network)
- Follow the pattern in `pkg/tools/shell_command_test.go` for tool tests

### Frontend Unit Tests

**15 test files, ~160 tests across API, components, hooks, and utilities**

Located in `__tests__/` directories alongside their source:

| Location | Tests | Focus |
|----------|-------|-------|
| `web/src/api/__tests__/` | 44 | API client functions (agents, drill, settings, studioChat) |
| `web/src/components/__tests__/` | 33 | Component rendering (App, FlowCanvas, Settings, SetupWizard, StudioChat) |
| `web/src/hooks/__tests__/` | 13 | Custom hooks (useHashRouter) |
| `web/src/utils/__tests__/` | 91 | Utilities (conditionGenerator, flowToYaml, yamlToFlow, formatters) |

#### Running frontend unit tests

```bash
cd web

# All tests (single run)
npm run test

# Watch mode (re-runs on file change)
npm run test:watch

# With V8 coverage report
npm run test:coverage

# Single file
npx vitest run src/api/__tests__/agents.test.ts

# Pattern match
npx vitest run --testNamePattern "should parse YAML"
```

---

## Layer 1: SSE Scenario Tests

**20 test files, 79 scenario tests, 32 JSON fixture files**

These tests simulate real SSE event streams and verify that StudioChat renders correctly. They catch UI regressions, state management bugs, and event handling errors without a running backend.

### Why they exist

StudioChat handles 28 SSE event types, manages 35 state variables, and orchestrates 19 sub-components. A change to how one event is processed can silently break rendering for another feature. These tests protect the full SSE → state → render pipeline.

### Architecture

```
JSON fixture (events) → sseSimulator → ReadableStream → fetch mock
                                                            ↓
                            Real StudioChat component ← connectChat()
                                                            ↓
                            React Testing Library assertions (DOM)
```

The key insight: tests mock at the `fetch()` level, so the real `connectChat()` SSE parsing code runs. This catches bugs in event deserialization and state updates that mocking at a higher level would miss.

### Infrastructure files

| File | Purpose |
|------|---------|
| `web/src/test/helpers/sseSimulator.ts` | Converts JSON fixture arrays into SSE wire format (`ReadableStream`) |
| `web/src/test/helpers/mockFetch.ts` | Routes 15+ URL patterns (chat, sessions, artifacts, fleet, etc.) to mocked responses |
| `web/src/test/helpers/renderChat.tsx` | Wraps StudioChat with mocked APIs; provides `sendMessage()`, `waitForEvent()`, `getMessages()` |
| `web/src/test/setup.ts` | Global setup: jest-dom matchers, matchMedia mock |

### Test categories and files

| Category | File | Tests | What it covers |
|----------|------|-------|----------------|
| Core chat | `core-chat.test.tsx` | 7 | Simple Q&A, multi-chunk streaming, session title updates |
| Core interactions | `core-interactions.test.tsx` | 5 | Session creation, stream abort, connection errors |
| Tool execution | `tool-execution.test.tsx` | 6 | Single/parallel tool calls, artifacts, approval flows |
| Tool interactions | `tool-interactions.test.tsx` | 2 | Expand/collapse tool cards, approval buttons |
| Task delegation | `task-delegation.test.tsx` | 7 | Simple delegation, parallel tasks, task failure |
| Plan tracking | `plan-tracking.test.tsx` | 5 | Announce plan, step transitions, auto-complete |
| Plan interactions | `plan-interactions.test.tsx` | 3 | Step status rendering, partial completion |
| App preview | `app-preview.test.tsx` | 6 | Generated apps, version navigation, save confirmation |
| Error handling | `error-handling.test.tsx` | 4 | Simple errors, structured error info, retry events |
| Distill flow | `distill-flow.test.tsx` | 5 | Flow preview, save actions |
| Downloads | `downloads-artifacts.test.tsx` | 3 | Artifact cards, agent text after artifacts |
| Fleet mode | `fleet-mode.test.tsx` | 2 | Fleet execution progress, redirect events |
| Browser handoff | `browser-handoff.test.tsx` | 1 | VNC iframe, page title, reason text |
| Slash commands | `slash-commands.test.tsx` | 4 | Popup activation, filtering, command execution |
| Session mgmt | `session-management.test.tsx` | 4 | Session list, search, sidebar, new session |
| Session interactions | `session-interactions.test.tsx` | 2 | Delete sessions, new conversations |
| Clipboard | `clipboard-copy.test.tsx` | 1 | Copy agent messages |
| Misc messages | `misc-messages.test.tsx` | 7 | Thinking, system messages, images, usage, mermaid |
| Panel interactions | `panel-interactions.test.tsx` | 4 | Files button, panel toggling |
| Panel management | `panel-management.test.tsx` | 1 | Toolbar panel buttons |

### JSON fixture format

Fixtures live in `web/src/test/fixtures/scenarios/<category>/<name>.json`:

```json
[
  { "event": "session_id", "data": { "session_id": "sess-123" } },
  { "event": "stream_start", "data": {} },
  { "event": "text_delta", "data": { "content": "Hello " } },
  { "event": "text_delta", "data": { "content": "world!" } },
  { "event": "text_done", "data": { "content": "Hello world!" } },
  { "event": "done", "data": {} }
]
```

### Running scenario tests

```bash
cd web

# All scenario tests
npx vitest run src/test/scenarios/

# Single scenario file
npx vitest run src/test/scenarios/tool-execution.test.tsx

# Watch mode on scenarios
npx vitest src/test/scenarios/

# With pattern
npx vitest run --testNamePattern "parallel tool"
```

### Adding a new scenario test

1. Create a JSON fixture in `web/src/test/fixtures/scenarios/<category>/`
2. Create or extend a test file in `web/src/test/scenarios/`
3. Use `renderChat()` + `loadFixture()` + `waitForEvent()` pattern
4. Assert DOM state with React Testing Library queries

---

## Layer 2: Backend Integration Tests

**4 test files, 43 integration tests**

These tests exercise the real `ChatRunner.Run()` pipeline with a mock LLM — no HTTP layer, no network. They validate that the backend produces correct SSE events for every scenario.

### Why they exist

The backend transforms LLM responses into SSE events through several processing stages: ADK iteration → state delta processing → app preview detection → event emission. Integration tests catch bugs in this pipeline that unit tests miss (event ordering, state machine transitions, multi-turn context handling).

### Architecture

```
MockLLM (turn queue) → ChatRunner.Run() → SSE Event Channel → Test assertions
```

The mock LLM (`MockLLM`) implements the `model.LLM` interface with a queue of pre-programmed turns. Each turn specifies whether to stream text, call tools, return errors, etc. Tests collect emitted events and assert on the sequence.

### Infrastructure files

| File | Purpose |
|------|---------|
| `pkg/api/mock_llm_test.go` | `MockLLM`, `TruncationMockLLM`, `BlockingLLM`, turn builders (`TextTurn`, `ToolCallTurn`, `StreamChunk`, etc.) |
| `pkg/api/integration_test.go` | `setupIntegrationTest()`, `runAndCollect()`, `collectEvents()`, assertion helpers (`assertEventSequence`, `assertHasEvent`, etc.) |

### Test files and scenarios

| File | Tests | Scenarios |
|------|-------|-----------|
| `integration_scenarios_test.go` | 16 | Simple text, streaming, tool calls (single/multi-chain), LLM errors, usage metadata, session title, plan suppression, app preview, tool args, event IDs |
| `integration_expanded_test.go` | 22 | State deltas (approval/auto_approved/retry/failure/thinking), stream truncation retry, multi-turn conversation, context cancellation, thought parts, mixed text+tool, GetHistory, subscriber management, app refinement model |

### Key patterns

```go
// Create test environment with mock LLM
env := setupIntegrationTest(t, &MockLLM{
    Turns: []MockTurn{
        TextTurn("Hello from the LLM"),
    },
})

// Run and collect events
events := runAndCollect(t, env, "user prompt", 5*time.Second)

// Assert event sequence
assertEventSequence(t, events, []string{
    "session_id", "stream_start", "text_delta", "text_done", "done",
})
```

### Running integration tests

```bash
# All integration tests
go test ./pkg/api -run 'Integration' -v

# Specific scenario
go test ./pkg/api -run TestIntegration_X03_SingleToolCall -v

# With race detector
go test -race ./pkg/api -run 'Integration'

# Expanded tests (state deltas, truncation, cancellation)
go test ./pkg/api -run 'TestIntegration_X1' -v
```

---

## Layer 3: Prompt Contract Tests

**1 test file, 31 tests, 1 golden file**

These tests ensure the system prompt contains strings that the frontend and backend code depend on via regex matching and parsing.

### Why they exist

The system prompt is a contract between three parties:
1. **The prompt** (tells the LLM what syntax to produce)
2. **The backend** (parses LLM output with regex, e.g. `appPreviewFenceRe` matches `` ```astonish-app ``)
3. **The frontend** (renders specific patterns, e.g. mermaid fences, useAppData calls)

If someone edits the prompt and accidentally removes or renames a string, the backend/frontend regex breaks silently. These tests catch that.

### Golden file snapshot

The golden file captures the **entire** system prompt output with all features enabled:

```
pkg/agent/testdata/system_prompt_golden.txt
```

Any change to the prompt output causes the test to fail with a diff showing exactly what changed. If the change is intentional, regenerate:

```bash
go test ./pkg/agent -run TestSystemPromptBuilder_Golden -update
```

### Structural contract assertions

Beyond the golden file, targeted assertions verify ~60 specific strings that other code depends on:

| Test Group | Contracts Verified |
|------------|-------------------|
| `TestSystemPromptContracts_GenerativeUI` | `astonish-app` fence, `useAppData`/`useAppAction`/`useAppAI`/`useAppState`, dark theme, transparent root, fetch/XHR/axios blocked, credential `@`-syntax, mermaid, React 19, Tailwind v4, Recharts, Lucide |
| `TestSystemPromptContracts_Delegation` | `delegate_tasks`, `announce_plan`, `plan_step`, planning strategy, tool group listing |
| `TestSystemPromptContracts_ToolUse` | `memory_search`/`memory_save`, `http_request` RFC1918 restriction, `search_tools`, `skill_lookup` |
| `TestSystemPromptContracts_Identity` | `browser_request_human`, `email_wait`, `credential store` |
| `TestSystemPromptContracts_Knowledge` | Knowledge Context, Knowledge For This Task, Relevant Tools |
| `TestSystemPromptContracts_Environment` | Workspace dir, timezone, OS |
| `TestSystemPromptContracts_Capabilities` | All 13 capability names, named tool references |
| `TestSystemPromptContracts_DynamicSections` | Channel/scheduler/session hints, custom prompt, behavior instructions |

### Multi-configuration tests

9 tests verify conditional sections appear/disappear correctly:
- Minimal config → no optional sections
- With Catalog → delegation section appears
- With Identity → identity section appears
- With SkillIndex → skill-first rule appears
- With search_tools tool → search_tools guidance appears
- With WebSearch/WebExtract → named tool hints appear
- With FleetSection → fleet section appears
- With MemorySearch → persistent memory capability listed
- Code and platform modes both describe MCP tools as deferred behind `search_tools`, `describe_tools`, and `execute_tool` (`TestCodeSystemPromptContracts_MCPUsesFixedBridge`)
- With BrowserAvailable → browser automation capability listed

### Size regression guards

- **Minimal prompt**: must stay under 5,100 bytes
- **Maximal prompt** (all features): must stay under 10,700 bytes

### Running contract tests

```bash
# All contract tests
go test ./pkg/agent -run 'Golden|Contracts|Conditional|Size' -v

# Just the golden file comparison
go test ./pkg/agent -run TestSystemPromptBuilder_Golden

# Regenerate golden file
go test ./pkg/agent -run TestSystemPromptBuilder_Golden -update
```

---

## Layer 4: E2E Tests

E2E tests bootstrap a complete Astonish platform (fresh DB, real `StudioServer`, real auth, real LLM provider) and run real user journeys against it. They live under `tests/e2e/<feature>/` and run via `make test-e2e`. The current suite has ~35 passing scenarios across chat, sandbox layer chains, MCP install, fleet, and the flow assistant.

This layer is **operational, not future**. For the harness contract (`e2eboot.Bootstrap(t)`), the K8s sandbox infra (`make e2e-k8s-up`), the inspector mode for browsing failed runs (`make test-e2e-inspect` on port 9394), and the package-scoped seeding model, see [`docs/architecture/testing.md`](architecture/testing.md). For the user-journey scenario catalog and `// COVERS:` contract, see [`tests/scenarios/`](../tests/scenarios/).

A future Playwright layer for browser-specific concerns (CSS, layout, real `<iframe>` rendering) is still on the table but not yet implemented.

---

## Specialized Test Types

### Fuzz Tests

Located in `pkg/config/` and `pkg/credentials/`. These find panics and crashes in parsing code by feeding random input:

```bash
# Run for 30 seconds
go test ./pkg/config -fuzz FuzzAgentConfig -fuzztime=30s
go test ./pkg/credentials -fuzz FuzzKeyFileParser -fuzztime=30s
go test ./pkg/credentials -fuzz FuzzStoreOperations -fuzztime=30s

# Run until failure
go test ./pkg/config -fuzz FuzzAgentConfig
```

Crash-reproducing inputs are saved in `testdata/fuzz/` for regression.

### Benchmarks

Located in `pkg/agent/` and `pkg/credentials/`:

```bash
# Agent benchmarks (tokenizer, BM25 indexing)
go test -bench=. ./pkg/agent

# Credential benchmarks (secret redaction with varying text sizes)
go test -bench=. ./pkg/credentials

# With memory allocation stats
go test -bench=. -benchmem ./pkg/agent
```

### Docker/Sandbox Tests

Tests for Docker OverlayFS sandbox functionality:

```bash
# Start E2E test environment
make e2e-up

# Run tests that require containers
go test ./pkg/sandbox/... -tags=integration

# Teardown
make e2e-down
```

---

## Frontend Test Configuration

### `web/vitest.config.ts`

```typescript
{
  test: {
    environment: 'jsdom',
    testTimeout: 15000,          // 15s for SSE streaming scenarios
    setupFiles: ['./src/test/setup.ts'],
    include: ['src/**/*.{test,spec}.{ts,tsx}'],
    coverage: {
      provider: 'v8',
      exclude: ['src/test/**', 'src/vite-env.d.ts', 'src/main.tsx']
    }
  }
}
```

### Mocking patterns

Several libraries require mocking in jsdom:

- **`react-markdown` + `remark-gfm`**: ESM-only modules that don't work in jsdom. Mocked with `vi.mock()` to render children as `<div>`.
- **Heavy sub-components** (`HomePage`, `FleetStartDialog`, `FleetTemplatePicker`, `MermaidBlock`): Mocked in scenario test files to reduce complexity and speed up tests.
- **`window.matchMedia`**: Mocked globally in `setup.ts` for components using media queries.
- **`navigator.clipboard`**: Mocked in clipboard test file.

### Test timeouts

The global timeout is 15,000ms (15 seconds) to accommodate SSE streaming scenarios where events arrive over time. Most tests complete in <1 second.

---

## CI Integration

### Pre-commit hook

Runs `golangci-lint` on staged Go files. Tests are NOT run pre-commit (too slow).

### GitHub Actions

| Workflow | What it runs |
|----------|-------------|
| `lint.yml` | `golangci-lint run` |
| `build.yml` | UI/Go/native builds, frontend/extension checks; fast Go on PR/non-main push, full untagged Go on main push |

### Running the full CI equivalent locally

```bash
# Lint
golangci-lint run
cd web && npm run lint

# Build
make build-all

# Tests
go test ./...
cd web && npm run test
```

---

## Test Counts Summary

| Layer | Files | Tests | Runtime |
|-------|-------|-------|---------|
| Go unit tests | 102 | ~1,345 | ~8s |
| Frontend unit tests | 15 | ~160 | ~3s |
| SSE scenario tests (L1) | 20 | 79 | ~5s |
| Backend integration (L2) | 4 | 43 | ~2.5s |
| Prompt contracts (L3) | 1 | 31 | <0.1s |
| **Total** | **142** | **~1,658** | **~19s** |

---

## Common Tasks

### "I changed a tool — what tests do I run?"

```bash
go test ./pkg/tools -run TestMyToolName -v
go test ./pkg/api -run Integration -v   # If it emits SSE events
```

### "I changed the system prompt — what breaks?"

```bash
go test ./pkg/agent -run 'Golden|Contracts' -v
# If golden fails intentionally:
go test ./pkg/agent -run TestSystemPromptBuilder_Golden -update
```

### "I changed StudioChat event handling"

```bash
cd web && npx vitest run src/test/scenarios/
```

### "I added a new SSE event type"

1. Add a JSON fixture in `web/src/test/fixtures/scenarios/<category>/`
2. Add a scenario test in `web/src/test/scenarios/`
3. Add a backend integration test in `pkg/api/integration_scenarios_test.go`

### "I need to test a new provider"

Look at existing provider tests for the pattern:
- `pkg/provider/anthropic/anthropic_test.go`
- `pkg/provider/openai/openai_test.go`
- `pkg/provider/vertex/protocol_test.go`

### "Tests are flaky with act() warnings"

The SSE scenario tests use `waitFor()` and event-driven assertions to avoid act() warnings. If you see them:
1. Wrap state-changing operations in `act()`
2. Use `await waitFor(() => ...)` instead of synchronous assertions after async operations
3. Add cleanup in `useEffect` return functions

---

## Architecture Decisions

### Why mock at fetch() level, not at the API module level?

SSE scenario tests mock `global.fetch` rather than the `connectChat()` function. This means the real SSE parsing code runs — the same `EventSource`-like parser that processes `text/event-stream` responses in production. This catches bugs in event deserialization that mocking at a higher level would miss.

### Why mock LLM at the interface level, not HTTP?

Backend integration tests inject a `MockLLM` implementing the `model.LLM` interface rather than an HTTP mock server. This is more precise (no serialization overhead), faster (no network), and easier to debug (the turn queue is inspectable).

### Why golden file snapshots?

The system prompt is a contract that three systems depend on (prompt text, backend regex, frontend parsing). A golden file captures the entire output, so ANY change — even a typo fix — shows up as a diff. This forces developers to acknowledge prompt changes explicitly with `-update`, preventing accidental regressions.

A canonical example of *why this matters* is the **Inline Report Rendering Contract** in `AGENTS.md` (search for "Inline Report Rendering Contract"). Two prior commits (`b5310ae`, `ee2d47d`) tried to "fix" the report-fence gate by widening it; both broke other features. The defense is a prompt-contract test plus an SSE scenario test — not a relaxation of the gate. When tempted to widen a rendering gate, add a contract test instead.

### Why JSON fixtures instead of inline event arrays?

Fixtures are the single source of truth for event sequences. They can be:
- Reviewed independently of test logic
- Shared between tests that need the same scenario
- Generated from real server output during development
- Used as documentation of the SSE protocol

### Why 15s test timeout?

SSE scenario tests simulate streaming events with realistic timing. Complex scenarios (multi-tool chains, plan tracking with delegation) involve 20+ events arriving over time with `waitFor()` polling. The 15s timeout prevents false failures while still catching genuine hangs.
