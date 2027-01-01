# Agent teams engine (`pkg/agentteam`)

One engine runs every agent team in Astonish: Code Cloud Factory runs and Bots. A team run carries one request through a frozen **process pack** (`pkg/process`): an Orchestrator agent talks to the user and hands work items to role agents, each working in its own persistent hidden session. The engine is domain-neutral: it never knows about git, pull requests, Bots or HTTP. Products plug in through small interfaces.

```
User ─▶ Orchestrator turn (main session; process tools)
          │ create_items / assign / interrupt / deliver   (checked by the pack rules)
          ▼
   agentteam.Team.Drive ── lease + CAS + recover ── RunStore
          │ starts pending handoffs (parallel unless an `exclusive` rule forbids it)
          ▼
   role turn (SessionHost; hidden role session) … role_report{done|blocked|findings}
          ▼
   board updated → next Orchestrator turn → … → Deliverer
```

## Layers

| Layer | Package | Responsibility |
|---|---|---|
| Rules and state | `pkg/process` | Pack schema and validation, the run and its board, the generic rule evaluator, `Run.Recover`. Pure Go, no model, no I/O |
| Engine | `pkg/agentteam` | Driver loop, lease renewal, interrupt enforcement, progress sampling, delivery, recovery helpers and the Orchestrator/role tool operations |
| Adapters | `pkg/api/code_team_adapter.go` (Code Cloud); `pkg/api/bot_team_adapter.go` (Bots, see [bots.md](bots.md)) | Storage, sessions, turns, prompts, delivery for one product |

## Interfaces (`interfaces.go`)

| Interface | Methods | Code Cloud adapter |
|---|---|---|
| `RunStore` | `Load`, `CAS` (`ErrConflict`), `AcquireLease` (`ErrLeased`), `ReleaseLease` | `codeRunStore` over `code_session_bindings.process` |
| `SessionHost` | `EnsureRoleSession`, `RunTurn` (`ErrTurnBusy`), `StopTurn` | `codeTeam` → `codeEnsureRoleSession`, `runCodeTurn` (role sessions aliased to the main container), runner Stop |
| `Prompts` | `OrchestratorMessage`, `HandoffMessage`, `RoleSystemContext` | `codeOrchestratorMessage`, `codeHandoffMessage`, `codeRoleSystemContext` |
| `Workspace` (optional) | `Progress` | last 5 tool calls + `git status --porcelain` |
| `Deliverer` | `Deliver` (idempotent) | `codeDeliverPR`, or "delivered in the sandbox" for standalone sessions |
| `Scripted` (tests) | `ScriptedOrchestrator`, `ScriptedRole` (`ErrTurnAbandoned`) | the Code scripted Orchestrator and roles |
| `Classifier`, `Authorizer` | `Classify`; `OwnerStillAllowed` | model classification; team membership |

The Bot adapter implements the same interfaces: `botRunStore` over `agent_runs` of the Bot's scope, role sessions as hidden children of the Bot's main session (app `astonish_bot`) with the Bot's full tools (built-in tools bound directly), limited only when the role sets `tool_groups`, `botPrompts` (Lead and specialist messages), a progress sampler of `outputs/`, and message delivery. Both adapters share the driver registry (`agentDriveWith`: at most one driver per main session per process) and the workspace helper (`agentWorkspaceIO`, `pkg/api/agent_session.go`).

A `Team` is built per driver pass (it carries request-scoped services): `MainID`, the interfaces above, `Owner` (lease holder id), `Config` and `Shutdown`.

## Invariants

