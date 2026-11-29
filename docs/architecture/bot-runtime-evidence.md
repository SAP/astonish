# Bot runtime report evidence

## Isolated workflow execution and evidence — 2026-11-29

Selected daemon workflow wrappers start the same test executable with an anchored,
exact root selector. Only the selected child enters the unchanged fixture/matrix;
parents replay observed child paths **after zero child exit and valid results**.
This is source-level subprocess isolation, not a deployed-daemon or physical
sandbox proof. Parent replay bodies acknowledge completed child assertions; they
must not be described as a second execution of the HTTP journey.

The acceptance-driver subprocess self-tests use the actual
`pkg/daemon/bot_isolated_workflow_test.go` helper in an owned temporary Go module,
not hand-authored passing JSON. They require real `test2json` root/leaf RUN/PASS,
nested `personal/leaf` plus `personal` without accidental `personal#01`, a
slash-named `team/leaf` without an invented `team` PASS, and genuine Go duplicate
names `duplicate`/`duplicate#01`. Actual failing and skipped child assertions fail
the wrapper and cannot satisfy leaf manifests. Covered body blocks match direct
execution, with separate child and parent counter files in the forwarded
`-test.gocoverdir`. The tests are imported by the standard
`bots_acceptance_driver_test.py` gate and can also run independently:

```sh
python3 -B -m unittest discover -s tests/e2eboot -p bot_isolated_workflow_acceptance_test.py -v
```

Fresh scoped source evidence: three subprocess self-tests passed (exit 0).
The actual full `TestBotConfiguredProtocolAdmissionHTTP` matrix was additionally
run directly and through isolation using one covered daemon test binary.
Both commands exited 0 and passed the unchanged controller manifest's root plus
all seven exact retained leaves (8 qualified identities, no driver errors).
Both executions covered exactly the same **517 daemon blocks**; direct execution
wrote one counter file and isolated execution wrote two. Raw JSONL and merged
coverage profiles are retained at
`/var/folders/25/vdpvwgcn3l339t_2pkd70dmm0000gn/T/astonish-isolated-evidence-wpy1l_wy/`.
This scoped comparison does not certify other matrices, an integrated acceptance
report, paid providers, user runtime, or deployment. Diagnostic output from child
logs is not promoted into separately test-bound parent marker evidence.

The standard driver suite ran 192 tests with one unrelated source-inventory
failure: `test_chat_consolidation_manifests_are_real_and_documented` could not
find `TestBotPreparedPlanAnnouncementResume` in its collected source. The three
new tests also passed through the standard suite's import independently (exit 0);
this evidence does not claim a clean full driver gate. Full output is retained at
`/tmp/astonish-isolated-driver-selftests.log`.


## Reduced canonical contract matrices — current source

Strict selectors require the actual retained leaves, not obsolete Cartesian
products. `TestBotAgentLearningHTTPAcceptance` retains capture, draft/fresh reuse,
owner provenance and durable preferences in all four scope/admission combinations;
its complete correction/replacement, one-off/no-op and corrected-reuse tail runs in
personal/interactive. Eligibility retains all six distinct rules distributed across
all four combinations. Learning rejection keeps malformed-schema and no-skill HTTP
representatives in all four combinations; `TestBotAgentLearningRejectionServiceContracts`
requires missing evidence, evidence bounds and unsupported owner quotes against the
actual request-scoped service during one live controlled attempt. The latter proves
transport-independent validation and unchanged work, not three extra HTTP journeys.
`TestBotAgentOptionalWorkSchemaContracts` requires each of `bot_work_read`,
`bot_work_update`, `bot_evidence_read`, and `bot_check_work` through the real runnable
or deferred bridge; both admission modes retain `bot_work_update` HTTP recovery.
Every direct contract leaf is mandatory alongside the transport suites in
`employee_http_acceptance.py`; missing or skipped evidence fails the learning gate.

Work review retains all eight distinct personal protocol cases, with team repair
and malformed-review publication. Legacy skill runtime retains all nine personal
cases (including method learning and learning rejection), with team accepted draft
and malformed draft. Shared policy cases are no longer duplicated per tenant;
scoped transport and publication remain covered in both repositories.

Content policy retains all twelve personal scenarios plus `team/repair-ai` for
scoped repair/publication. `TestBotConfiguredProtocolAdmissionHTTP` requires seven
leaves: personal Studio; personal/team interactive and scheduled MCP exact resume;
personal scheduled search pending-only and MCP stale-config denial. The separate
`TestBotConfiguredProtocolPolicyBoundaries` gate requires MCP and search classifier
leaves, exact grants, argument/target drift and stale prepared configuration with
zero transport. This is classifier/policy evidence, not HTTP consumption/replay;
both scopes retain the real MCP transport, owner revoke/restore and no-replay journey.
Historical nine-leaf inventories below remain historical, not the current manifest.

`TestBotChatConfiguredAdmissionPolicyMatrix` separately requires personal/team
scope parents and each `write_file`, `read_file`, `shell_command`, and `run_flow`
leaf. Production classifier, run policy and live guard checks use a persisted-read
store double: exact approval, argument drift, consumed approval, stale fence and
foreign actor checks are guard evidence, not HTTP dispatch or grant consumption.
The production mandate resolver retains shell/flow ceiling denial. The seven
admitted HTTP rows retain actual shell approval/continuation in both interactive
scopes and actual file/read/shell/flow results in personal Studio and both autonomous
scopes; continuous-read rows are unchanged. These strict subsets do not establish
three-mode full capability parity.

Process admission retains all 28 rows. Helpers may be reused but owned PTYs and
row call/result/error state are reset and reaped between rows; foreign managers are
created only for namespace-denial rows. No production process manager is borrowed.
Synchronous scheduling retains plain `crash_private_capture` in both scopes.
`TestEmployeeOriginalAuthorityExpiryContract/<personal|team>/original_expiry`
now owns the original-mandate-expiry contract independently of the synchronous
scenario loop. Its real HTTP/private-capture seed retains the running production-TTL
lease and an original four-second mandate. The copied closed store freezes observation
time, denies that same mandate at its exact expiry, rejects a cancelled source commit
and premature lease recovery, then reopens SQL and recovers at the original lease
expiry without schedule activation, final Home speech, model replay or quota changes.
`TestEmployeeOriginalAuthorityExpiryFrozenClockNegativeControl` simulates a three-second
setup against a two-second authority and contrasts wall-progressing rejection with
frozen-clock validity, then checks the exact expiry boundary without sleeping.
Both tests and both scope/expiry leaves are mandatory in Employee contracts and delivery
manifests; missing evidence is rejected. This is controlled source-level evidence,
not a deployed-daemon or wall-timer supervisor proof. The
five later crash boundaries are owned by `TestEmployeeScheduleArtifactCrashRecoveryHTTP`
at `<personal|team>/<boundary>`: `crash_before_coordinate`,
`crash_applied_before_presentation`, `crash_schedule_committed`,
`crash_presentation_started`, `crash_presentation_settled`.
`TestEmployeeScheduleArtifactChangedJobExpiryHTTP` retains
`<personal|team>/<crash_applied_before_presentation|crash_schedule_committed>/<next_run_advanced|owner_disabled_updated>`.
Each matrix performs one real HTTP/private-worker/source-commit seed journey per
scope, then executes each boundary's production durable APIs on isolated exact-byte
copies of the closed SQL/retained Home fixture. No row's PASS is synthesized from
seed success. Each retained leaf still checks close/reopen/Poll, original authority,
quota and no replay, plus immutable artifact publication/retry/scoped HTTP download.
Root-scoped snapshot copying rejects nonregular source entries and confines reads
and writes to test-owned roots. Test clocks advance past the original short issued
TTL, without changing stored authority. This is controlled source-level evidence,
not abrupt process death, production backup, deployed-daemon or live-provider proof.
No duplicate plain crash paths were present in the Python manifests. Historical
completed reports below do not certify this new fixture or its redistributed paths;
a fresh exact-leaf run is required.

## Process-isolated workflow execution — current source

Schedule admission, synchronous dispatch, artifact crash/expiry, uncertain-effect
restart/crash and recovered-cleanup workflow parents call `runIsolatedBotWorkflow`
before creating fixtures or changing clocks/transports. Parallel parents execute
only their exact top-level test in separate copies of the current test executable;
nested fixture helpers and the deliberate crash-handshake worker remain unchanged.
Original authority TTLs, safety assertions and scenario inventories are not relaxed.

Successful child subtest paths are replayed only after a zero child exit and an
observed child PASS for every replayed result, retaining Go JSONL acceptance leaves.
The helper forwards the active `-test.gocoverdir`, so successful workflow subprocess
coverage contributes to the parent `go test -coverprofile` rather than silently
reporting only orchestration coverage. Deliberately killed crash-handshake processes
still cannot supply a normal-exit coverage receipt. This is controlled fixture
concurrency, not proof of deployed-daemon parallelism or real-provider performance.

## API process-isolated workflows — current source (2026-11-29)

The API now isolates **36 top-level workflows** before fixture creation or
process-global clock, model, transport and registry mutation. The external
`api_test` helper (`pkg/api/bot_isolated_workflow_test.go`) and internal `api`
helper (`pkg/api/bot_isolated_internal_workflow_test.go`) both use the exact-root
`ASTONISH_TEST_ISOLATED_API_BOT_WORKFLOW` guard. Parents call `t.Parallel()`;
only the matching child runs the original assertions. Children inherit the
remaining parent deadline, active `-test.gocoverdir` and `-test.short` intent;
each parent invocation executes its selected matrix once, including `-count=N`.
No authority TTL, quota, scenario inventory or acceptance gate policy is relaxed.

The current isolated root inventory is:

- Runtime/delivery: `TestBotEmployeeExplicitFileHTTP`,
  `TestBotRuntimeHTTPAcceptance`, `TestBotChatFirstConversationHTTPAcceptance`,
  `TestBotMandateRuntimeHTTPAcceptance`, `TestBotAgentContinuityHTTPAcceptance`,
  `TestBotNotifications`, `TestBotAgentDeliveryHTTPAcceptance`,
  `TestBotHomeDeliveryComposedHTTPAcceptance`.
- Progress/health: `TestBotProgressLifecycleHTTP`, `TestBotProgressRestartHTTP`,
  `TestBotProgressDeleteHTTP`, `TestBotProgressStateSSE`,
  `TestBotProgressEmployeeHTTP`, `TestBotProgressMandateTwelveReadProfile`,
  `TestBotProgressRecoveryHTTP`, `TestBotProgressSynthesisReceiptHTTP`,
  `TestBotProgressSixHourClockAcceptance`, `TestBotGenerationHealthHTTPQuick`,
  `TestBotGenerationHealthHTTPStops`, `TestBotEventsHTTPAcceptance`.
- Title/inquiry: `TestBotTitleSchedulingFollowupLatestInputHTTP`,
  `TestBotTitleMandateAcknowledgementHomeHTTP`, `TestBotEmployeeObjectiveInquiryHTTP`,
  `TestBotTitleConfirmationStateHTTPAcceptance`, `TestBotRunStateHTTPAcceptance`,
  `TestBotTitleAnswerAuthorityHTTPRegression`,
  `TestBotTitleConfirmedLaterQuestionContinuation`.
- Skills/private workers/publication: `TestBotReviewedSkillFailurePublicationHTTPReopen`,
  `TestBotSkillStorageHTTPAcceptance`, `TestBotSkillRecoveryHTTPAcceptance`,
  `TestBotBlockedExplanationPublicationHTTP`, `TestBotSynthesisRecoveryHTTP`,
  `TestEmployeePrivateChatHTTPAcceptance`, `TestEmployeePrivateConfiguredMCPHTTP`,
  `TestEmployeePresentationHTTPAcceptance`, `TestBotDatabaseScheduledOccurrenceHTTP`.

`TestBotProgressProcessRestartAcceptance` is separate: its existing stage children
already own global fixtures; only its subprocess/listener orchestrator becomes
parallel. This is not a 37th helper-isolated root or a replacement for its actual
process-restart assertions.

### Exact paths, coverage and evidence limits

API replay has the same strict observed RUN/PASS contract as daemon replay above:
zero child exit and a matching PASS for every observed RUN are required before
parent leaves are emitted. FAIL, SKIP, missing, duplicate and malformed results
cannot satisfy a leaf manifest. Replay preserves a nested `personal/leaf` and its
actually executed `personal` parent, a slash-named `team/leaf` **without inventing
`team`**, and actual duplicate names `duplicate`/`duplicate#01` without accidental
`personal#01`. Parent replay acknowledges the completed child assertions; it is
not a second HTTP execution.

`bot_api_isolated_workflow_acceptance_test.py` uses each actual API helper in an
owned temporary covered Go module. Its three checks per helper cover exact Go
`test2json` identities, real child failure/skip rejection and equality of nonzero
body-block coverage between direct and isolated execution. Direct execution has
its own counters; isolated execution forwards the same coverage directory and
retains separate child/parent counters. Both API classes are imported under
unique names by `bots_acceptance_driver_test.py`, alongside the daemon class, so
standard discovery includes all six API checks without overwriting daemon tests.
They can also run independently:

```sh
python3 -B -m unittest discover -s tests/e2eboot -p bot_api_isolated_workflow_acceptance_test.py -v
```

Coverage forwarding does not prove complete API package coverage, unchanged
coverage for all 36 real workflows, or a completed integrated acceptance report.
Child diagnostics are retained as parent logs, **not separately child-test-bound
marker evidence**; strict marker gates must still obtain their required attribution.
Normal-exit receipts cannot be inferred from deliberately killed stage/crash
workers. This is controlled source-test concurrency, not deployment, physical
sandbox, paid-provider quality or the user's live daemon evidence.

### Housekeeping and timing accounting

The six real-helper API checks were reported passing before this documentation
and import-registration work; they are not rerun merely to add the imports.
Fresh focused validation passed: standard-module discovery finds three daemon,
three external API and three internal API subprocess checks without running them;
both relevant Python files compile; the documented inventory matches all 36
current helper call sites; three scoped manifest checks pass (exit 0).
The separate consolidation source-inventory check still fails on missing
`TestBotPreparedPlanAnnouncementResume`, the previously recorded unrelated
baseline failure. That failure is retained, not repaired or waived, and this is
not a clean full driver-gate claim. Earlier daemon comparisons and dated
full-suite failures above remain historical receipts, not current API acceptance claims.
Temporary modules, binaries, JSONL and coverage belong to their test-owned roots;
no production configuration, database, Bot or daemon is changed, and no commit
or deployment is performed here.

