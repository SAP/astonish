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
| Adapters | `pkg/api/code_team_adapter.go` (Code Cloud); Bots | Storage, sessions, turns, prompts, delivery for one product |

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

A `Team` is built per driver pass (it carries request-scoped services): `MainID`, the interfaces above, `Owner` (lease holder id), `Config` and `Shutdown`.

## Invariants

- **Compare-and-set.** Every change is `agentteam.Update` (reload, apply, `CAS`, retry up to 16 times on `ErrConflict`).
- **Lease.** A driver pass takes the lease (default 60 s TTL, renewed every 20 s) and stops at once when it is taken over or cannot be renewed before it would expire, so two drivers never run turns for one run. On shutdown the lease is released immediately.
- **Epoch.** Pause, interrupt, resume, reopen, cancel and fail bump the run's epoch; a result for a superseded attempt is never applied.
- **Inputs consumed at the end.** An Orchestrator turn records its inputs when it starts (`BeginOrchTurn`) and consumes them when it ends (`EndOrchTurn`), so a turn cut off by a restart is repeated with the same inputs.
- **Exact recovery.** `Run.Recover` applies a report that was already submitted, re-runs a cut-off handoff (at most `process.MaxRecoveries` times, with an "interrupted by a server restart" note), applies a pending stop request, and repeats a cut-off Orchestrator turn. Recovery helpers: `ApplyRecover`, `HoldLease` (keep the lease while a container comes back), `RefuseRecovery` (interrupt under the lease), `Slots` (bounded concurrent preparations, outcome `busy`), `RunSweep` (non-overlapping sweep with a random start offset).
- **Interrupts.** `Interrupt` stores a stop request on the running handoff; the driver holding the lease polls every 2 s next to each role turn, stops the turn and applies the request. A report the role already submitted wins.
- **Limits.** At most 100 Orchestrator turns per pass and 400 per run (then the run fails); 3 passes with pending handoffs that cannot start before the run waits for the user; a busy main session (the user's own turn) is retried every 5 s, 12 times.

## Tool operations (`tools.go`, `interrupt.go`)

`CreateItems`, `Assign`, `CancelItems`, `Interrupt`, `Deliver`, `SubmitReport`, `StatusResult` and `RefusalResult` are the operations behind `process_create_items`, `process_assign`, `process_cancel_items`, `process_interrupt`, `process_deliver`, `process_status` and `role_report`. A rule refusal is `{ok:false, refused:true, rule, reason}` and is recorded on the run. Adapters wrap them in their tool framework (ADK `functiontool` in `pkg/api/code_process_tools.go`).

## Tests

`pkg/agentteam/driver_test.go` and `recover_test.go` drive the engine with an in-memory store and fake host: parallel roles, lease takeover, redirect with correction, inputs consumed only at the end, applying a submitted report on recovery, re-running a cut-off handoff once, and refusing recovery under the lease. The Code Cloud process tests (`pkg/api/code_process*_test.go`) and the `process`, `process-custom-pack`, `restart` and `ui-process` smoke stages exercise the engine through the Code adapter.