- **Compare-and-set.** Every change is `agentteam.Update` (reload, apply, `CAS`, retry up to 16 times on `ErrConflict`).
- **Lease.** A driver pass takes the lease (default 60 s TTL, renewed every 20 s) and stops at once when it is taken over or cannot be renewed before it would expire, so two drivers never run turns for one run. On shutdown the lease is released immediately.
- **Epoch.** Pause, interrupt, resume, reopen, cancel and fail bump the run's epoch; a result for a superseded attempt is never applied. A role turn is also admitted against the epoch its handoff started in: the driver re-checks it after opening the role session and right before the turn, and the host checks it once more right after it registers the turn's runner (`TurnSpec.Admit`), where pause/delete stop scans find it; the turn's attempt context (`RunTurn`'s ctx) stops that runner when cancelled, also if it registers afterwards. A pause either commits before the registration check (the turn stops there) or after it (its stop scan sees the runner). The role watcher stops a turn whose run moved to another epoch or was deleted. The registration check fails closed: an attempt it cannot verify is refused before any agent work (a runner stopped before it runs makes no model or tool call; an already-cancelled attempt context stops it synchronously). A failed store read is not a verdict: admission retries it, and an attempt whose state stays unreadable is failed (retried with backoff) rather than left Running with no runner. If those writes keep failing too, the pass ends without resting the run, so it stays Running and the recovery sweep re-runs the attempt once the store answers. A failed Orchestrator turn never rests a run that still has a persisted Running handoff (with `OrchWhileWorking` a role can be working). The lease is only as good as its last confirmed expiry: a deadline timer, independent of the renewal call, cancels the pass shortly before that expiry even while a renewal is blocked in the store. `Run.Rest` and `Run.WaitUser` never park a run with a Running handoff, and a failed completion write marks the pass unresolved so it ends without resting; the recovery sweep then re-runs the attempt. Every server-started turn, the Orchestrator's included, is bound to the context the engine runs it with (`codeTurnSpec.Stop`), so lease expiry or loss stops the Orchestrator's runner too, also one that registers afterwards. A failed interrupt write marks the pass unresolved, and an idle pass that finds a persisted Running handoff with no local turn ends at once (releasing the lease) instead of renewing it while recovery waits. Losing the lease stops the pass's specialist runners at once (the attempt context is cancelled and the host's `StopTurn` is called); the old owner writes nothing for that attempt, and admission refuses once ownership is lost, so the new owner's recovery is the only one working on it.
- **Inputs consumed at the end.** An Orchestrator turn records its inputs when it starts (`BeginOrchTurn`) and consumes them when it ends (`EndOrchTurn`), so a turn cut off by a restart is repeated with the same inputs.
- **Exact recovery.** `Run.Recover` applies a report that was already submitted, re-runs a cut-off handoff (at most `process.MaxRecoveries` times, with an "interrupted by a server restart" note), applies a pending stop request, and repeats a cut-off Orchestrator turn. Recovery helpers: `ApplyRecover`, `HoldLease` (keep the lease while a container comes back), `RefuseRecovery` (interrupt under the lease), `Slots` (bounded concurrent preparations, outcome `busy`), `RunSweep` (non-overlapping sweep with a random start offset).
- **Interrupts.** `Interrupt` stores a stop request on the running handoff; the driver holding the lease polls every 2 s next to each role turn, stops the turn and applies the request. A report the role already submitted wins.
- **Answering while working (`Config.OrchWhileWorking`, Bots).** With the option set, an Orchestrator turn about new user input (`Run.Inbox`) runs while role turns are still in flight; without it (Code Cloud) the Orchestrator runs only between role turns. The driver checks for input every `InterruptPoll`.
- **Unattended turns.** Every turn `runCodeTurn` starts (Orchestrator and role turns, Code Cloud and Bots) carries a server-turn marker (`withCodeServerTurn`); the chat runner is marked unattended and never stops for a network-denial prompt. A turn's failure reason is only the error that ended it: a tool error followed by another model step (the model recovered) is dropped (`ChatRunner.pendingToolErr`); model errors are always kept.
- **Role sessions share the container.** A role turn in its own session carries `OwnerSessionID` (the main session) on the runtime request; the per-turn browser manager aliases the role session to it, as the sandbox pool does, so browser tools reach the Bot's or project's container.
- **Reports.** `Report.Unmet` (optional) lists requirements the role could not meet; `Report.Docs` and `Report.Artifacts[].Name` are relative paths inside the pack's artifacts folder (1 to 4 segments, mixed case allowed). The pack-level `Produces` names keep the stricter bare-name rule.
- **Limits.** At most 100 Orchestrator turns per pass and 400 per run (then the run fails); 3 passes with pending handoffs that cannot start before the run waits for the user; a busy main session (the user's own turn) is retried every 5 s, 12 times.

## Works and role sessions

An item may carry an optional **work** label (`Item.Work`, a slug of at most `process.MaxWorkLen` letters, digits, `-`, `_`, `.`; `process.NormalizeWork`) that groups related items; tasks stay independent, so one work holds many items. `CreateItemsWithWork(..., works=true)` sets it from the tool argument, and an item created with a parent and no label inherits the parent's work; `CreateItems` (works=false) drops it. `Run.Assign` copies the items' common work onto `Handoff.Work` and refuses a handoff mixing works (including no work and a named work) with rule `work`.

**Work records (Bots).** `Run.Works` holds one record per work (`process.Work`: slug id, title, created/updated; `pkg/process/works.go`); its status is derived from its items by `Run.WorkSummaries` (active while any item is not done or cancelled, else done; with open/done/total counts and the roles that have a session in it). `Run.EnsureWork` creates or touches a record (`ItemArg.WorkTitle` names a new work; a later title replaces only the default one), and `Run.normalize` backfills records for labels already on the board. With `Run.WorksRequired` (set by Bots only; Code Cloud runs never set it) `CreateItemsWithWork(..., works=true)` refuses an item with neither work nor parent, naming the active works, and creates nothing of that batch. `StatusResult` lists `works` when the run has any. `Run.DeleteWork` removes a work in one write (refused with `ErrWorkBusy` while one of its handoffs is pending or running, `ErrUnknownWork` for an unknown one): its items, its handoffs, the gates of its items and approvals only they used, the record and every role's session entry, and returns the removed sessions and the files only its reports named; the adapter deletes those ([bots.md](bots.md#deleting-a-work)).

`RoleState.SessionID` is the role's session for items without a work: the only session of a Code Cloud role and of Bot runs created before works. `RoleState.Sessions[work]` holds one session per work and `RoleState.Work` the work of the role's last turn (`SessionFor`, `SetSession`, `AllSessions`).

With `Config.SessionPerWork` the driver runs a handoff in the role's session for `Handoff.Work` and passes the work to `SessionHost.EnsureRoleSession(ctx, mainID, role, work, existing)`, which opens a new session for a new work. Bots turn it on: a Bot lives long and takes many unrelated requests, so each specialist starts fresh per work and keeps long-term knowledge in memory (`MEMORY.md`) and files, not in a conversation. Code Cloud leaves it off and strips the label: a Code session is one job, and its roles must remember the whole run in one session.

## Bot persistence (`pkg/store/bots.go`)

Bots are stored per scope: personal Bots in the user's personal database, team Bots in the team database. Each scope has three Ent tables (schemas in `ent/{personal,team}/schema/{bot,agent_run,agent_pack}.go`):

| Table | Purpose | Keys and CAS |
|---|---|---|
| `agent_bots` | Bot identity: owner, name, description, main `session_id`, `pack_id`, status (`active`, `paused`, `deleted`), avatar, pinned | Unique `(owner_id, name)` (personal) or `name` (team); `Update` checks `updated_at` (`ErrBotConflict`) |
| `agent_runs` | The durable team run, keyed by the main session id: owner kind/id, user, `run` JSON, `history` (last 10), `rev`, lease owner/until, `status` mirrored from `run.status` | `CAS` on `rev` (`ErrAgentRunConflict`); lease free/expired/owned (`ErrAgentRunLeased`); index `(status, lease_until)` for `ListRecoverable` |
| `agent_packs` | Editable pack YAML per scope key (`bot:<id>`; the team's Code Process Studio library uses `code:library`) | Unique `(scope_key, pack_id)`; `PutPack` validates with `process.ParsePack` and CASes on the digest (`process.ErrPackConflict`); the team store also implements `process.PackDeleter` (`DeletePack`: one pack, digest-checked) besides `DeletePacks` (a whole scope) |

`store.AgentPackStore` implements `process.PackStore`, so `process.StoreSource{Store, ScopeKey: "bot:<id>"}` serves a Bot's pack in front of `BuiltinSource`. The tenant middleware fills `Services.Bots/AgentRuns/AgentPacks` (team) and `Services.PersonalBots/PersonalAgentRuns/PersonalAgentPacks` (personal); `Services.AgentTeams(scope)` returns one scope's stores and never falls back to the other.

## Models per agent

Each agent of a team has its own model. `RoleSpec.Provider`/`Model` (empty: the default model) travel with the role into `TurnSpec.Provider`/`Model`, so a change applies from that agent's next turn. The Bot Lead uses the Bot main session's Normal model pin. The Team tab sets them through owner-checked routes: `PUT /api/studio/bots/{id}/team/lead/model` and `PUT /api/studio/bots/{id}/team/roles/{role}/model` (`{provider, model}`; empty clears to Default; 404 unknown role, 400 unknown provider). The role route updates the stored pack and the open run's frozen pack copy. The team view includes `lead {provider, model, effectiveProvider, effectiveModel}`, and run pack roles carry `provider`/`model`. Code Cloud process turns run in the `factory` model mode; Bot turns in `normal`.

## Approval gates

`Team.Gates` (optional, `agentteam.Gates`) lets an adapter keep approval gates in step with the documents roles write: `Prepare` reads the gated documents outside the compare-and-set and returns the change applied inside the write that finishes (or interrupts) a handoff; `SyncIfNeeded` raises gates a missed sync left out before more work starts. While gates are pending and the Orchestrator has nothing new, the driver rests quietly. Code Cloud implements it (`pkg/process/gates.go`, [code-cloud.md](code-cloud.md)); Bots have no gates.

## External items and requesters (`pkg/process/external.go`)

Work handed outside a team is an **external item** (`Item.External`: `type` `bot` or `code`, plus the target's ids and, once delivered, `url`). `Run.TrackExternal` adds it active and ownerless; `CheckAssign` refuses it, `CheckDeliver` waits for it, `CancelItems` may cancel it and `Run.CloseExternal` finishes it with the other side's answer. The other side records who asked in `Run.Requesters` and tells them on delivery. A Code Cloud item also carries `mode` (`normal` or `factory`), `process` (the Factory pack), `state` (`starting`, `working`, `needs_approval`, `done`, `delivered`, `failed`) and `note` (the latest short status); `Run.SetExternalState` updates them on open items, and `CloseExternal` sets `delivered` unless the item was already `done` or `failed`. Bots use this for `bot_handoff` and `code_request` ([bots.md](bots.md#multi-bot-handoffs), [bots.md](bots.md#code-cloud-bridge)); Code Cloud's deliverer notifies requesters of Bot-originated runs.

## Tool operations (`tools.go`, `interrupt.go`)

`CreateItems`, `Assign`, `CancelItems`, `Interrupt`, `Deliver`, `SubmitReport`, `StatusResult` and `RefusalResult` are the operations behind `process_create_items`, `process_assign`, `process_cancel_items`, `process_interrupt`, `process_deliver`, `process_status` and `role_report`. A rule refusal is `{ok:false, refused:true, rule, reason}` and is recorded on the run. Adapters wrap them in their tool framework (ADK `functiontool` in `pkg/api/code_process_tools.go`).

## Tests

`pkg/agentteam/driver_test.go` and `recover_test.go` drive the engine with an in-memory store and fake host: parallel roles, lease takeover, redirect with correction, inputs consumed only at the end, applying a submitted report on recovery, re-running a cut-off handoff once, and refusing recovery under the lease. The Code Cloud process tests (`pkg/api/code_process*_test.go`) and the `process`, `process-custom-pack`, `restart` and `ui-process` smoke stages exercise the engine through the Code adapter.