Keep build/compile time, Python self-test time, source-test subprocess wall time
and physical runtime/provider latency separate. The helper's completion log is
elapsed child launch/execution/collection time; it is neither isolated model
latency nor deployed-daemon throughput. Concurrent parent durations must not be
summed or compared with serial wall time to manufacture a performance receipt.
No API timing improvement or integrated PASS is claimed by this source inventory.

## Fast replacement acceptance mapping — current source

The canonical controller inventory redistributes Employee operations without dropping
required decisions: `TestBotEmployeeOperationsHTTPAcceptance` owns eight HTTP leaves
`<personal|team>/<goal|task_once|priority_pause|memory_deny>`.
`TestEmployeeGoalExceptionDecisionContract` owns six repository decision leaves
`<personal|team>/<deny|approve|expiry>`, including stale-revision rejection and exact
operation state preservation. `TestPausedGoalCaptureRequiresCompletionCriteria`
retains both scope leaves for paused goal capture. These repository contracts are
mandatory independently of the HTTP rows; they do not claim daemon/model dispatch.

`TestBotConfiguredSearchOwnerResumeHTTP` owns exactly seven durable worker leaves:
`personal`, `team`, `personal/credential-drift`, and both scopes' respective
`dispatch-credential-drift` and `extra-tool-drift`. The separate
`controller-launcher` gate requires the actual source symbol
`TestBotSharedSearchTargetDriftContract/<model|provider|credential>` (not
`TestBotSharedSearchTargetContract`). It exercises the shared executable target
boundary without repeating worker bootstrap; it does not replace durable checkpoint
restoration. The Employee contracts/delivery manifests also require these exact
replacement and retained search leaves. Missing or skipped parent/leaf evidence fails
even when the other journeys pass. Guard-matrix requirements above and continuous
HTTP rows remain unchanged; historical completed receipts do not attest this mapping.

## Objective-owned employee acceptance tier — current source

`--stage employee --employee-phase contracts|dispatch|delivery|latency|presentation|all`
collects fresh exact package/parent/subcase Go JSONL, current build/source hashes,
actual build commands, retained candidate/node binaries and built Studio assets.
Required local Docker image/layers, executable Chrome and native PTY are not
optional: missing prerequisites, skips, malformed JSON, absent subcase passes,
nonzero commands and source drift block/fail the tier. The driver never reads
production configuration/DB or connects to port 9393; HTTP workers and scopes
are owned disposable test fixtures. Controlled models establish wiring and
safety, not autonomous paid-model quality or real-provider latency.

The complete `all` tier now requires the exact
`TestBotEmployeeObjectiveInquiryHTTP/personal|team/adequate-first=false|true`
observations: ordinary Chat and Bot use the same actual configured Perplexity
provider implementation, source bodies and final answer, with three reads/four
model calls for adaptive research or one read/two model calls for adequate-first.
The driver requires package/subcase-bound `ordinary-chat-compared=true`,
`shared-configured-provider=true` and `final-source-body-equal=true` diagnostics
and exact counters, not a separate parity fixture's PASS.
`TestBotSharedResearchAdvertisedSchema/live-six|live-eight` must also emit exact
historical-envelope/original-digest markers and SQL 36263/36268 provenance for
both verbatim Apple queries with effective maximum five. Missing, spoofed or
wrong-package/test diagnostics fail. Authority and cold event/history HTTP
acceptance are mandatory. A source-defined manifest or started job is still
not completed evidence; a fresh integrated run must finish with unchanged source.

Physical Docker timing and Studio/native PTY restoration are distinct from
adapter/unit fixtures. Live Kubernetes/PostgreSQL and paid-provider quality,
latency and deployment remain **UNVERIFIED, NOT PASS** in this employee tier.
Older consolidation/release receipts below are historical and do not certify
the objective-owned employee change. No rollout or existing Bot replay occurred.

### Employee audit checkpoint — 2026-11-23

The current driver self-tests executed **175 tests, exit 0** (`python3 -B -m
unittest discover -s tests/e2eboot -p bots_acceptance_driver_test.py`); the printed
BLOCKED/error examples are intentional negative fixtures, not acceptance failures.
An initial `git diff --check` exited 0; a subsequent check exited 128 with
`short read while indexing pkg/daemon/bot_skill_schedule_http_test.go`, so current
source stability is not established. These checks do not certify the integrated journey.
The explicit integrated run `/tmp/bot-employee-final-explicit-all.log` is still
in flight and its report `/tmp/bot-employee-final-explicit-report.json` has not yet
been emitted. No completed employee PASS is claimed. Source changes during that
run require a fresh stable-source rerun regardless of individual passing gates.

The physical latency batch already exceeds a ten-minute plan recorder window:
its retained all-mode personal/team parent took 442.54 seconds and the delegated
personal subcase took 139.77 seconds, before the other mandatory Docker tests.
Do not shorten fixtures, loosen the 5s/15s bounds, waive subcases, or promote a
started process to fit the recorder. Historical completed-evidence validation
accepts `chat-consolidation`/phase-6 reports only; it cannot seal `employee-v1`.
A short employee verifier would need its own strict current-manifest/raw-marker,
source/build/artifact hash and directly observed zero-exit validation before use.


## Current consolidation evidence — 2026-11-23

The revision-12 plan records **phase 6 complete at sequence 485**, strict receipt
`f2577352711339b7e2fd30b552da5f98318693f99aa935ffc764d1bb7eebd41e`.
Phases through storage/file-first have recorded local verification; **final
integrated acceptance remains pending**. This supersedes the previous in-flight
phase-6 status, not historical receipts or captured failures.

Fresh quality evidence supplied for this update: scoped Go suite **exit 0** at
`/tmp/bot-release-go-final.jsonl`, scoped lint **exit 0** at
`/tmp/bot-release-lint-retry.log`. Tests were not rerun for documentation.
Final baseline and combined `all` runs are in flight, targeting
`/tmp/bot-final-baseline.json` and `/tmp/bot-final-all.json`; neither their names
nor started processes establish a final PASS.

- Ordinary Chat, interactive Bot and scheduled/autonomous Bot share runtime,
  catalog and ordinary dispatch with scoped configured capabilities. Bot hooks
  retain authorization, accounting, interaction and immutable publication;
  catalog parity is not permission or paid-provider quality certification.
- Compiled storage removes overlay-Python dependence. Crash reclamation requires
  exclusive root-lifetime and `.workspace-lock` authority. Revision cleanup uses
  exactly `tasks/<task>/.revisions/.revision-stage-<canonical-UUID>`. Historical
  `stage-UUID` publication IDs, selected revisions and receipts are preserved, not
  inferred disposable from missing receipts, age, PID or staged bytes. Links,
  special files and cross-mount lookups fail closed; uncertain effects are not replayed.
- Shared terminal/delegate bookkeeping is joined before return. Canonical Chat
  presentation supplies Bot live/history/reconnect and Studio/PTY, retaining
  separate Bot lifecycle controls. Local fixtures are not the user's live daemon.
- SQL reconciliation performance is **report-only** diagnostic evidence; it does
  not waive read-count checks or relax the controlled **15-second** delivery limit.

Docker/SQLite and disposable Linux fixtures do not establish live PVC/PostgreSQL
validation. Kubernetes adapter/helper fixtures are **mocked, NONPHYSICAL**.
Live Kubernetes/PostgreSQL remain **user-requested DEFERRED, NOT PASS** in the
explicit local-deferred profile. Paid-provider replay, live judgment/quality and
rollout remain unverified/unapproved. This documentation changes no production
code, driver, plan, user daemon/Bot, deployment or historical capture.

Dated checkpoints and receipts below are **historical evidence** unless explicitly
referenced above. Preserve original baseline captures and failed receipts; never
recapture or rewrite history to manufacture acceptance.

## Mailbox-fixed local verification — 2026-11-22 (historical evidence)

This update supersedes the older mailbox/schema-permission blocker and failed
local fixture descriptions below. Those completed historical receipts are retained
as failures, not rewritten as successes. The user separately authorized the
optional personal-settings `bot_email` Ent field and matching personal-only
regeneration/SQLite migration fixture. The change stores scoped configuration and
credential references, not secrets or mailbox content. No production migration or
deployment is established by these fixture results.

The existing owned runtime process `63dad058` completed with **exit 2/BLOCKED**:
`python3 -B tests/e2eboot/bots_acceptance_driver.py --stage chat-consolidation --phase runtime --defer-kubernetes-postgresql`.
`/tmp/mailbox-fixed-runtime.log` records its report at
`/var/folders/25/vdpvwgcn3l339t_2pkd70dmm0000gn/T/astonish-chat-consolidation-lpkw9uxr/report.json`.
Elapsed time is **163.442s**. All **13 implemented NONPHYSICAL tiers**, **507/507**
exact required identities, PASS with no gate errors; construction is **316/316**.
The report's four runtime requirements remain BLOCKED because runtime-only
collection does not contain the mandatory controller tiers and physical Docker
lifecycle evidence. “Required tier missing or duplicated” / “exact scenario log
unavailable” in these cross-phase rows is absent collection evidence, not a Go
failure or another personal-mailbox implementation failure.

Live Kubernetes/PostgreSQL is **DEFERRED, user-requested, NOT PASS**, only in the
explicit `local-deferred-kubernetes-postgresql` profile. Docker and fresh combined
cross-phase acceptance are not waived. A scoped command does not close full
acceptance. The loaded revision-7 plan still records the older strict runtime /
controller command and schema boundary; this document does not revise that plan,
run a verifier on its behalf, or mark its phase complete. The separate
`pkg/agent` `FinishDelegate` terminal-task lock-release correction has reported
source-test evidence, not a claim about the user's live runtime.

Bounded driver selftests after mailbox generation:
`python3 -B -m unittest discover -s tests/e2eboot -p bots_acceptance_driver_test.py`
passed **144/144**, **8.295s**, exit **0**, process `c70a586d`,
`/tmp/mailbox-evidence-selftests.log`. Printed EVIDENCE FAILURE/BLOCKED lines after
`OK` are intentional selftest negative fixtures, not a failed live acceptance run.
No gate, production code, schema, PLAN.md, paid provider, user daemon or cluster
was changed by this evidence collection; the existing runtime/controller commands
were not duplicated.

The existing owned controller process `3228e413` completed, recovered through
`process_read` rather than rerun: **`CONTROLLER_EXIT=2`**, **BLOCKED**, **429.568s**.
Command:
`python3 -B tests/e2eboot/bots_acceptance_driver.py --stage chat-consolidation --phase controller --defer-kubernetes-postgresql`.
`/tmp/mailbox-fixed-controller.log` records the fresh report at
`/var/folders/25/vdpvwgcn3l339t_2pkd70dmm0000gn/T/astonish-chat-consolidation-rmzqz9r9/report.json`.

| Implemented controller tier | Exact required identities | Gate elapsed |
| --- | --- | --- |
| `controller-api` | **74/74 PASS** | 48.916s |
| `controller-personal-mailbox` | **1/1 PASS** | 7.856s |
| `controller-daemon` | **185/185 PASS** | 269.958s |
| `controller-store` | **325/325 PASS** | 102.788s |

Total **585/585 PASS**, zero Go test/package failures and zero implemented-gate
errors. The five previously failed required identities now all PASS:
`TestPersonalSettingsBotEmailRoundTripScopeAndClear`,
`TestBotConfiguredServiceAdmissionHTTP` and
`TestBotConfiguredServiceAdmissionHTTP/email/personal/{studio,interactive,scheduled-exact-resume}`.
`TestBotUncertainEffectCrashHTTPNoReplay` passed personal **60.94s**, team
**61.13s**, parent **122.07s**; the separate restart/no-replay parent passed **2.51s**.
These are NONPHYSICAL controlled HTTP/store receipts, not paid-provider replay.

Three physical Docker tiers (`controller-docker`, `controller-docker-allmode`,
`controller-docker-delegate`) are **BLOCKED before execution**, **0/3** required
identities each, `prerequisites_verified=false`, no owned physical log. Exact
missing inputs are `ASTONISH_TEST_DOCKER=1`, explicit test-owned source-built
`ASTONISH_SANDBOX_IMAGE` (no automatic pull/build), and absolute existing
`ASTONISH_BOT_HOME_TEST_LAYERS`. Physical `controller-kubernetes-home` is
**DEFERRED 0/9, NOT PASS** under the explicit user profile. All four controller
requirement rows remain BLOCKED: Docker all-mode/delegate/team/cold receipts,
`storage-docker-backup-cli`, and runtime tiers absent from this controller-only
collection remain necessary. Both completed command reports stay unchanged;
separate phase reports are not silently merged into full acceptance.

Post-documentation selftests again passed **144/144**, **14.960s**, exit **0**,
process `59f7c7d5`, `/tmp/mailbox-evidence-selftests-docs.log`. Scoped
`git diff --check -- docs/architecture/bot-runtime-evidence.md` passed. No phase
completion is claimed: fresh combined acceptance/physical Docker and the loaded
older-plan verification constraint remain, while live Kubernetes/PostgreSQL is
explicitly deferred rather than passed.


## User-requested infrastructure deferral — current local profile

The user explicitly deferred live Kubernetes and PostgreSQL validation to later
user testing. Select this scope explicitly; ordinary default commands retain the
strict infrastructure requirements and historical receipts below are not rewritten.

```sh
python3 -B tests/e2eboot/bots_acceptance_driver.py --stage chat-consolidation --phase runtime --defer-kubernetes-postgresql
python3 -B tests/e2eboot/bots_acceptance_driver.py --stage chat-consolidation --phase controller --defer-kubernetes-postgresql
python3 -B tests/e2eboot/bots_acceptance_driver.py --stage file-first --defer-kubernetes-postgresql
```

The boolean `--defer-kubernetes-postgresql` is valid only for `--stage file-first`
or `--stage chat-consolidation --phase {baseline,runtime,storage,controller,events,clients,all}`;
`--report PATH` remains available. Reports identify the
`local-deferred-kubernetes-postgresql` acceptance profile. Physical
`controller-kubernetes-home` / file-first `kubernetes-home` and `postgres` tiers,
their mapped dependencies/scenarios, and physical-only `storage-live-kubernetes`
are **DEFERRED**, **user-requested**, **NOT PASS**, and nonblocking for this local
profile. No Kubernetes probe, DSN requirement, or live integration subprocess is
performed for those exclusions. `controller-cold-cross-backend` becomes Docker-only
for this profile; its Kubernetes/PostgreSQL portion remains explicitly deferred.

