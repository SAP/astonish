# Bot mandate and operation contracts

This document defines mandate/operation contracts and current operator defaults.
The contracts alone do not authorize execution: production issuance and durable
verification supply the grants described below. Existing interactive turn
authorization remains process-local and expires normally.
See also [assignments and continuation](architecture/bots.md#assignments-and-continuation).

## Authority boundary

`execution.BotMandateRef` pins mandate ID, bot ID, organization, team, owner and
revision. A stored reference is a restriction/lookup key, not a grant. A trusted
composition-root-injected `BotMandateVerifier` must re-read durable revision,
revocation, active membership, protected source provenance and **current**
operator ceilings. Only `VerifyBotMandateAuthorization` constructs the sealed
`VerifiedBotMandateAuthorization`. Never bind verifier/provenance fields from
HTTP bodies, model output, retrieved documents, chat history or tool arguments.
Production composes the durable verifier; the reference alone never grants authority.

Mandates have typed purposes (`schedule`, `task`, `operation`), exact capability
scopes and exact action/resource pairs (no wildcard resources). Resource checks
must use the sealed authorization's `Authorize(action, resource)`; the baseline
capability authorizer checks scopes, not resource ownership. JSON snapshots and
caller ceilings cannot reconstruct the sealed token. Forged mandate principals,
modified identities, expired mandates and scope escalation are rejected. A
mandate principal is **not** covered by the non-OAuth legacy-user scope bypass.
No bearer or secrets are persisted. Snapshots deep-copy all nested slices.

## Operator resource controls and historical execution fields

`pkg/config/app_config.go:DefaultBotMandateConfig` is the canonical source.
`AppConfig.BotMandates == nil` selects defaults. An explicitly supplied
`bot_mandates` object replaces the **entire** default object, not individual
fields. Minimum schedule interval, maximum schedules and maximum concurrent runs
must be positive. Historical daily-run/runtime/token/tool-call fields and external
spend must be nonnegative; omitted historical fields may be zero. Historical
per-run values need not fit aggregate values because neither is an execution cap.
`ValidateWithin` compares current schedule/concurrency bounds, minimum interval,
external-spend ceiling and delivery/destructive permissions. It does not compare
historical daily-run/runtime/token/tool-call values as permission ceilings.

Production Bot execution is **accounting-only** for model usage, tool calls and
elapsed runtime. Historical daily-run counts do not reject run admission or cron
validation. Runtime, token, tool-call and model-cost settings remain readable for
CLI/configuration and persisted-data compatibility, not active execution budgets.
They do not provide a bounded operating-cost guarantee.

| Setting | Default | Current role |
| --- | ---: | --- |
| Minimum schedule interval | 60 seconds | Scheduler resource bound |
| Schedules | 8 | Scheduler resource bound |
| Daily runs | 1440 | Historical metadata; no daily admission cap |
| Concurrent runs | 1 | Mandate occupancy resource bound |
| Runtime per run | 0 | Inactive compatibility field |
| Tool calls per run | 0 | Inactive compatibility field |
| Tokens per run | 0 | Inactive compatibility field |
| Aggregate tool calls | 0 | Inactive compatibility field |
| Aggregate tokens | 0 | Inactive compatibility field |
| External action spend (integer micros) | 0 | Retained spend authorization ceiling |
| External delivery | false | Retained permission ceiling |
| Destructive actions | false | Retained permission ceiling |

A complete application `config.yaml` override retaining the built-in resource
bounds and explicitly zeroing inactive historical execution fields (including
`max_daily_runs`, whose built-in metadata default is 1440):

```yaml
bot_mandates:
  min_schedule_interval_seconds: 60
  max_schedules: 8
  max_concurrent_runs: 1
  # Historical compatibility metadata only; not execution/admission caps.
  max_daily_runs: 0
  max_runtime_seconds: 0
  max_tool_calls: 0
  max_tokens: 0
  max_total_tool_calls: 0
  max_total_tokens: 0
  # Retained external-action authority controls; not model operating budgets.
  max_spend_micros: 0
  allow_external_delivery: false
  allow_destructive_actions: false
```

These operator settings are not permission grants and do not change provider
context/output limits. Integer fields avoid NaN/infinity and floating spend
ambiguity. External action spend is distinct from model operating cost and retains
its separate authorization/enforcement boundary. Exhausted external-spend
allowance does not by itself refuse budget-free continuation; a new external-spend
action still requires dispatch-time authorization under the unchanged mandate.

### Existing Bots and pinned grants

Production issuance (`pkg/store/entstore/bot_mandate.go`) creates a fresh mandate
with current effective operator settings for each authenticated owner message,
including messages to an existing Bot. Existing version runtime/token/tool/model-
cost values, including explicit lower or zero values, are compatibility data:
production uses `NewRunAccounting` / `RestoreRunAccounting` in `pkg/bot/budget.go`
and does not reinstate those whole-run caps or `max_active_seconds`. An absent
version budget is not a promise that execution is bounded by the mandate table.
No stored Bot version or historical failed run is rewritten or retried.

Already pinned runs, approval resumes and schedule grants retain their stored
settings, subject to current-policy verification. Raising defaults does not
upgrade grants; lowering operator ceilings can invalidate an older grant at
verification. Schedule ticks retain their pinned grant, not a later owner-message
mandate. Resumes restore cumulative usage rather than reset it; neither pinning
nor structural comparison turns accounting-only values into execution caps.

Aggregate tokens/tool calls are **lifetime cumulative accounting on the Bot
ledger, not daily allowances** (`pkg/store/entstore/bot_mandate_quota.go`). Daily-run
counts retain day-boundary rollover for accounting only, not admission. Fresh
mandates/default changes do not clear cumulative usage. Historical explicit values
are not inferred to be defaults or migrated. Known model costs and unknown costs
remain distinguishable; unknown is not zero. There is **no bounded cumulative
model-cost guarantee** from these records.

Cancellation, concurrency exclusion, schedule-count/minimum-interval admission,
mandate expiry, revocation, membership, exact scope and lease/fence checks remain
distinct live controls. Resource-size bounds, single-Home writer/effect-lane
fencing, external delivery/destructive-action permissions and external-action
spend authorization also remain in force. Operational setup/tool/model-call
deadlines and generation-health stall detection are not whole-assignment runtime
or spending caps. Removing execution budget gates does not remove these security
and resource controls.

## Operations and receipts

Policy results are `Execute`, `Clarify`, `RequireAuthorization`, or `Deny`.
Model suggestions are payloads only and must never supply the policy result.
States and permitted transitions:

- Pending → Applying, Blocked, Cancelled.
- Applying → Applied, Blocked, Failed, Cancelled.
- Blocked → Pending (fresh policy evaluation required), Cancelled.
- Applied, Failed and Cancelled are terminal; retry uses a new operation.

Storage implementations must scope idempotency keys, compare-and-swap revisions,
and enforce the transition table. An Applied receipt requires a nonzero
observation timestamp and nonempty verified resource/revision postconditions.
A model saying “done,” a successful tool invocation, or a planned action is not
a postcondition. Only the trusted executor can publish receipts after reading
actual committed state. Receipt validation is structural, not proof of source.

## Verification

Fail-first contract tests precede implementation. Run:

```sh
go test ./pkg/execution ./pkg/store ./pkg/config -run 'TestBotMandate|TestBotDelegation|TestBotTurnAuthorization|TestBotCallerCeiling' -count=1
```

No live runner, database implementation, revocation race, or aggregate debit
has been exercised in this foundation phase; those belong to consuming phases.