All dependency-free mocked/helper tests remain mandatory, including
`runtime-kubernetes-bootstrap`, `controller-store` PostgreSQL-shaped fixtures and
`storage-kubernetes-adapter-fixture`. Their names are not a reason to exclude them.
Local subprocesses receive no DSN, KUBECONFIG, or ambient PostgreSQL routing.
Docker, performance limits, UI/PTY, configured tools, fresh authority and mailbox
persistence are **not waived**. Exit 0 requires every remaining mandatory gate to
PASS and no other unresolved acceptance requirement. Existing `all` full-phase
blockers remain blockers; the option does not manufacture missing baseline,
events or clients full-acceptance evidence. A scoped PASS is not full infrastructure
validation; deferred records never become PASS evidence.


## Historical final local closure receipts — 2026-11-22

The consolidation progress at the top is current; mailbox-fixed verification is
retained as a historical receipt. This section retains older completed commands
and their failures for audit; “final” in artifact names does not make those
receipts current acceptance or a remaining schema permission ask.

Current source accounting supersedes earlier unfinished-harness and runtime
fixture failure descriptions below; historical receipts remain historical.
Cold PostgreSQL public import is wired via `retainedHomePublicRestore`,
`newRetainedHomeRestoreSQL` and `retainedHomeRestoreOwner`. Its seven exact safety
helper parents listed in `docs/bot-runtime-evidence.md` are mandatory in the full
35-identity NONPHYSICAL `runtime-kubernetes-bootstrap` tier, in addition to full
store and live scenario evidence. Actual PVC-loop leaves are `#00`/`#01`, not
invented PVC labels. No compile-only receipt establishes physical success.

<!-- final-local-receipts -->

Final sanitized runtime command ran **once**, with no Docker/Kubernetes/provider
inputs: `python3 -B tests/e2eboot/bots_acceptance_driver.py --stage chat-consolidation --phase runtime --report /tmp/final-local-runtime.json`.
It exited **1/FAIL**, **139.265s**, because the old helper manifest guessed two PVC
leaf names. There was **no Go test/package failure**: construction passed all
**316/316** required identities, and all other runtime tiers passed. Corrected
actual helper identity revalidation of that same completed owned JSONL is
**35/35 PASS** with package PASS and unchanged command, recorded separately in
`/tmp/final-local-bootstrap-revalidation.json`; the original FAIL report is not
rewritten and this is not a new full-gate receipt. Required runtime identities
total **507**, including the corrected 35 helper identities. Cross-phase and
physical dependencies still prevent complete acceptance.

Tagged helper safety execution `/tmp/final-local-retained-helpers.jsonl` exited
**0**; tagged live-package compilation `/tmp/final-local-tagged-compile.jsonl`
exited **0** with **zero** selected physical test runs. Commands used `-tags=e2e
-count=1 -p 1 -timeout=15m`, respectively `./tests/e2eboot -run '^TestRetainedHome'`
and `./tests/e2e/bots -run '^$'`. These are NONPHYSICAL only. Final driver selftests
`/tmp/final-local-selftests-complete.log` passed **136/136**, **6.362s**, exit **0**.
Initial stale stub/manifest/accounting selftest failures were corrected, not
waived; final scoped four-file `git diff --check` passed.

Current exact-manifest revalidation of all completed owned runtime logs is
**507/507 PASS**, **13 tiers**, `/tmp/final-local-runtime-revalidation.json`;
this is NONPHYSICAL revalidation, not a rerun or full-gate acceptance. Full driver
selftests after documentation updates again passed **136/136**, **13.549s**,
exit **0**, `/tmp/final-local-selftests-docs-final.log`.

<!-- final-controller-receipts -->

Final sanitized full controller command ran **once**:
`python3 -B tests/e2eboot/bots_acceptance_driver.py --stage chat-consolidation --phase controller --report /tmp/final-local-controller.json`.
It exited **1/FAIL**, **398.024s**. Exact owned logs are in
`/var/folders/25/vdpvwgcn3l339t_2pkd70dmm0000gn/T/astonish-chat-consolidation-24fyjix6`.
API **74/74 PASS**, full store **325/325 PASS**, daemon **181/185** required
identities passed but package FAIL, mailbox **0/1 FAIL**: **580/585** implemented
nonphysical required identities passed. The exact five failed required identities
are `TestPersonalSettingsBotEmailRoundTripScopeAndClear`,
`TestBotConfiguredServiceAdmissionHTTP` and
`TestBotConfiguredServiceAdmissionHTTP/email/personal/{studio,interactive,scheduled-exact-resume}`.
Mailbox save/read reports `personal_settings_bot_email_test.go:34: personal mailbox
config silently dropped` and `BotEmail:<nil>`; service leaves report
`bot_configured_service_admission_test.go:56: personal mailbox persistence
prerequisite failed (credential reference only)`. No other local Go failure was
observed. Both `TestBotUncertainEffectCrashHTTPNoReplay/{personal,team}` passed
(**61.11s**, **61.09s**; parent **122.20s**). Three Docker tiers and the nine-identity
live Kubernetes tier are BLOCKED before execution with no log/probe and
`prerequisites_verified=false`, not skipped PASS.

The decision inventory recorded for that historical failed run was optional
`bot_email` Ent column plus matching generated/migration fixture authorization,
twelve dedicated Kubernetes/PostgreSQL inputs and explicit Docker physical inputs.
The mailbox authorization was subsequently granted and exercised; its current
PASS evidence is recorded above. Kubernetes/PostgreSQL is now user-deferred in the
explicit local profile, NOT PASS; Docker and fresh combined exact acceptance remain
mandatory. The historical BLOCKED receipt was not converted to completion, and no
production migration, paid replay or user-daemon operation was performed.

Final post-controller documentation/accounting check:
`/tmp/final-local-selftests-final-closure.log` **136/136 PASS**, **6.533s**,
exit **0**; scoped four-file `git diff --check` exit **0**. Exact completed
controller JSONL audit found the five expected failed identities, **zero unexpected
failed tests**, and all four physical tiers blocked before execution.

## Owner HTTP plan consent and current phase 4 inventory — 2026-11-22
<!-- owner-consent-phase4-start -->

This is bounded NONPHYSICAL evidence, not completed phase 4. This current inventory
supersedes the historical closure/accounting sections below; their earlier receipts
remain historical, not rewritten as fresh successes. The mandatory
`controller-daemon` inventory now includes `TestBotOwnerPlanConsentHTTP` from
`pkg/daemon/bot_prepared_plan_admission_http_test.go`: its actual parent and
`personal`/`team` leaves, not fabricated denial-case subtests. The same-origin
completed normal receipt is **15.288s**, race **26.261s**. The HTTP fixture admits
`planMode` durably, waits on the persisted definition, then submits exact
`approvedPlanExecution` plus run/session/plan/revision/sequence identity to
`continue-interactive`. Run/session remain unchanged; fence advances **2 → 4**;
the actual shared shell verifier executes once and `PLAN.md` receives Results.
There are no `SetApproved` shortcuts. Plan ID/revision/sequence mismatch and
stale/completed consent return **409**; foreign session, missing consent and
conflicting PlanMode return **400**; foreign owner returns **403**. Denied consent
executes no verifier; completed replay starts no additional effects.
`TestBotPreparedPlanAdmissionHTTP` remains a separate mirror-only recovery slice,
not the source of this consent/verifier/Results claim.

The strict inventory also requires `TestBotPlanningOwnerHTTPControls` in
`controller-api` and `TestBotPlanningDurableOwnerMode` in `controller-store`, each
parent plus personal/team leaves. They prove durable mode, explicit false,
noninheritance into a new owner turn, mode-bound idempotency, and malformed/stale/
foreign consent rejection. Client tests
`web/src/api/__tests__/botInteractiveContinuation.test.ts` (explicit planning false
and originating identity) and
`web/src/components/bots/__tests__/BotContinueInteractive.test.tsx` (explicit click,
stable key/current revision, disabled read-only/closed/error state, scope-change
and late-receipt guards) remain client contract fixtures, **not built UI proof**.
Every new mandatory parent/leaf rejects missing, skipped, wrong-package,
unfinished or failed evidence and absent package PASS. The exact nine required
identities (no invented per-denial subtests) are:

- `controller-daemon`: `TestBotOwnerPlanConsentHTTP`,
  `TestBotOwnerPlanConsentHTTP/personal`, `TestBotOwnerPlanConsentHTTP/team`.
- `controller-api`: `TestBotPlanningOwnerHTTPControls`,
  `TestBotPlanningOwnerHTTPControls/personal`, `TestBotPlanningOwnerHTTPControls/team`.
- `controller-store`: `TestBotPlanningDurableOwnerMode`,
  `TestBotPlanningDurableOwnerMode/personal`, `TestBotPlanningDurableOwnerMode/team`.

No production source, schema, user daemon, paid provider or physical backend is
changed by this refresh.

### Finite current closure table

Exactly the existing eight runtime/controller IDs are retained. Source mappings
are now present for all four live Kubernetes controller scenarios, including full
public PostgreSQL cold restore. No obsolete missing-harness/stub reason remains;
source presence and helper tests are not live proof. Requirement accounting checks
approved parents and all existing tier/subcase manifests with fresh command/log/
package and prerequisite evidence. Cross-phase dependencies require a fresh
combined collection: runtime-only evidence cannot close controller dependencies.
Both `controller-cold-cross-backend` and `storage-offline-backup-restore` require
the entire `runtime-kubernetes-bootstrap` and `controller-store` tiers, including
seven exact new restore safety helper parents and the existing 58 restore/routing/
cleanup library identities. These are NONPHYSICAL prerequisites. Dedicated
Kubernetes/disposable PostgreSQL and fresh Docker inputs and receipts remain
required. The existing storage ID is not a ninth runtime/controller requirement.
This architecture document remains authoritative; `docs/bot-runtime-evidence.md`
retains its separate historical receipts and synchronized dependency summary.

| Current requirement ID | Current mapped evidence tiers | Finite outstanding case | Status |
| --- | --- | --- | --- |
| `three-mode-capability-parity` | `runtime-construction`, `controller-daemon`, `controller-personal-mailbox`, `runtime-captured-drill-tools`, `runtime-prepared-plan` | Configured process/file/browser/search/MCP/A2A/drill/team-email execution, flow and prepared plan lifecycle are implemented; owner HTTP consent/verifier/Results is wired. Mailbox persistence and all three dependent personal email leaves now PASS in the mailbox-fixed owned controller collection; the previous observed mailbox failure below is historical. Require fresh complete combined tiers, not isolated successes. | BLOCKED |
| `runtime-authority-matrix` | `runtime-live-authority`, `runtime-construction`, `controller-store`, `controller-daemon`, `controller-api`, `runtime-prepared-plan` | Implemented fresh discovery/membership, renewed/expired/replaced lease, cumulative budget, restricted child/flow/drill/verifier, joined cancellation, exact consent and durable crash/no-replay/reconciliation scenarios are mapped. No unconditional unresolved matrix; earlier personal-email daemon failure is fixed in the current owned collection. Require fresh combined evidence. | BLOCKED |
| `runtime-lazy-session-lifecycle` | `controller-docker-allmode`, `controller-docker-delegate`, `controller-kubernetes-home` | INFRA: source-defined live Kubernetes all-mode/delegate question-only lazy compute, original-session reuse and retained eviction/recovery require fresh dedicated physical receipts; Home-only evidence cannot replace these scenarios. | BLOCKED |
| `runtime-production-wiring` | `runtime-http`, `runtime-construction`, `runtime-template-wiring`, `controller-daemon`, `controller-personal-mailbox`, `runtime-trusted-snapshot`, `runtime-prepared-plan` | Shared HTTP composition/template dispatch, borrowed cleanup/no-host-fallback, trusted snapshots and owner plan consent/verifier/Results are implemented. Personal mailbox persistence, full service parent and three dependent personal email leaves now PASS after separately authorized personal-only schema/Ent work; fresh complete combined tiers still mandatory. | BLOCKED |
| `controller-all-mode-no-python` | `controller-docker-allmode`, `controller-docker-delegate`, `controller-kubernetes-home` | INFRA: source-defined live Kubernetes scheduled/continuation/delegate shared-tool default-template no-Python scenarios require fresh physical receipts on both backends; source/compilation is not a pass. | BLOCKED |
| `controller-team-physical` | `controller-docker`, `controller-docker-allmode`, `controller-kubernetes-home` | INFRA: source-defined live Kubernetes team controller/Home lifecycle and exact HTTP downloadable-byte assertions require explicit source-built image, retained layers and dedicated live inputs plus fresh receipts. | BLOCKED |
| `controller-cold-cross-backend` | `runtime-kubernetes-bootstrap`, `controller-store`, `storage-docker-backup-cli`, `controller-docker-allmode`, `controller-kubernetes-home` | Public PostgreSQL ColdBackupRestore now imports fully into an independent owned target, reopens routing and checks paused schedules, fresh Home ownership and stopped exact HTTP bytes. Mandatory exact safety helper/store tiers are NONPHYSICAL. INFRA: fresh Docker/live Kubernetes and disposable PostgreSQL inputs/receipts remain absent. | BLOCKED |
| `controller-authority-matrix` | `runtime-live-authority`, `runtime-construction`, `controller-store`, `controller-daemon`, `controller-api`, `runtime-prepared-plan` | Same approved authority/child/cancellation/exact continuation/crash-no-replay/reconciliation scenario mapping as runtime; completed owner plan consent remains required. Earlier full-daemon personal-email failure is fixed; absent fresh combined cross-phase evidence still blocks closure, not a generic unwired matrix. | BLOCKED |

### Genuine infrastructure dependencies and permission asks

- `controller-personal-mailbox/TestPersonalSettingsBotEmailRoundTripScopeAndClear`
  remains mandatory and now PASS, as do the full service parent and all three
  personal email rows in the mailbox-fixed collection. Optional `bot_email`
  stores configuration/scoped credential references only, never secrets or mailbox
  content. Separate user authorization for the personal-only persistence change
  has been exercised; no further mailbox/schema permission blocker is claimed.
  This evidence-only delegation performed no schema edits or production migration.
- The **twelve** dedicated live Kubernetes inputs are absent in this sanitized
  collection: `KUBECONFIG`, `ASTONISH_E2E_DEDICATED`, `ASTONISH_E2E_BACKEND`,
  `ASTONISH_E2E_SANDBOX_BACKEND`, `ASTONISH_E2E_SANDBOX_NAMESPACE`,
  `ASTONISH_E2E_CONTROL_PLANE_NAMESPACE`, `ASTONISH_E2E_KUBE_CONTEXT`,
  `ASTONISH_E2E_RESOURCE_OWNER`, `ASTONISH_SANDBOX_IMAGE`, `ASTONISH_E2E_HOMES_PVC`,
  `ASTONISH_TEST_DSN`, `ASTONISH_E2E_POSTGRES_INSTANCE`. Need explicit dedicated
  ownership/context, independent Bound RWX claims, test-owned source-built image
  and disposable PostgreSQL plus explicit permission to run test-owned workloads
  and receipt-bound cleanup. No user-resource fallback or cluster probe occurs.
- Fresh Docker evidence needs explicit `ASTONISH_TEST_DOCKER=1`, a source-built
  test-owned image and absolute retained-layer path. Historical passes are not
  injected into current gates. No additional authorized local fixture integration
  is identified in the current finite inventory; physical checks need explicit inputs.
- Paid-provider replay, deployed UI and user-daemon actions are unauthorized and
  unnecessary for this local inventory. Built UI/native PTY proof belongs to its
  existing later phases, not a ninth phase-4 requirement.

### Fresh inventory verification

- Closure dependency documentation correction: **135/135 driver selftests PASS**,
  exit **0**, **6.598s**, `/tmp/closure-doc-dependency-after.log`;
  `python3 -B -m unittest discover -s tests/e2eboot -p bots_acceptance_driver_test.py`.
  Baseline `/tmp/closure-doc-dependency-before.log` reproduced exactly two missing
  `controller-store` row failures (135 tests, 15.882s, exit 1). Both architecture
  closure rows now include that required tier; driver source/tests were unchanged.
  Scoped two-document `git diff --check` passed. This is NONPHYSICAL accounting
  verification only; mailbox schema/Ent FAIL, missing dedicated Kubernetes/PG
  inputs and the cold-harness source owner's unfinished integration remain blocked.

- `/tmp/owner-consent-inventory-targeted.json`: **PASS**, three targeted gates,
  **9/9** exact required parent/scope records; owned JSONL directory
  `/var/folders/25/vdpvwgcn3l339t_2pkd70dmm0000gn/T/owner-consent-exact-49au4fj5`.
  Owner HTTP collection 12.155s, API controls 19.864s, store controls 9.905s;
  commands and exact logs
  are recorded in the report. These fresh records are separate from the supplied
  normal/race receipts and do not certify the unsliced controller gate.
- `/tmp/owner-consent-inventory-client.log`: two current client files, **12 tests
  PASS**, 5.79s. This remains Vitest contract evidence, not built UI acceptance.
- `/tmp/owner-consent-inventory-selftests.log`: **129 tests PASS** after updating
  the fixed expected manifest; initial stale-manifest failure was corrected,
  not suppressed. Final full selftests also PASS: **129 tests**, 14.660s,
  `/tmp/owner-consent-inventory-selftests-final.log`. The three targeted
  `owner_plan_consent` selftests PASS (including the fixed eight-ID/current
  tier accounting and every exact identity's missing/skip/package/failure negatives).
  Scoped `git diff --check` passed.

- Full runtime `/tmp/owner-consent-inventory-runtime.json` exited **1/FAIL**
  in **139.433s**, owned logs
  `/var/folders/25/vdpvwgcn3l339t_2pkd70dmm0000gn/T/astonish-chat-consolidation-dylffzfj`.
  Twelve implemented tiers PASS (**184/184** exact required records); construction
  has **301/316** required PASS records and a failed package. Finite LOCAL failures:
  `TestChatRuntimeCapabilityParityConfiguredProtocols/{personal,team}/autonomous-approved`
  rejects `a2a/a2a_three_mode` outside allowed_tools;
  `TestChatRuntimeCapabilityParityConfiguredServices/{personal,team}/autonomous-bot`
  rejects `run_drill` without exact approval;
  `TestChatRuntimeNestedDrillFences/{personal,team}/autonomous-bot/{none,cancel,lease-revoked,budget}`
  reaches exact-approval denial before its positive/fence assertion. The three
  parents also fail (15 required identities total). These are actionable local
  fixture/authority-binding corrections for their source owners, not a reason to
  broaden production grants, suppress tests or ask for physical infrastructure.
  This fresh failure supersedes older passing subset receipts for current full
  runtime acceptance.

- Full controller `/tmp/owner-consent-inventory-controller.json` exited
  **1/FAIL**, **435.638s**; owned exact logs
  `/var/folders/25/vdpvwgcn3l339t_2pkd70dmm0000gn/T/astonish-chat-consolidation-weok977h`.
  API **74/74 PASS**, store **267/267 PASS**; daemon **181/185** required
  PASS records with a failed package; mandatory personal-mailbox **0/1 FAIL**.
  The finite five failed required identities are the service parent, its three
  personal email leaves and the mailbox round-trip. No further controller
  fixture failure was observed. The four physical tiers are **BLOCKED before
  execution** (three Docker tiers and live Kubernetes), never skipped successes.
  The full runtime/controller shell exited **1**; no exit-2 or package failure
  was suppressed. Implemented nonphysical controller records total **522/527**
  PASS, not a full-gate pass and not physical evidence.

- The fresh unsliced controller collection also reproduced the mandatory personal
  mailbox failure at `personal_settings_bot_email_test.go:34`: **personal mailbox
  config silently dropped**, `BotEmail:<nil>` after save/read. This is a real FAIL,
  not a skipped capability or absent infrastructure. The unsliced service parent
  also fails with all three actual `email/personal/{studio,interactive,scheduled-exact-resume}`
  rows reporting `bot_configured_service_admission_test.go:56: personal mailbox
  persistence prerequisite failed (credential reference only)`. No schema/Ent
  expansion was attempted and the full service parent/personal rows stay required.
  Both actual `TestBotUncertainEffectCrashHTTPNoReplay/{personal,team}` scope
  leaves completed in this collection (61.16s/61.10s); they are bounded
  lost-response/restart/no-replay receipts, not full authority-matrix evidence.
  The owner-consent parent and personal/team leaves also passed here, but a failed
  daemon package cannot satisfy the strict package-PASS gate.

### Evidence-derived accounting correction — 2026-11-22

`consolidation_requirement_evidence` no longer inserts the requirement description
as an unconditional unresolved reason. The four wired capability/production/
authority IDs can PASS only with every mapped full manifest, exact command,
readable JSONL, actual package/parent/subcase run-PASS and verified prerequisites.
The four live Kubernetes controller scenarios above remain explicitly unresolved;
no Home-only receipt or fake adapter can discharge them. Scenario records expose
both their exact-log diagnostics and the full-tier dependency status, so bounded
leaves do not certify a failed package. Mailbox and three personal email failures
remain mandatory, not skipped. Other phases retain their existing obligations.

Verification of this accounting correction: **129 selftests PASS**, 6.031s;
`python3 -B -m unittest discover -s tests/e2eboot -p bots_acceptance_driver_test.py`.
Synthetic complete evidence with no unresolved scenario now passes accounting;
missing/duplicate tiers or IDs, absent/subset records, stale receipts, altered
commands, missing/empty logs, skipped/foreign/unfinished/failed JSONL and missing
package PASS or prerequisite verification reject it. Runtime-only evidence remains
blocked by its controller dependencies. Scoped `git diff --check` passed.

Diagnostic inspection of the existing owner-consent runtime/controller reports
confirmed precise blockers and zero generic unresolved strings for the four
wired IDs. This inspection is **not a new acceptance receipt**, not historical
injection into a fresh gate. The parent's pending runtime collection was not
restarted or duplicated, and known mailbox failures were not pointlessly rerun.
Fresh combined evidence remains required. The following older sections are
historical inventories, not current blocker definitions or new matrices.

<!-- owner-consent-phase4-end -->

## Fixed phase 4 closure checklist and search retry safety — 2026-11-22

This section supersedes the search-restoration failure described in the historical
MCP refresh below; that failure remains recorded, not converted into a pass.
The supplied full `TestBotConfiguredSearchOwnerResumeHTTP` race execution
`c05e84de` exited **0**, `/tmp/astonish-search-closure-race.log` records daemon
**118.232s**. The strict controller now requires its **13 records**: the parent,
`personal`, `team`, and each scope's `model-drift`, `provider-drift`,
`credential-drift`, `dispatch-credential-drift`, `extra-tool-drift`.
The production scheduler, owner HTTP approval/resume, worker claim and configured
loopback provider execute together. Restoring the external target at a **stable
Bot version** preserves the exact saved action/checkpoint and cumulative usage;
denial dispatches nothing and consumes nothing, then a fresh lease executes once.
Extra post-resume tools are denied, consumed/ambiguous actions never become
retryable, results reach tool-less synthesis, and borrowed resources are cleaned.
This is controlled transport evidence, not paid search or physical sandbox proof.
A **changed Bot version** still rejects old authority: the strict store requires
`TestBotApprovalRequeueCurrentAuthority/{personal,team}/changed-version` and
`TestBotApproveContinueAtomic/{personal,team}/changed-version`. External settings
restoration must not be confused with permission to reuse a changed Bot mandate.

The strict API inventory additionally requires unused-target denial/restoration,
ambiguous consumption no-retry, exact continuation (`#00`, `draft_test`), exact
large numbers and MCP same/changed-target binding. Store requires pre-dispatch
denial, fenced/requeue/current-authority, concurrent consumption, atomic
approve/continue, crash recovery and content approval codec/corrupt/reopen evidence,
including all source-defined leaves. Every required parent/leaf has missing,
skip, wrong-package and unfinished negative self-tests. The previously supplied
store/API narrow race checks ran with `-count=2`; fresh full gate results below
are separate evidence rather than promotion of these narrower runs.

### Finite closure table

Existing proven test tiers below refer to the bounded recorded results, not an
assertion that their full requirement is proven. The fresh nonphysical refresh
rechecks the complete implemented inventory; physical historical evidence remains
separately dated. For the search retry subset, denial/restore is actual HTTP
scheduler/worker/provider execution; API-only target and model cases and SQLite
codec/fencing cases retain their respective narrower test boundaries.

Exactly the **eight current runtime/controller IDs** in `CONSOLIDATION_REMAINING`
are listed. Dependencies are the current `CONSOLIDATION_REQUIREMENT_TIERS`, not
new requirements. Passing those implemented slices alone does not discharge the
remaining full journey. Closure means implementing/wiring the stated missing
journey in the driver and obtaining fresh exact evidence; do not add speculative
scopes or remove the unresolved reason just because a subset is green.

<!-- phase4-fixed-closure-start -->
| Current requirement ID | Existing mapped evidence tiers | Exact remaining unmet case / harness | Status |
| --- | --- | --- | --- |
| `three-mode-capability-parity` | `runtime-construction`, `controller-daemon`, `controller-personal-mailbox`, `runtime-captured-drill-tools`, `runtime-prepared-plan`: shared construction and controlled configured admission/process/file/browser/MCP/search/template subsets | One configured ordinary Chat, interactive Bot, scheduler/autonomous Bot journey executing identical file/shell/process/search/browser/MCP/A2A/flow/drill/email/plan/template capabilities; wire complete actual-execution inventory, not isolated approval leaves | BLOCKED |
| `runtime-authority-matrix` | `runtime-live-authority`, `runtime-construction`, `controller-store`, `controller-daemon`, `controller-api`, `runtime-prepared-plan`: fresh-authority, delegate and exact approval/denial/retry/crash subsets | Complete personal/team three-mode membership/lease/exact approval/cumulative budget/child authority/denial/uncertain no-replay journey; existing named fixtures are not the complete matrix | BLOCKED |
| `runtime-lazy-session-lifecycle` | `controller-docker-allmode`, `controller-docker-delegate`, `controller-kubernetes-home`: historical Docker all-mode/delegate journeys; Kubernetes bootstrap is not live evidence | Question with no compute, first-tool single session, user/scheduled/continuation/delegate reuse, eviction and retained recovery on Docker AND live Kubernetes; wire full lifecycle on both backends | BLOCKED |
| `runtime-production-wiring` | `runtime-http`, `runtime-construction`, `runtime-template-wiring`, `controller-daemon`, `controller-personal-mailbox`, `runtime-trusted-snapshot`, `runtime-prepared-plan`: production resource borrowing/template handoff and configured HTTP subsets | Complete production composition with prompt/accounting/cleanup hooks and no host fallback through actual configured external-capability fixtures, within the full three-mode journey | BLOCKED |
| `controller-all-mode-no-python` | `controller-docker-allmode`, `controller-docker-delegate`, `controller-kubernetes-home`: recorded Docker default-template no-Python all-mode/delegate subsets | Combined scheduled/autonomous/continuation/delegate actual shared-tool retained reuse/recovery without overlay Python on Docker AND live Kubernetes; live retained-home alone is insufficient | BLOCKED |
| `controller-team-physical` | `controller-docker`, `controller-docker-allmode`, `controller-kubernetes-home`: historical team Docker half | Physical team controller/Home lifecycle and identical downloadable bytes on Docker AND live Kubernetes; wire dedicated live team lifecycle/download assertions, not fake-client tests | BLOCKED |
| `controller-cold-cross-backend` | `runtime-kubernetes-bootstrap`, `controller-store`, `storage-docker-backup-cli`, `controller-docker-allmode`, `controller-kubernetes-home` | Source-defined full public PostgreSQL cold restore with owned target, exact cleanup, paused schedules and stopped HTTP bytes; mandatory helper/store evidence is NONPHYSICAL, fresh Docker/live Kubernetes receipts still required | BLOCKED |
| `controller-authority-matrix` | `runtime-live-authority`, `runtime-construction`, `controller-store`, `controller-daemon`, `controller-api`, `runtime-prepared-plan`: controlled authority, approval/retry and subprocess crash/no-replay subsets | Complete three-mode personal/team fresh membership/lease/budget/exact approval/child-authority/uncertain-effect no-replay matrix; integrate existing bounded checks into complete journey rather than claiming denial subsets exhaustive | BLOCKED |
<!-- phase4-fixed-closure-end -->

### Genuine infrastructure dependencies (separate from unfinished harness work)

- Fresh prerequisite checks are a separate acceptance tier, not unfinished code:
  this refresh forwards only `PATH`, `HOME`, `TMPDIR` via `env -i`, so Docker,
  Kubernetes/PostgreSQL opt-ins and provider credentials cannot be inherited.
  Dedicated infrastructure is not probed or provisioned by this invocation.
- Fresh physical Docker requires explicit opt-in, a test-owned source-built image
  and absolute retained layers. Historical Docker passes are not fresh evidence.
- Live Kubernetes requires the explicit dedicated context/config, positively owned
  namespaces, independent Bound RWX retained claims and disposable PostgreSQL
  inputs enforced by the existing gate. Fake API/bootstrap passes are not live.
- Full configured external-capability execution requires controlled configured
  endpoints/fixtures for the already-listed capability inventory. Loopback search
  and MCP cover their bounded rows only; no paid-provider permission is inferred.

Missing infrastructure blocks its tier; it does **not** explain away the unwired
complete journey/authority/cold-restore harness work above. No production edits,
user daemon actions, paid execution, cluster or physical rerun occurred here.
Therefore full runtime/controller acceptance remains **BLOCKED**, and phase 4 remains open.

### Fresh strict-gate refresh

Self-tests: **119 tests PASS**, exit **0**;
`/tmp/astonish-phase4-search-closure-selftests-20261122.log`.
Fresh runtime selector: **2/BLOCKED**, **128.432s**; all **11 implemented
nonphysical tiers PASS, 487/487 exact required records**. Counts are required
records, not every incidental subtest emitted by Go: bootstrap 28, template 10,
delegate receipts 33, prepared plan 6, prepared review 10, prepared engine 15,
prepared store 12, HTTP 17, live authority 36, child alias leases 4, construction
316. Report/log: `/tmp/astonish-phase4-search-closure-runtime-20261122.{json,log}`;
owned exact logs: `/var/folders/25/vdpvwgcn3l339t_2pkd70dmm0000gn/T/astonish-chat-consolidation-crs7se29`.
The runtime-only report also identifies controller dependencies absent from that
selector; that is not a failed controller test and does not erase the unresolved
full journey.
Fresh controller selector: **2/BLOCKED**, **328.880s**; all **three implemented
nonphysical tiers PASS, 430/430 exact required records**: API **50/50**, daemon
**116/116**, store **264/264**. This includes all **13/13** search owner-resume
records, all **10/10** configured MCP protocol records and the now-mandatory
pre-dispatch denial, atomic approval and content-integrity records. Report/log:
`/tmp/astonish-phase4-search-closure-controller-20261122.{json,log}`; owned exact
logs: `/var/folders/25/vdpvwgcn3l339t_2pkd70dmm0000gn/T/astonish-chat-consolidation-bwmsrsuo`.
No implemented tier failed. The four physical controller tiers are **BLOCKED**
before execution, not skipped passes: Docker/no-Python, all-mode, delegate lack
explicit opt-in/source-built image/retained layers; live Kubernetes lacks its
explicit dedicated config/context/ownership/RWX/PostgreSQL inputs. No physical
Docker run or cluster probe occurred.

Combined accounting re-read both reports and their owned exact logs through
`consolidation_requirement_evidence(['runtime', 'controller'], gates)`.
All **eight IDs remain BLOCKED** with their original unresolved full journeys;
nonphysical dependencies pass, physical dependencies lack fresh evidence, and
`storage-docker-backup-cli` was not selected by this nonphysical refresh.
Result: `/tmp/astonish-phase4-search-closure-accounting-20261122.json`.
Driver self-tests and scoped `git diff --check` pass after the checklist update.
These are fresh strict inventory results, **not** full phase 4 acceptance.


## Historical production MCP strict inventory refresh — 2026-11-22

Search restoration status and the manifest in this historical section are
superseded by the fixed phase 4 checklist above. Initial failures and subsequent
MCP-only inventory evidence are retained verbatim for traceability.

The controller manifest now requires `TestBotConfiguredProtocolAdmissionHTTP`
with **10 exact parent/mode records**: the parent, `personal/studio`, and four
modes in each scope: `interactive`,
`scheduled-exact-boundary`, `scheduled-mcp-exact-boundary`, and
`scheduled-mcp-stale-config`. Missing, skipped, wrong-package or unfinished
parents/leaves fail the driver. Personal-only Studio is the real route contract;
there is no invented team Studio endpoint.

The scheduled search row remains **pending-only**, with zero MCP/search dispatch.
The scheduled MCP positive row uses the production qualified
`mcp:configured-fixture/echo` identity and config/argument fingerprint, actual HTTP
approval and resume routes, owner revocation before construction, restored fresh
membership, exactly one real loopback MCP HTTP execution through the shared lazy
adapter/node dispatcher, consumed approval and duplicate-resume rejection. The
stale-configuration row changes the configured URL after approval and rejects it
without node dispatch or consumption. Controlled transport executes the real
protocol implementation; it is not a physical sandbox or paid-provider proof.
**The search owner restoration is not yet accepted**: its separate integration
correction must pass before being added to the strict manifest. The separate
current normal search check (`/tmp/unconsumed-resume-search-normal.log`, exit **1**)
records drift restoration failures at `bot_configured_search_resume_test.go:382`:
`POST .../resume?scope=personal` (also team) returns
`409 Bot changed; reload and review before retrying`. This search test is not
selected by the MCP controller inventory and its failure is not erased by the
MCP rows. A returned MCP payload proves execution, not independently verified
external effects; partial reports retain their uncertainty rather than being
forced to succeeded.

The current integration correction preserves the fully installed classifier/model
chain, current configuration/qualified identity, and owner-bound inputs across
exact-action construction; old selected passes are not substituted for the fresh
full selector. Runtime and controller were launched with `env -i` and only
`PATH`, `HOME`, `TMPDIR` forwarded. No provider secrets, Docker opt-ins, inherited
Go selector flags or Kubernetes inputs enter these checks.

The initial fresh runtime selector exited **1/FAIL** in **160.682s**. Ten tiers
passed: Kubernetes bootstrap **28/28** (pure/fake-client checks, not a live cluster),
template wiring **10/10**, delegate receipts **33/33**, prepared plan **6/6**,
prepared engine **15/15**, prepared store **12/12**, HTTP **17/17**, live authority
**36/36**, child alias leases **4/4**, construction **316/316**. Prepared review
failed **0/10** during a concurrent API edit with the exact compiler diagnostic
`pkg/api/bot_runner_resume.go:226:32: m.guard.unconsumed undefined (type *botResumeGuard has no field or method unconsumed)`.
The subsequent HTTP tier compiled and passed, but that does not replace the
failed prepared-review tier. Original evidence is retained at
`/tmp/astonish-mcp-final-runtime-20261122.json` and
`/tmp/astonish-mcp-final-runtime-20261122.log`; artifact directory
`/var/folders/25/vdpvwgcn3l339t_2pkd70dmm0000gn/T/astonish-chat-consolidation-nj6cwb_k`.
The initial controller selector exited **1/FAIL** in **331.240s**: API **41/41**
and store **211/211** passed. Daemon executed all nine protocol mode rows plus
the parent, including successful MCP resume/stale rejection, but the manifest
incorrectly required synthetic `personal`/`team` scope parents. Go emits only
`scope/mode` because the source uses a single `t.Run` call. Those nonexistent
parents were removed (no actual leaf or blocker was removed), leaving the exact
**10-record** protocol inventory. The daemon also recorded concurrent API vet
build-output for the same missing `unconsumed` helper, so its **103/105** initial
required records and malformed/build evidence remain failed, not accepted.
Evidence: `/tmp/astonish-mcp-final-controller-20261122.{json,log}` and artifact
`/var/folders/25/vdpvwgcn3l339t_2pkd70dmm0000gn/T/astonish-chat-consolidation-f8mjth7c`.
One deferred full refresh per selector was launched after the helper appeared;
no retry loop, ignored exit code or synthetic successful report replaces these
initial failures.

The deferred runtime selector finished **2/BLOCKED** in **177.656s** with all
**11 implemented nonphysical tiers passing (487/487 exact required records)**:
Kubernetes bootstrap **28/28**, template wiring **10/10**, delegate receipts
**33/33**, prepared plan **6/6**, prepared review **10/10**, prepared engine
**15/15**, prepared store **12/12**, HTTP **17/17**, live authority **36/36**,
child alias leases **4/4**, construction **316/316**. In particular, the previously
uncompiled prepared-review tier now has fresh evidence; the initial failed report
is retained separately. Evidence is
`/tmp/astonish-mcp-final-runtime-settled-20261122.{json,log}` and artifact directory
`/var/folders/25/vdpvwgcn3l339t_2pkd70dmm0000gn/T/astonish-chat-consolidation-mz59_fsz`.
This is a complete fresh nonphysical runtime inventory, not full-phase acceptance.
The deferred controller selector finished **2/BLOCKED** in **322.877s** with
all **three implemented nonphysical tiers passing (355/355 exact records)**:
API **41/41**, daemon **103/103**, store **211/211**. Daemon includes all **10/10**
exact protocol parent/mode records, including personal/team scheduled MCP resume
and stale configuration rejection. The real subprocess
`TestBotUncertainEffectCrashHTTPNoReplay` passed personal **61.11s**, team
**61.05s**, parent **122.16s**; its real lease-expiry wait was preserved, not
shortened or replaced by launch evidence. Evidence is
`/tmp/astonish-mcp-final-controller-settled-20261122.{json,log}` and artifact
`/var/folders/25/vdpvwgcn3l339t_2pkd70dmm0000gn/T/astonish-chat-consolidation-t4b83ph5`.
The controller Docker, Docker all-mode, Docker delegate and live Kubernetes tiers
are **BLOCKED**, not skipped passes: the sanitized invocation lacks Docker opt-in,
source-built image and retained layers, and the explicit dedicated Kubernetes /
PostgreSQL inputs. No cluster probe or physical Docker execution was performed.
This completes the fresh nonphysical inventory only; full acceptance stays blocked.

Driver self-tests passed **116 tests** after exact protocol inventory and
negative missing/skip/wrong-package/unfinished evidence changes, recorded in
`/tmp/astonish-mcp-final-selftests-20261122.log`. The source/docs diff check passed.

Dedicated Kubernetes inputs checked by the gate are `KUBECONFIG`,
`ASTONISH_E2E_DEDICATED`, `ASTONISH_E2E_BACKEND`, `ASTONISH_E2E_SANDBOX_BACKEND`,
`ASTONISH_E2E_SANDBOX_NAMESPACE`, `ASTONISH_E2E_CONTROL_PLANE_NAMESPACE`,
`ASTONISH_E2E_KUBE_CONTEXT`, `ASTONISH_E2E_RESOURCE_OWNER`, `ASTONISH_SANDBOX_IMAGE`,
`ASTONISH_E2E_HOMES_PVC`, `ASTONISH_TEST_DSN`, and `ASTONISH_E2E_POSTGRES_INSTANCE`.
All twelve are absent from the sanitized environment. No live probe was invoked.
Docker is likewise not enabled in this invocation; that means no fresh physical
result here, not invalidation of separately recorded historical Docker passes.

Requirement accounting was re-evaluated against the actual current full manifests
and their exact package run/pass logs using `consolidation_requirement_evidence`.
All four runtime IDs remain BLOCKED: `three-mode-capability-parity`,
`runtime-authority-matrix`, `runtime-lazy-session-lifecycle` and
`runtime-production-wiring`. All four controller IDs remain BLOCKED:
`controller-all-mode-no-python`, `controller-team-physical`,
`controller-cold-cross-backend` and `controller-authority-matrix`. Their unresolved
full-journey obligations are retained even if every implemented nonphysical tier
passes. External full-capability fixtures, complete three-mode personal/team
authority, live Kubernetes lifecycle and cross-backend cold restore are not
discharged by scheduled MCP/search/template subsets. Therefore full
runtime/controller acceptance remains **BLOCKED**, and phase 4 remains open.
No production action, user daemon restart, existing Bot run, paid-provider call,
deployment, commit or push is authorized or performed by this refresh.

## Prepared lifecycle and configuration-authority refresh — 2026-11-21

This section supersedes older remaining-local-work descriptions below where the
specific fixtures now pass. **Phase 4 remains open**: these are bounded, wired
subsets, not full runtime/controller, physical all-mode or dedicated Kubernetes
acceptance.

- Prepared execution now has positive personal/team autonomous lifecycle evidence:
  `TestBotPreparedPlanAnnouncementResume` and
  `TestBotPreparedPlanVerifierFailureResume` use the production factory and API
  adapter, trusted content-backed prepared records, SQLite, shared file/shell
  dispatch, announcement/running transitions, verification, mirror and Results.
  The failed-verifier path retains failed evidence across recovery without replay.
  The model, guard and node transport remain fixtures; this is not HTTP routes,
  scheduler or physical backend acceptance. The strict four prepared tiers passed
  in `/tmp/prepared-gate-docs-strict/report.json`.
- API safety acceptance now also requires
  `TestBotPreparedBoundaryUnsettledRecoveryPreservesUncertainOutcome/{dispatch_started,uncertain}`
  and `TestBotChatFailurePreservesWrappedUncertainOutcome` with conflict,
  cancellation and deadline diagnostic leaves. Recovery refuses construction,
  preserves typed uncertainty and the exact reconciliation checkpoint; wrapped
  failure retains partial/uncertain report facts and a correctly bound employee
  message without mutating the original error. Missing or skipped parents/leaves
  fail the gate rather than counting as no-replay evidence.
- `TestBotUncertainEffectCrashHTTPNoReplay/{personal,team}` now supplies the separate
  mid-effect crash evidence absent from the earlier terminal-persistence restart
  fixture: a real subprocess and loopback non-idempotent sink, SQLite reopen,
  no repeated effect and independent receipt reconciliation. Its worker helper is
  not selected as acceptance. Recorded normal and race runs passed in
  `/tmp/astonish-mid-effect-crash-{after,race}.log`. This is not a physical container
  crash or paid-provider replay.
- Configuration acceptance now requires the actual definitions in
  `pkg/store/entstore/bot_configuration_policy_transaction_test.go` and
  `pkg/daemon/bot_configuration_policy_http_test.go`, plus reviewed configuration,
  rollback, stale schedule-binding, resume and paused/stopped tests in
  `bot_configuration_test.go`, `bot_configuration_resume_test.go` and
  `bot_paused_configuration_test.go`. Single-connection SQLite resolves current
  network/MCP policy through the matching transaction without crossing clients;
  the real HTTP socket/production resolver checks membership again and rejects
  revoked authority without changing revision/version. Reviewed version rebinding
  does not enable recurrence, modify independent schedules or repair foreign/stale
  schedule authority. Neither configuration test starts a worker, sandbox or model.
- `TestChatRuntimeConfiguredProcessAndFileExecution` now exercises real disposable
  node processes and actual shared file/process implementations across personal/team
  and ordinary Chat/interactive Bot/autonomous Bot. Membership uses real SQLite;
  leases/exact-grant consumption remain fixtures.
  `TestChatRuntimeBrowserArtifactModeParity` uses real shared browser/artifact
  dispatch with a simulated browser process/CDP peer: it is **not a real browser**,
  physical sandbox, HTTP download or scheduler proof. A fresh strict run required
  all 14 parents/leaves and passed in
  `/tmp/astonish-final-authority-process-browser-gate.log`.
- The supplied recorded preflight-wrapper Docker result `5ecc94ce` reports the
  bounded startup read-count result **20 / 6**. It is narrow Docker preflight
  evidence, not proof of the entire all-mode lifecycle or continuous integration;
  it was not rerun for this inventory refresh.

Fresh verification for this refresh:

- `python3 -B -m unittest discover -s tests/e2eboot -p bots_acceptance_driver_test.py`:
  **93 tests passed**, including exact source/manifest checks and missing/skip
  rejection for every newly required configuration parent and leaf.
- Fresh `-count=1` strict selected gates: prepared API **10/10**, configuration HTTP
  **3/3**, configuration store **46/46** required parent/leaf run-pass records;
  `/tmp/astonish-final-authority-exact-gates.log` and
  `/var/folders/25/vdpvwgcn3l339t_2pkd70dmm0000gn/T/astonish-final-authority-exact-ys_b7352/report.json`.
  These exact subsets are not full-phase passes.

Still required: fresh physical all-mode/delegate retained lifecycle, continuous
configured production-entry-point parity and complete authority matrix, dedicated
live Kubernetes, and continuous-integration execution of those physical tiers.
Pending physical cases are not promoted into the required manifest before they
exist and run. No user daemon restart, existing Bot execution, paid model,
deployment, commit or push occurred.

## Phase 4 authority and schedule verification — 2026-11-21

Phase 4 remains open; none of the following subset results substitutes for its
full runtime/controller or dedicated Kubernetes acceptance.

- Shared context cancellation previously escaped a nested drill dispatch because
  `context.AfterFunc` propagation could lag the next operation. The intersection
  now carries its original lifetime fence through derived contexts and refreshes
  cancellation synchronously at binding. The unchanged nested-drill/context suite
  passed 30 repetitions with `GOMAXPROCS=1` and race detection
  (`/tmp/astonish-phase4-context-race.log`).
- Live membership guards required real team membership in positive Chat HTTP
  fixtures. Missing authority still fails closed. Scoped-input failure paths now
  emit the terminal SSE `done` frame; negative HTTP cases require zero factory,
  model and registered-runner activity. Studio runtime HTTP fixtures passed with
  race detection (`/tmp/astonish-studio-runtime-fixtures-race.log`).
- Guarded model test fixtures retain the full installed model chain, rather than
  calling an unwrapped model. Exact qualified MCP identity and current membership
  checks remain exercised without borrowing bare-name grants.
- Schedule validation reparsed cron/timezone for every occurrence over a full-year
  horizon, including during schedule transactions. Reusing one parsed schedule
  reduced the allocation regression from 6,077,542 allocations to 22 while retaining
  occurrence, UTC quota, interval and DST checks. Personal/team schedule HTTP
  acceptance passed normally and with race detection; race cadence stages took
  12.29s and 13.42s under the unchanged 15-second limit. The fixture declares
  authorized conversational delivery and stops polling at its durable applied
  receipt; scheduled report delivery is unchanged. Evidence:
  `/tmp/astonish-schedule-allocation-before.log`,
  `/tmp/astonish-schedule-validation-after.log`, and
  `/tmp/astonish-schedule-final-{race,nonrace}.log`.
- All 164 acceptance-driver self-tests passed after adding the live-authority
  gate and its strict scope/subcase inventory. Missing physical infrastructure and
  unimplemented full-matrix requirements remain blocked, not passed.

The expanded runtime and controller commands both exited 2/BLOCKED. Runtime
HTTP, live-authority and construction tiers passed; controller API, daemon and
store tiers passed. Controller Docker was not enabled in that invocation. Reports:
`/var/folders/25/vdpvwgcn3l339t_2pkd70dmm0000gn/T/astonish-chat-consolidation-shk3obsl/report.json`
and
`/var/folders/25/vdpvwgcn3l339t_2pkd70dmm0000gn/T/astonish-chat-consolidation-yc63g_fk/report.json`.
A subsequent inventory update adds five existing flow/plan authority tests with
28 mandatory child leaves; 166 acceptance-driver self-tests and the exact five
Go tests passed normally and with race detection. These plan tests prove exact
mirror/pregrant limitations, verifier denial and no-replay, not successful
end-to-end autonomous plan completion.

Concrete remaining local work includes stable exact approval/resume of autonomous
plan mirrors, a successful restricted delegated file read followed by authority
revocation, renewed/replaced lease transitions, process lifecycle and browser
execution across both scopes/modes, and configured production-entry-point parity.
Dedicated live Kubernetes and fresh physical all-mode fixtures remain separate
requirements. Phase 4 cannot be marked complete and phase 5 has not started.
No user daemon restart, existing Bot execution, paid provider call, deployment,
commit or push was performed for these checks.

## Runtime authority continuation — 2026-11-21

The exact-action resume failure path now persists `BotReportEffectsUncertain`
before rebuilding its employee-message envelope. It already returned a terminal
`RunError.UncertainEffect`; the change keeps durable report facts consistent with
that existing conservative no-replay outcome. It does not infer uncertainty from
remote prose, broaden approval, or retry an effect. Both the API regression and
new personal/team HTTP restart fixture failed before the one-line correction and
passed afterward. The classifier remains conservative for an attempted approved
action followed by later reporting failure; this is not a new precise receipt
classification policy.

New acceptance requires 32 child scope/mode/fence leaves plus two uncertain-effect
restart scopes. Actual strict sub-agents cannot borrow parent-only shell authority;
parent positive controls still execute afterward. Two-step drills fence the next
step after cancellation, lease replacement or exhausted cumulative Bot budgets,
and the parent cannot reset the exhausted allowance. Actual asynchronous child
model cancellation joins before manager return in all six scope/mode cases.
The accounting observer distinguishes refused dispatch from successful execution;
its first race run incorrectly counted a cancellation error as a completed step.

The HTTP fixture uses shared `http_request`/node dispatch against a loopback sink
that commits one non-idempotent effect then drops the response. It proves typed
uncertainty, consumed approval, SQLite reopen/worker reconstruction after terminal
persistence, rejected replay, and a separately authorized receipt GET. No physical
container, mid-effect process crash, live provider, or generic production HTTP
classification is claimed. The model/classifier/isolation/retained Home/transport
are explicit fixtures. Independent review found no blocker for synchronizing the
existing failure and report states.

Recorded checks:
- `/tmp/astonish-uncertain-before.log` and `/tmp/astonish-uncertain-api-before.log`: failing-first report-state assertions.
- `/tmp/astonish-uncertain-after.log`: personal/team HTTP restart sequence passed.
- `/tmp/astonish-uncertain-restart-race.log`: restart plus existing exact-approval HTTP journeys passed twice with race detection (139.177s).
- `/tmp/astonish-authority-children-final.log`: all three child test families passed three repetitions with race detection (47.325s).
- `/tmp/astonish-authority-daemon-full.log`: full daemon package passed (181.652s).
- `/tmp/astonish-authority-api-expanded.log`: expanded resume/employee/runtime/canonical API checks passed (34.426s); focused resume race checks also passed.
- `/tmp/astonish-authority-final-driver.log`: driver self-tests passed, including exact child/scope obligations and missing-leaf rejection.

The runtime/controller full-matrix blockers remain. The three foundation milestones
remain recorded separately; this continuation does not complete phase 4.

## Enhanced-Chat consolidation baseline — 2026-11-19

The first consolidation phase added `TestBotEnhancedChatBaseline` in launcher,
API and daemon packages, plus `TestBotEnhancedChatNoPythonDocker`. These are
characterization/regression tests, not evidence that consolidation is complete.
The API aggregate has since been replaced by direct selection of
`TestBotTitleMandateAcknowledgementHomeHTTP` and `TestBotBudgetComposedHTTP`,
retaining their assertions without executing them twice in package runs.
The daemon aggregate is likewise replaced by the independent contracts:
`TestBotTitleConfiguredSearchHTTP`, `TestBotAuthorizedScheduleHTTPAcceptance`,
`TestBotEmployeeOperationsHTTPAcceptance`, `TestBotWorkerPauseRecoveryAfterDatabaseReopen`
and `TestBotWorkerResumedBudgetExhausted`. Use this canonical focused command:

```sh
go test ./pkg/daemon -count=1 -run '^TestBot(TitleConfiguredSearchHTTP|AuthorizedScheduleHTTPAcceptance|EmployeeOperationsHTTPAcceptance|WorkerPauseRecoveryAfterDatabaseReopen|WorkerResumedBudgetExhausted)$'
```

`TestBotAgentScheduleHTTPAcceptance` is the canonical scheduled-skill HTTP journey;
its former skill-named wrapper called the identical helper and was redundant. The
current lifecycle coverage deliberately separates scheduler admission from worker
execution; see [Bot scheduling and Home delivery](bot-schedule-home-delivery.md#scheduled-skill-lifecycle-evidence).
Both exact scheduling and continuity manifests require the new
`enable-disable-state` leaf and the accurately named
`remaining-fresh-occurrence-admissions-after-restart` leaf in personal/team scopes.
These selector changes are not proof of a fresh runtime or CI pass.
`TestBotRuntimeHTTPAcceptance` is also the canonical occurrence-acknowledgement
journey; its former occurrence-named forwarding wrapper was redundant.
The new driver stage is `--stage chat-consolidation --phase baseline`; its latest
sequential invocation exited **1/FAIL**. Launcher construction passed; API and
daemon preserved-behavior suites failed. The physical Docker failure was separately
classified **REPRODUCED**, not a successful run.

The Docker reproduction used an unchanged `@base` overlay in a disposable session,
with a scripted title question followed by the substantive owner request. Direct
inspection found no executable overlay `/usr/bin/python3`; retained setup failed
with `bot_home_prerequisite: exit status 1` before the next producer model call.
The test asserts desired success and remains failing. No Python installation,
live Bot retry, daemon restart or paid model was used.

Additional baseline failures expose a delivery-contract mismatch: the current
uncommitted file-recovery path treats absent delivery intent as a required file.
Title responses then attempt a file write outside their mandate; pending schedule
acknowledgements fail with `required file deliverable has no saved receipt
(reason=pending_controls)`. Some owner-control responses fail the same file-save
authorization. Existing scripted fixtures omit `set_delivery(chat_only)`; this
must be distinguished from an actual conversational regression before correction.
No assertion was weakened and no mandate was broadened to make the baseline green.
Pause recovery, cumulative continuation budgets and selected owner-control cases
passed. Later schedule-result ordering assertions were not reached in failed
source turns and remain unverified.

Local evidence (ephemeral, not release artifacts):
- Recovery snapshot: `/var/folders/25/vdpvwgcn3l339t_2pkd70dmm0000gn/T/astonish-chat-consolidation-recovery-17qeps2v`
  — 557 allowlisted source files, archive readback/SHA256 verified; excludes
  secrets, databases, fixtures and transient output. This is **not a data backup**.
- Sequential report: `/var/folders/25/vdpvwgcn3l339t_2pkd70dmm0000gn/T/astonish-chat-consolidation-ttbn21qm/report.json`.
- Driver log: `/tmp/astonish-consolidation-baseline.log`.
- Driver self-tests: 53 passed; these prove orchestration checks, not runtime behavior.

No production implementation was changed in this phase. Kubernetes, PostgreSQL,
built browser, native PTY, data backup and successful full-workflow delivery have
not been verified by this baseline. Future phase selectors fail BLOCKED until
implemented rather than silently using baseline as replacement evidence.

## No-Python retained recovery refresh — 2026-11-20

`TestBotEnhancedChatNoPythonDocker` no longer returns after startup. It now shares
the full retained-file sequence with the between-call reproduction: create the
fixture through production scoped storage, require the actual Chat `read_file`
result, evict only labelled compute before HTTP admission and again before worker
startup, and reopen the original file under the original Home session. Both
pre-eviction and recovered streams compare all **165 bytes**. The node-return
observer forwards the actual backend request/result unchanged; it does not replace
the shared tool. `force=true` prevents a cached unchanged response from posing as
an actual read. `TestBetweenCallExactToolResult` rejects marker-only, truncated and
extra-byte content. The existing **15-second** between-call limit is unchanged.

The fresh physical test **fails**, rather than claiming storage recovery proves
shared-runtime success. Both initial substantive execution and recovered worker
execution return `bot capability unsupported` before the second producer call.
The test continues diagnostic recovery assertions while retaining these failures;
`NO_PYTHON_SUCCESS` is emitted only if every preceding assertion succeeds. This is
a new failing-first acceptance boundary, not an expected-error pass.

Observed in `/tmp/astonish-no-python-recovery-a428b067-final.log` (exit **1**, test
36.48s, package 37.715s):

- Title/question completed with no running Home compute; default template remained
  unset. Mounted `ASTONISH_LAYER_CHAIN=@base` lacked `/usr/bin/python3`, and direct
  chroot execution returned exit 127 both before eviction and after recovery.
- Home session `b25dca5c-7346-489e-94a0-750d3b6a290b` retained exact file bytes.
  Owned containers `d811d8856cc3` and `f7eaecf94aec` were removed, then
  `76b9a081320e` appeared under the same session; exactly one Home container remained.
- The final reopened stream matched the original 165 bytes, but producer calls
  remained **1**, tool reads **0**, and final run status **failed**. Consequently
  actual shared Chat read execution and the latency bound are **unverified**, not
  passed. The production unsupported-capability cause remains to be corrected
  outside this test-only change.
- Fixture cleanup removed the exact unattached network
  `astonish-org-between-call-93eb8c6ab157`. An earlier strengthened run also failed
  (36.86s), recorded in `/tmp/astonish-no-python-recovery-a428b067-first.log`.

A new test-owned image was built from the current root CLI, not a package-test
binary or daemon-used tag:

```sh
make build-linux-arm64
docker buildx build --progress=plain --platform linux/arm64 \
  -f docker/sandbox-base/Dockerfile \
  -t astonish-no-python-recovery-a428b067:local --load .
docker run --rm --network=none --entrypoint=/usr/local/bin/astonish-host \
  astonish-no-python-recovery-a428b067:local --version
ASTONISH_TEST_DOCKER=1 \
ASTONISH_SANDBOX_IMAGE=astonish-no-python-recovery-a428b067:local \
ASTONISH_BOT_HOME_TEST_LAYERS='/Users/I851355/Library/Application Support/astonish/sandbox/layers' \
ASTONISH_BOT_HOME_TEST_TEMPLATE= \
  go test ./pkg/daemon -run '^TestBotEnhancedChatNoPythonDocker$' \
    -count=1 -v -timeout 12m
```

Image ID: `sha256:43fec9116bca0294c81720e93348739c9df3730b6eed187cae447f5793b8762c`.
Outer CLI SHA-256: `e7610fab8181a1d81cb4636e0223cbcd53cfb57c125eec3ad069d9be18e2eb98`.
The build and version probe exited 0. Layers were located from the existing
isolated baseline log, not private user configuration, and were not changed.
`go test ./pkg/daemon -run '^TestBetweenCall' -count=1` passed (1.285s).
No Python install, paid provider, user Bot, daemon restart or image replacement
was used. No dedicated Kubernetes configuration was supplied or cluster contacted;
this is **not live Kubernetes evidence** or full controller acceptance.

## SQL-only lease fencing and physical recovery — 2026-11-20

The personal Docker no-Python test now passes after lease and transcript-fence
checks were changed to read the validated SQL coordination envelope, rather than
hydrating the run checkpoint just to check intent, version or lease. Full work
and transcript projection still hydrate and validate their required content.
The regression test first failed for both personal and team adapters; it now
passes for direct checks and transaction-held transcript fences. Stale/expired
leases and missing worker identity remain rejected, and a full run read still
fails when checkpoint storage is unavailable.

Fresh narrow evidence:

- `/tmp/astonish-controller-docker-fence.log`: `TestBotEnhancedChatNoPythonDocker`
  passed in 97.37s. Actual shared `read_file`, no overlay Python, two compute
  evictions, original-session recovery, and stopped-compute read of all 165 bytes
  passed. Measured framework intervals were 7.616s and 5.150s, below the unchanged
  15s limit; the existing hydration-open limits also passed.
- This run used existing image `ghcr.io/sap/astonish-sandbox-base:dev`, inspected
  as `sha256:c3e9ad834c75ccdb63126722a3cbfcc0e944e14c5909c00d7fc2023218186d33`.
  It does not establish a fresh full-image build from all current sources.
- `/tmp/astonish-controller-store-fence.log`: scoped content, transcript, lease,
  progress, paused, approval, runtime, commit and authorization tests passed
  (82.856s). The focused SQL-envelope binding, immutable-read lifetime and lease
  tests also passed with `-race` (4.345s).
- Acceptance-driver discovery was repaired by removing an unconditional module
  `unittest.main()` call. Its manifest now includes the existing team Docker
  no-Python test; the full acceptance-driver self-test discovery passes.

A subsequent full controller-driver run with Docker enabled reproduced an
intermittent read-count failure: 26 opens exceeded the unchanged limit of 24,
while the per-key count was 8 and latency remained below 15s. Its traces include
checkpoint hydration by the supervisor heartbeat (`RenewLease`). The standalone
pass above is therefore narrow evidence, not proof the read bound is consistently
met. The combined log is `/tmp/astonish-controller-with-docker.log`; this failure
remains open rather than raising the bound or suppressing heartbeat accounting.

The subsequent `/tmp/astonish-controller-docker-closed-cache.log` run passed all
three physical tests together: new-message reproduction (96.35s), personal
no-Python (103.25s), and team no-Python (118.11s). Retained opens were respectively
23, 23 and 22 (limit 24), with per-key maxima 6, 7 and 7 (limit 8). Both no-Python
cases recovered the original session after two compute evictions and read exact
165-byte content with compute stopped. The fix restores transaction-local reuse
when a provider-settlement context contains an already-ended operation cache;
it never revives that cache or carries bytes across model calls. Its regression
failed for both scopes before the change and passes afterward, including fresh
binding checks and subsequent missing/corrupt-content rejection.

Exact approved deferred actions also now resume through Chat's `execute_tool`
bridge. Approval capture compares normalized inner arguments to the saved action
while matching nonexecution to the outer transport identity. The scheduled
occurrence HTTP acceptance now completes with one effect and its reviewed saved
artifact; altered target/arguments, stale IDs and replay checks remain enforced.

This supersedes the earlier personal no-Python failure for this narrow sequence,
not the historical baseline record or the full controller acceptance. The driver
still requires all-mode physical execution, live Kubernetes, cold cross-backend
backup/restore and the complete authority matrix. No phase completion is claimed;
built Studio, PTY, paid providers and PostgreSQL are not established by these runs.

## Home narration binding regression — 2026-11-20

The continued controller run exposed an event-projection regression: a valid
Home narration row retained the source run-session ID, and the projector rejected
it as if it belonged to an unrelated conversation. The live stream closed after
the typed owner answer, before the acknowledgement reached the client. All four
personal/team option/custom baseline cases failed this boundary.

`SessionEventProjector` now resolves a differing source-session ID through the
request-scoped run repository and requires exact Bot, run and session binding.
The new binding regression failed before the correction; missing and foreign
records remain rejected. Run/turn/sequence provenance is preserved independently
of the Home transport cursor. No client-side suppression or permission expansion
was introduced.

Verified after the correction:

- `/tmp/astonish-home-narration-after.log`: projector tests and personal/team
  title/answer HTTP journeys passed (29.051s).
- `/tmp/astonish-controller-api-projection-after.log`: the controller API selector
  plus event-stream and projector tests passed.
- `/tmp/astonish-home-projection-repeat.log`: projector, baseline, live-event and
  history HTTP tests passed twice.
- Projector race tests, API/daemon `go vet`, and `git diff --check` passed.

The earlier combined physical run in `/tmp/astonish-controller-continued.log`
passed all three Docker sequences, including personal/team recovery of all 165
bytes without overlay Python. Open counts were 23, 22 and 22 against limit 24;
per-key maxima were 6, 7 and 7 against limit 8. That invocation still exited 1
because its API tests ran before the narration correction. It is not full phase
acceptance. The new stopped-compute HTTP listing/download assertions require a
separate physical run; their first attempt was blocked by Docker's exhausted
default address pools, not accepted as passing evidence.

The sequential strengthened run subsequently passed both personal and team cases
in `/tmp/astonish-cold-http-docker-isolated-observer.log` (exit 0, 102.25s and
104.58s). Each listed and downloaded the exact 165-byte retained file through
production HTTP handlers with no running session container and unchanged run
inventory/Home identity. Both recorded 22 opens; framework intervals were
8.487s/6.508s and 8.379s/6.355s. Test inventory hydration runs outside the measured
cold-read interval because loading complete run checkpoints can recover compute;
this result does not prove all run/history GETs are cold-safe. Cold backup/restore
and live Kubernetes remain separate unmet requirements.

The refreshed frontend suite reports 4 failures out of 1,489 tests: live/restored
budget-stop reports and live/restored scheduled-report rendering in
`StudioChat.test.tsx`. Typecheck and production bundle build passed. Full launcher,
Bot, terminal-events and client packages passed, as did 156 driver self-tests.
These checks do not complete the controller or client acceptance phases.

## Canonical event and service verification refresh — 2026-11-21

The shared transport now sends canonical Chat frames to Studio and terminal;
partial-row cursors, stable display identities, hidden cursor advancement and
finite/live completion remain separate. Regression tests caught and repaired lost
artifact filename/title/tool metadata, report markers, delegation `event_type`,
and stored/runtime plan snapshot payloads. Unknown private fields remain excluded.
The plan projection uses Chat's `subtask_progress` / `plan_snapshot` contract,
not the storage-state key. Race checks and actual finite/live/reconnect HTTP
comparisons passed for these corrected presentation fields.

Recorded evidence from the current work:

- `/tmp/astonish-current-integrated.log`: complete API (741.461s), launcher
  (139.992s), client, Ent store (718.436s), TUI, TUI events and render packages
  passed. The run failed overall: two daemon fixtures and the independent
  `TestPlanRevisionCodePTYAcceptance` failed.
- The daemon replay fixture now forwards `BotTranscriptReader` and checks
  canonical events; the expiry fixture allows one second for creating its
  soon-expiring proposal, still waiting for expiry and rejecting its confirmation.
  Both pass three repetitions and race tests; `/tmp/astonish-daemon-fixtures-full.log`
  records a complete daemon pass (177.512s).
- `/tmp/astonish-fields-browser.log`: built Studio personal/team file workspace,
  Markdown/escaped HTML, reload and native byte-exact 17 MiB download passed.
- `/tmp/astonish-fields-pty.log`: all five selected native Bot PTY suites passed,
  including draft/active/paused controls, personal/team files, progress and
  composer revision conflict behavior (49.911s package time).
- Local service parity executes real SMTP email and drill/node/report paths in
  all three modes and both scopes; ordinary/interactive plan lifecycle passes.
  Autonomous plan mirror permission is denial coverage, not successful parity.
- `/tmp/astonish-controller-fixtures-verified.log`: all four implemented controller
  gates passed, including Docker; phase remains BLOCKED for the required full
  cross-mode, authority and cross-backend matrices.

- `/tmp/astonish-api-post-audit-full.log`: complete API package passed after
  canonical fixture repairs (611.662s); subsequent plan-projection additions
  passed focused HTTP and race suites.
- `/tmp/astonish-client-gate-wired.log`: all four newly wired client tiers passed
  (built browser, native PTY, terminal projection and authenticated transport).
  The phase remains BLOCKED for full conversation and visual parity.
- Driver self-tests now number 158; missing browser opt-in blocks only that tier,
  and passing implemented event/client tiers cannot remove remaining requirements.

The driver now names expanded service/search/protocol scope-mode tests and runs
canonical event checks instead of returning an unimplemented selector. Missing
infrastructure and remaining requirements are still BLOCKED, never completion.
Full frontend tests/build/typecheck passed after canonical fixture conversion.
The Code plan-revision PTY has a separate mismatch with the changed approval UI
and restart continuation; its original assertions remain intact, so full command
package acceptance is not claimed. Dedicated live Kubernetes configuration and
stopped-attached backup preparation are still unavailable/unimplemented respectively.
No daemon restart, user Bot execution, paid workflow replay, deployment or commit
was performed.

## Stopped export and authority coverage follow-up — 2026-11-21

The Docker backend now captures an exact trusted stopped session without removing
or starting it, under the existing admission lock. A real startup attempt during
streamed export times out without resuming compute; the original physical ID and
exact retained binary bytes survive. Running/paused, foreign, missing-recipe and
changed-physical targets remain rejected. Fully detached storage needs no recipe.
The first public CLI refresh caught that last distinction and failed; after the
correction the CLI create/verify/restore-failure/cleanup/retry and reopened HTTP
17,825,794-byte download sequence passed. See
`/tmp/astonish-stopped-archive-final.log` and
`/tmp/astonish-cold-backup-cli-after.log`. These use the existing test-owned image,
not a newly rebuilt sandbox image. The subsequent public stopped-source CLI
fixture passed together with the original detached-source case in
`/tmp/astonish-backup-cli-source-target-final.log`. It builds the CLI, preserves
stopped source identity through backup and restored reads, performs failed restore
cleanup/retry, and compares exact protected and HTTP download bytes using a
separate target-local backend. Initial fixture attempts failed due to a base-layer
symlink across mounts and source-backend reuse; both were corrected in the fixture,
without weakening binding checks. CLI subprocesses explicitly retain the selected
test image. Team detached/stopped CLI journeys then passed in
`/tmp/astonish-team-backup-cli-member.log`, exercising the team database, membership,
reopened scoped HTTP routes and identical 17,825,794-byte snapshots/downloads.
Both CLI tests now require personal/team children in the storage driver. The
combined `/tmp/astonish-storage-all-scopes-backup.log` run passed all four CLI
scope/state combinations and the physical Docker storage tier; the driver still
exited 2/BLOCKED for required Linux/Kubernetes and remaining full storage coverage.
All 160 driver self-tests passed, including rejection of a missing stopped/team
CLI result. Full cross-backend backup remains unverified.

Concurrent approval consumption now runs eight consumers in **both** personal and
team scopes and requires exactly one success; three repetitions passed with the
race detector (`/tmp/astonish-approval-concurrency-scopes.log`). The acceptance
manifest requires both children. Protocol parity now tests stale leases before
single-use grants are consumed, then restores the fixture lease and requires the
same actions to execute. That focused suite passed; this strengthens attribution
but does not complete the full authority matrix. Driver self-tests passed in
`/tmp/astonish-approval-manifest-tests.log`.

The controller gate additionally requires the existing draft and combined
approve-and-continue HTTP worker journeys in both scopes. They now revoke actual
organization membership after admission and again after approval/requeue, while
retaining the original authenticated context. Worker polls reach neither model
nor tool while revoked, and do not consume the exact approval. Restoring fixture
membership permits the original action exactly once; repeat decisions/resumes
remain rejected. Both journeys passed under `-race` in
`/tmp/astonish-controller-revoked-approval-race.log`. The driver also rejects
otherwise passing evidence that omits either scoped concurrent-consumption case.

A broader `go vet` run reports existing unreachable statements at
`pkg/launcher/console.go:1201` and `:1235`. Git blame dates both statements to 2025
and that file has no working-tree diff. Focused archive and protocol race tests
passed; the broader vet gate is not claimed as passing.

The full daemon package passed (183.618s), followed by the Docker host package
(32.801s), in `/tmp/astonish-daemon-cold-authority-full.log` and
`/tmp/astonish-docker-cold-authority-full.log`. All 159 driver self-tests passed.
Frontend typecheck, focused Studio/SSE tests and terminal/client packages passed.
Service parity now checks cancelled and foreign contexts before consuming email
or drill grants, then requires successful execution with those same grants;
all six scope/mode cases passed three repetitions under the race detector.
These remain scoped checks, not full-plan completion.

Independent source review found no concrete defect in stopped-export lock ordering,
physical identity checks or restore isolation. Full controller acceptance remains
blocked by the cross-mode and cross-backend obligations already recorded above;
no daemon, existing Bot or paid provider was used.

## Bounded artifact text repair

A failed evidence review may request text-only correction of one trusted Markdown
report under the existing run grant. The tool-free repair receives the original
assignment, complete hydrated report, captured evidence and exact findings. It
cannot research or execute external actions. Pending controls, uncertain effects,
runtime blockers, unsupported formats and multi-artifact candidates remain held.

The launcher uses the same confined `write_file`/`publish_file` authorization and
budget checks as completion recovery, with create-only revision paths and separate
immutable snapshot keys. Each of at most two repair attempts is consumed before
IO and is not replayed after failure. Original receipts remain immutable. Only the
new receipt enters the replacement candidate; its bytes are read back and hashed,
and its new candidate digest must independently pass review before publication.
`TestBotArtifactTextRepairReviewedAgain` checks genuine reject/repair/re-review
transitions and continued rejection at the limit; launcher recovery tests check
original preservation, per-revision receipts, authority and no duplicate writes.


## Capture identity across live and restored sessions

Source-access facts, work evidence reads and prompt evidence indexes hash the
canonical JSON-map representation of the complete tool response. A live ADK
`http_request` response may contain a typed result struct whose field order is
not the order of its restored JSON map; raw struct serialization is not a stable
capture identity. `TestBotEvidenceTypedHTTPEnvelopeMatchesPersistedCapture`
checks parity, successful fact binding, and rejection of a changed digest. The
same-run/call/digest checks remain mandatory; this is not permission to treat
HTTP success as substantive task completion.

## Durable-progress recovery evidence

`bots_acceptance_driver.py --stage durable-progress` is the fresh, no-skip controlled
gate. Its JSON report names exact package/test pairs and required child cases;
zero tests, missing run/pass events, skipped descendants and unfinished packages
fail closed. See `tests/e2eboot/README.bots-acceptance.md` for explicit browser and
local Docker prerequisites and invocation.

`TestBotProgressProcessRestartAcceptance` kills an owned OS worker process, then
opens the same isolated SQLite store in a new process with an empty authorization
registry. Drained reads and writes require fresh authentication before continuing
the same run/session with monotonic usage and no replay. A write is settled only
with an exact out-of-band observed sink receipt; a bare `Verified` flag is not
positive completion evidence. In-flight writes wait for real lease expiry and
remain interrupted without a continuation offer or duplicate external action.
The pre-claim transition accepts only a bound, fully settled progress ledger,
never pending/uncertain dispatches, completed commits, or a mismatched binding.
Auxiliary employee-assessment model iterators reserve dispatches too: after the
work loop returns, their drained receipts must settle before final commit. The
settled-write restart case exercises that path, requires confirmed effect evidence
and employee assessment, then polls again and asserts exactly one final transcript
publication. A producer-only settlement boundary is insufficient.

Six-hour acceptance advances the employee controller clock, not lease, operation,
authorization or wall clocks. Controlled model scripts prove protocol wiring,
not model judgment. Host-process restart and disposable Docker Home validation
are distinct; neither proves a Docker-host restart or full tool-node overlay.
The optional real-provider, two-hour wall-clock soak, PostgreSQL concurrency and
Kubernetes tiers remain unverified; requested unimplemented optional tiers block
rather than skip or spend money. No production Bot or normal daemon is used.

## Initial-answer Docker continuation evidence

`TestBotInitialAnswerDockerContinuationReproduction` exercises the production
worker, HTTP title-only creation and approve-and-continue, real Docker retained
Home setup, and the unchanged production Prepare closure with only a controlled
model substituted. It requires exactly two model generations, the complete saved
owner answer, all five physical bootstrap documents in the second request, and a
persisted follow-up question on the same run. This is continuation wiring evidence,
not a paid-provider design-generation or OpenShell capability claim.

The owner answer is a structured JSON event inside a user-content text part.
Assertions decode the request and that event separately, compare the answer bytes
exactly, and check its approval/question/tool-call correlation plus the original
`ask_user` function-response receipt. Searching the outer JSON for a once-escaped
multiline answer is a false negative. `TestContinuationDockerSavedAnswerDecoding`
rejects truncated, extra-byte and literal-backslash-newline answers. The prior
raw-JSON assertion failed even though continuation returned nil at
17:36:00.781433Z with exactly two generations; that failure was not evidence of a
production continuation or persistence failure.

The test keeps its five-minute execution context. Physical documents are read
through the production file adapter immediately after Prepare and checked against
the second request; it does not repeat those Docker reads after final persistence.
Stream read/close tracing remains enabled. The intrusive additional read-only
Docker attach per helper is diagnostic opt-in only:
`ASTONISH_CONTINUATION_DOCKER_ATTACH_DEBUG=1`. No production timeout, stream EOF,
authorization, storage, or helper behavior is changed by this instrumentation.

On 2026-11-18, the first corrected local Docker run passed in 300.06 seconds
(including cleanup), with natural nil continuation/stream-close errors and no
context cancellation. It used `ghcr.io/sap/astonish-sandbox-base:dev` at image ID
`sha256:43727bdefe8bc3ed561e8316949e9c80ee09b534fd07b6bb5d02dd637074eabe`.
The final assertion completed only about 155 ms before its execution deadline.
A second unchanged run also passed in 296.92 seconds (298.609 seconds for the Go
package): continuation returned nil at 17:51:02.723989Z with exactly two
generations, then all five documents and both persisted approvals passed before
the 17:51:06.924101Z deadline. Neither run needed cancellation, substituted EOF,
or a timeout increase. Logs are `/tmp/astonish-continuation-assertions-docker-1.log`
and `/tmp/astonish-continuation-assertions-docker-2.log`; the prior false-negative
is in `/tmp/astonish-continuation-transaction-docker.log`. This is narrow functional
evidence, not a setup-latency performance claim.

## Agent-led working evidence

New `agent_led_v1` runs have optional read/update/evidence/check capabilities, not
legacy accepted-review prerequisites. A useful final answer is captured even when
optional items are unfinished: in-progress items become pending (never completed),
and the result is partial. No finish tool is required and no retry is scheduled.
Legacy assessment evidence below remains specific to the legacy protocol.

Source bodies stay in the scoped, append-only run transcript rather than being
copied into every candidate. Before the next producer model call, the adapter
flushes source references and typed access facts against that persisted transcript;
call ID, event, body digest and run identity must match. HTTP 200 establishes only
transport return; 429/failures are retained negative observations, not permanent
content vetoes. Source-retrieval errors must be distinguished from denied authority
and uncertain effects by completion handling. Metadata exhaustion returns an
explicit error instead of dropping evidence; evidence reads provide byte offsets,
length and truncation. A failed final provider call does not erase earlier facts.

Optional checks reserve a durable call receipt before spending tokens, release the
service mutex during the model call, then reload the current revision before saving
feedback. Interrupted reservations cannot replay. Cancellation/fencing prevents
late feedback mutation. Checks share the factory's already-metered model; cumulative
usage snapshots are recorded once for reporting, never charged again. Empty,
oversized, interrupted or tool-calling responses return check-unavailable feedback,
not a universal review failure. Existing negative feedback is append-only.

Factory-bound `BotChatResources.PreviousWork(context.Context)` supplies the previous
committed projection for this Bot. `ValidateWorkContinuation(context.Context,
store.BotWorkContinuationKind, uuid.UUID)` validates live same-Bot schedule/approval
references; absent wiring rejects these continuations. Neither callback grants
execution authority, accepts model-selected scope, nor creates a schedule.

Unit evidence includes `TestBotAgentAccessFlushedBeforeModelAndRetainedOnFailure`,
`TestBotAgentCheckConcurrentUpdateUsageAndCancellation`,
`TestBotAgentCheckMalformedAndOversizedFeedbackRecover`,
`TestBotAgentPreviousAndContinuationAreScoped`, and
`TestBotAgentUnfinishedItemsDoNotGateAnswer`. These use controlled models/stores;
they are not live-provider or restart/database acceptance.

## Budget-stop evidence

`bot.BudgetLimitError` snapshots token limit, accounted usage (including holds), remaining allowance and optional request estimates at enforcement under the meter lock. `BudgetFailureMessage` recognizes native typed errors, existing mandate token quota dimensions, and legacy budget sentinels—not error text. First-call rejection is not consumption. Unknown/overflow/runtime/tool cases receive a nonnumeric fallback; no current configuration defaults are consulted.

`BotChatRuntimeAdapter` freezes that explanation in `BotReport.Summary` and adds optional `Failure` (`kind=budget`, safe technical details). Native causes remain on `RunError`, with failed status and prior observed effects retained. Diagnostics contain selected enforcement facts, never arbitrary wrapped provider messages or request bodies; `RenderReport` indents them as code. No scheduler state or retry policy changes. Deadline cancellation and pre-admission failures retain their existing lifecycle; this is not a universal pre-claim/runtime reporting redesign.

`BotChatRuntimeAdapter` installs a per-attempt `bot.ToolOutcomes` ledger in the execution context. A trusted server tool calls `bot.RecordToolOutcome(ctx, ctx.FunctionCallID(), outcome)` **after** independently observing its effects. ChatRunner consumes that entry only when the corresponding current tool response arrives. ADK JSON-round-trips function-tool results, so attestations travel out-of-band rather than being reconstructed from result JSON. The launcher explicitly transfers only this ledger across its owner-context isolation boundary using `bot.WithToolOutcomesFromContext`; ambient viewer values remain discarded.

Model prose, tool arguments, remote JSON and serialized transcript replays cannot create ledger entries. They never populate `Changed` or `Unchanged`. Unknown outcomes remain `Unverified`, making a completed tool-bearing run partial rather than asserting success. Recognized verified outcomes can succeed; later execution failures retain already-observed evidence without changing the failure status.

Observations require an observation kind, nonempty source and summary, observation timestamp and actor. Exact repeated observations are deduplicated. Tools may attest both changed and unchanged observations, explicit unknowns, report artifacts and a server-observed next-run timestamp. A trusted implementation must not copy these fields from model output. A positive dispatch result alone is not evidence of an external effect.

Report artifacts include a nonzero artifact ID, captured bytes, SHA-256, a canonical relative path and durable Bot home ID. Runtime checks the digest, path containment and current Bot home before exposing the artifact or using its body. `scheduler.ResolveAdaptiveReportBody` reuses adaptive `astonish-report` marker extraction with these captured bodies, without any host-file read callback. A report body remains presentation content: parsing its prose never grants evidence or notification authority.

The resulting `store.BotReport` flows through the existing Supervisor commit and replay-safe Publisher. `NotifyOnChange` thresholds count the validated changed observations, not words in the final answer. No transport or delivery-authorization gates are weakened.

## Built-in file receipts

`write_file` reads back and compares actual file bytes in the same node invocation
before returning a SHA-256 receipt. It reports `content_changed` only when the
pre-write content (or absence) was observed: identical writes are `Unchanged`,
new/different content is `Changed`, and an unknown baseline remains unverified.
`load_file` hashes its existing metadata scan
and checks size/mtime consistency; it still returns no file body. Only the pinned
built-in sandbox adapter validates these narrow receipts and records server-bound
actor/session/call/time observations in the ledger. It never decodes ToolOutcome
JSON, accepts MCP receipts, or upgrades old nodes without receipts. No additional
tool dispatch, budget exemption or exact-action continuation expansion is added.
Load inspection does not attest browser download or create a durable report
artifact. Proposal capture reads back the saved proposal and attests only saved
for review, not applied.

`TestBotBuiltinFileOutcomesThroughRunner` reproduces the formerly partial result
using actual built-in dispatch, JSON node transport, catalogue/owner binding, ADK
and ChatRunner, with one node call and one tool usage per operation. Its transport
and model are controlled; it is not live container/provider acceptance.

## Bounded startup content reads

Production worker preflight closes its verified immutable-byte read operation at
runtime entry. The metered adapter owns a separate first-request operation across
resume validation, factory construction, transcript hydration and declaration
preparation. The factory borrows this operation without closing it; the bound
model/tool boundary invalidates it before generation or dispatch, and adapter
return closes every failure path. Later requests create separate operations.
Owner rebinding carries only this read state and its close hook, not viewer values.
Every SQL membership, mandate, lease, binding and budget check still runs. Guard
chains pass their bound operation to budget and isolation callbacks as well as
repository checks. No authorization result or mutable Home file is cached.

## Skill assessment format recovery

`botWorkJSON` permits at most one JSON-only format correction for skill orientation
and skill learning, as for work assessment. Both calls use the same selected skill
schema, original input, tool-free configuration and shared run budget. Prior model
text remains explicitly untrusted. Invalid JSON and strict schema decoding errors
(including unknown fields and wrong types) may use the same second call; no fields
are silently dropped. Correction instructions use static safe text, never raw
parser errors, and each attempt decodes into fresh storage. Syntax, schema and
citation correction share one two-call ceiling, not independent retry budgets.
Employee repair-feedback validation also uses that same slot: unknown repair kinds,
missing research lists, more than eight guidance items, blank items or items over
1024 UTF-8 bytes are rejected and may be corrected once. The prompt states these
bounds and the provider schema carries item count and character-length limits;
server validation remains authoritative for whitespace and UTF-8 byte limits.
The candidate identity must match before feedback correction. Original grounded
negative findings survive correction, and a second invalid response cannot publish
a review or artifacts. `TestBotEmployeeFeedbackBoundedCorrection` covers recovery,
exhaustion, immutable candidates and preservation of negative findings.
Wrong digests, semantic authority/provenance rejection, tool calls,
partial/interrupted streams and provider errors do not enable format retries.
Cancellation and authority/budget boundaries are checked before correction; usage
from both calls is retained. There is no fenced-JSON extraction or task replay.

`TestBotSkillJSONFormatRecovery` reproduces the previous one-attempt regression
for both prompts and covers the bounded failures. `TestBotSkillJSONFormatRecoverySharedBudget`
uses the real BudgetLLM decorator to verify both-call charges and correction
admission against the original allowance.

`TestBotSkillRuntimeHTTPAcceptance/{personal,team}/format-recovery` starts with
malformed orientation, corrects with the identical schema, saves the skill before
production, fetches an actual temporary HTTP source exactly once, then also
recovers malformed learning. It checks the active skill's observed source revision,
a succeeded run, and exactly one delivered answer in Home SSE on repeated readback
and after another worker poll. Repeated malformed orientation remains bounded to
two calls with zero tools and no skill. The strict controlled gate is
`python3 tests/e2eboot/employee_http_acceptance.py --skills-stage runtime`.
This is controlled worker/HTTP/SQLite evidence, not live provider or daemon proof;
no existing user Bot is mutated.

## Content citation recovery evidence

`TestBotContentQualityHTTPAcceptance/{personal,team}/citation-repair` exercises
owner HTTP admission, isolated SQLite, worker and ChatRunner with one actual HTTP
feed fetch: bad source quote → same-input/schema reviewer correction → unsupported
claims/off-topic findings → existing producer repair → valid review → exactly one
Home publication. `citation-only` needs no producer retry; `citation-exhausted`
stops after two reviewer calls with no rejected content/artifacts and no tool replay.
`TestBotContentCitationRecovery` covers unknown refs, missing coverage, retained
negative findings, wrong-digest non-recovery, cancellation/budget before correction,
shared actual usage accounting and the shared format/citation correction ceiling.
Errors contain only typed reasons, indices and hashed identifiers. No live provider
judgment, deployed daemon or existing Bot was exercised or changed.

## Acceptance coverage and limits

`TestBotRuntimeReport` runs the real ChatRunner with controlled tools and tests verified, unverified, JSON-spoofed, invalid and foreign-home results. `TestBotRuntimeHTTPAcceptance` uses real HTTP handlers, SQLite stores, scheduler admission, daemon worker, launcher and ChatRunner. It exercises distinct scheduled occurrences, duplicate admission, approval reconstruction, distinct controlled filesystem execution directories, captured artifact publication and change-threshold notification replay protection.

The home backend, isolation provider, model and notification endpoint in this journey are controlled fixtures. It is not proof of production container isolation or an external provider's delivery. Native tools that do not explicitly record independent outcome metadata remain unverified; no generic tool success is upgraded to verified evidence.
