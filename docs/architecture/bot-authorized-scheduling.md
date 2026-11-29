# Source-authorized schedule operations

The schedule-control runtime is a trusted composition capability, separate from generic operation persistence and manual control-proposal review. Construct it with `entstore.NewBotAuthorizedOperationRuntime`, the current mandate policy resolver, an issuer-policy source authorizer, and candidate readiness checker. Nil callbacks fail closed.

## Synchronous Employee coordinator

Daemon source commits use a server-only context marker and persist private
`EmployeeScheduleCoordinator` ownership only for captured schedule operations in
Home-interactive terminal runs. `CoordinateEmployeeSchedules` applies the exact
source-linked operations directly after supervisor return, then independently reads
the committed operation and scheduler job. Enabled requests require both `Enabled`
and `NextRun`. Applied replays retain their original revision. Cancelled, interrupted
or failed sources do not activate their capture. Definitive typed denials become
cancelled operation receipts; ambiguous/busy records are not blindly reapplied by
pending polling. The legacy pending drain skips marked schedule sources entirely.
Only marked application suppresses the separate runtime receipt publication.

The daemon then prepares and claims the original private presentation envelope and
uses `NewBotEmployeePresentationFactory` with the stored provider/model and original
accounting ledger. It completes presentation before reconciling publication; no fresh tool
lease or execution allowance is issued. Readiness failures carry a typed unsupported
category and retain their private underlying error for trusted diagnostics; they
are not converted to a background readiness retry. `TestEmployeeSynchronousScheduleHTTPAcceptance`
uses real loopback admission and the production shared Employee/private Chat runtime,
with native scheduling and proposal routes in both scopes. Its final model callback
requires terminal lease release, the exact applied operation, independently matching
enabled job/NextRun, and no tools before it generates digest-bound JSON. The fixture
also requires the production `evidence_bound_v1` Work contract and zero
`BOT_WORK_PENDING_REVIEW_V1` model assessments for fresh validated private captures.
The typed tool arguments are the turn model's schedule selection; enqueue validates
and persists the exact immutable payload. Private schedule completion mechanically
binds the settled runtime capture to its candidate under the original lease/CAS,
recording enqueue completion separately from still-unverified application. It does
not make another semantic model judgment against older history or impose a new
execution allowance. Only settled, runtime-bound enqueue-only captures qualify;
unknown or uncertain effects and mixed changed/artifact work retain ordinary
fail-closed content review. A later private worker policy denial with a bound
pre-dispatch nonexecution receipt does not invalidate a previously captured
schedule. Fully observed private finals retain that capture for mechanical
completion; missing responses, mixed native errors, foreign receipts and uncertain
effects still fail closed. This does not grant
`get_bot` permission or claim that enqueue has applied the schedule. The coordinator still
applies and independently verifies only after source commit; no pending capture is
called an applied schedule. The focused HTTP gate passes with controlled models and
isolated temporary SQL stores; it is not a live-provider or deployed-daemon proof.
Store coordination tests cover personal/team success, denial, duplicate replay and
exclusion from later activation. The focused HTTP gate also covers readiness,
cancellation, restart and original-limit scenarios.

### Original authority expiry contract

`TestEmployeeOriginalAuthorityExpiryContract` owns `<personal|team>/original_expiry`,
replacing the timing-sensitive `original_expiry` synchronous model callback. A real
HTTP/private-worker capture leaves its original four-second mandate and running
production-TTL lease intact. Exact-byte closed-store copies freeze durable observation
through setup, reject the original mandate at its exact expiry, deliver the supervisor
cancellation explicitly, and require source commit denial with no changed run or job.
Premature recovery conflicts while that original lease is live. SQL close/reopen and
recovery at its original lease expiry interrupt the source and cancel its pending
operation without replay, renewal, quota changes, applied receipt or final Home speech.
The separate `TestEmployeeOriginalAuthorityExpiryFrozenClockNegativeControl` explicitly
simulates setup longer than a two-second TTL, contrasting a wall-progressing clock
with frozen validity and exact-boundary denial; no real delay is used. The Employee
contracts and delivery manifests require both tests and both scope/expiry leaves.
This proves controlled durable authority/recovery contracts, not wall-timer delivery,
abrupt process death, deployed-daemon or live-provider behavior.

### Eventual terminal-stage recovery

Before publication reconciliation, synchronous owner requests and owner-authenticated
maintenance polls page through terminal Home sources with the exact persisted
owner/org/team mandate identity. They coordinate only the original source-linked
schedule operations and prepare/revalidate the existing private presentation. An
applied operation is independently read back, not replayed; definitive expired
pending operations cannot activate later. No lease, mandate expiry, provider/model
pin or execution allowance is renewed.

Recovery deliberately does **not** generate a final or adopt a pending/claimed
zero-turn presentation: its deterministic claim/dispatch identity does not prove
exclusive caller ownership. Started and settled-but-uncompleted turns likewise
never replay the model. Until the original stored `AuthorityExpiresAt` barrier,
they remain pending publication so a concurrent live final can finish. At that
barrier, preparation durably marks unfinished presentation unavailable while
preserving the original reservations, settlement, usage, source digest and
operation receipts. Completed/unavailable presentations then use the existing
idempotent publication pipeline; verified artifacts remain independently eligible
for file-only publication and scoped access. A losing factory/reservation caller
must not mark a live winner unavailable.

This is delayed convergence, **not immediate crash recovery**: publication requires
a subsequent authenticated owner poll after original authority expiry (and valid
current scope access). Long original authority TTLs mean equally long abandonment
waits. No synthetic assistant fallback is published for an unavailable final.
`TestEmployeeSynchronousScheduleHTTPAcceptance` retains the no-artifact
`crash_private_capture` boundary, where source commit has not occurred, and the
ordinary native/proposal and progressive scheduling journeys. The five post-source
commit boundaries belong to `TestEmployeeScheduleArtifactCrashRecoveryHTTP`:
`<personal|team>/crash_before_coordinate`, `crash_applied_before_presentation`,
`crash_schedule_committed` (zero-turn claimed), `crash_presentation_started` and
`crash_presentation_settled` (settled before completion). One real loopback
HTTP/private-worker/artifact journey per scope creates a closed SQL and retained
Home seed; independent rows copy its exact bytes into owned temporary roots and
execute the production coordinator and presentation APIs to reach their boundary.
Rows do not repeat model admission, edit SQL/receipts, or infer a boundary from the
seed's PASS. Each row checks exact source/operation identity, closes/reopens its own
store, and invokes production Poll without the original caller registry or model
replay. Publication retry and scoped HTTP download are checked after deleting the
mutable Home artifact, proving retained content delivery.

`TestEmployeeScheduleArtifactChangedJobExpiryHTTP` uses the same seed strategy in
both scopes and retains four leaves per scope:
`<scope>/<crash_applied_before_presentation|crash_schedule_committed>/<next_run_advanced|owner_disabled_updated>`.
These rows mutate the committed job through the scheduler store, require independent
readback conflict, and preserve both the historical applied receipt and the changed
job through expiry. Both matrices preserve original authority, quota, model pins,
paid-turn reservations/settlements and report digests. The copy helper walks an open
`os.Root` filesystem, rejects nonregular entries, and uses root-relative reads/writes
for both roots without lint suppressions. It is a test-owned closed-snapshot copy,
not a production backup/restore API or a claim of abrupt process-kill recovery.
The redundant no-file variants are not separate required cases. A poll during a
live final remains exercised by the shared scenario. Isolated fixtures persist
four-second TTLs at original issuance and advance a shared test clock beyond the
original expiry; production authority records are never edited or renewed to
accelerate recovery. These controlled HTTP/store fixtures establish source-level
contracts, not deployed-daemon, paid-provider or physical-container acceptance.


Final presentation separates `operations` (terminal outcomes) from
`preapplication_context` (the older source report, private workers and history).
The Employee must use matching verified receipts for the current result, not
repeat an earlier pending acknowledgment. Definitive failed/blocked/cancelled
operations are reported without claiming activation; source sequence/time/digest
remain immutable even when presentation is unavailable. Tools-disabled failure
communication retains original expiry, revocation and cumulative-accounting checks;
production accounting does not enforce historic token/tool/runtime quotas.
When it cannot run, neutral terminal state remains visible without assistant fallback.
The opt-in `TestBotEmployeeRealScheduleHTTPAcceptance` uses a live provider and
production HTTP/worker/coordinator, independent enabled-job/NextRun readback,
pre-attached live SSE and stable history/reconcile publication checks. Its Home
transport is controlled, not physical Docker/Kubernetes execution.

## Authority and capture

`EnqueueAuthorizedOperation` accepts a live worker lease, its source task mandate pin, stable key and a typed schedule create/edit/pause/remove payload. It verifies the lease before exposing canonical source text to the trusted authorizer, then verifies again in its scoped transaction. The source must be an authenticated-owner manual run with an actual user event and matching persisted digest. The issuer authorizer receives canonical plaintext and protected direct-owner-message provenance, not model-provided consent claims. Ordinary natural-language messages need no `schedule_command` envelope. The existing turn model selects a candidate contextually; no regex or second model claims to prove semantic intent. The issuer checks exact own-control tool resources under trusted mandate configuration, while storage enforces bot scope, live source lease, immutable payload and concurrency/authority boundaries. Title-start provenance is distinct and cannot authorize recurrence; missing legacy provenance also fails closed. HTTP does not accept a schedule-grant DTO.

A private immutable `authorized-schedule-grant` record binds source run/user/event/digest, payload digest, schedule-control purpose and captured root revision/version. The original task mandate remains task-purpose. This bounded issuer transition does not issue future scheduled execution pins or expand task permissions. Current membership, revocation, expiry and operator limits are checked again on apply.

Pending operations are immutable outbox revisions with deterministic operation/trigger/job identities. Generic operation creation cannot supply provenance; generic transitions cannot mutate issuer-owned records. Legacy operations without provenance remain readable but cannot enter the schedule executor.

## Owner request versus redundant consent

The effective Bot system prompt, Bot-specific job-scheduling guidance and `schedule_job` description agree: an explicit owner request for recurring work within the current bounded mandate proceeds to the scoped schedule adapter. Use the task and cadence already supplied in conversation. For example, when the preceding task is known, “send this here every minute” needs no second “yes, every minute,” mode questionnaire or generic proposal review merely because output may repeat or be frequent. Home delivery needs no external recipient.

This is model guidance, not an authorization shortcut. Runtime minimum interval, authority expiry, source provenance and exact-operation checks remain authoritative. Historic execution quotas (including public-research call caps) are accounting metadata, not stopping limits; a thirteenth permitted search must not fail because twelve calls were retained. Clarify genuinely ambiguous tasks/cadences or unknown destinations; honor cost/policy limits and `RequireAuthorization`. External effects still require their own authority; legacy non-mandated review and control-only restrictions remain. A queued operation is not an applied schedule. The prohibition on parsing prose as consent concerns bypassing typed authorization or synthesizing an approval, not refusing a clear owner request to call the guarded adapter.

`TestBotRoutineScheduleConsentPrompt` covers interactive Chat and Home turns plus control-only/background exclusions; `TestSchedulingGuidanceRoutineConsent` covers the guidance override. `TestBotFactoryRoutineScheduleConsent` checks the effective provider system instruction and scoped tool description while preserving the natural user turn. These prompt contract tests do not prove a live model's choice. The unchanged controlled `TestBotAuthorizedScheduleHTTPAcceptance` separately exercises natural-language HTTP admission, pending capture, worker application and zero approvals in both scopes.

## Schedule update protocol

`update_scheduled_job` uses a Bot-specific closed input schema, not the ordinary Chat update schema. Supply the existing `job_id` and at least one **top-level** patch field: `enabled` (boolean), `schedule` (nonempty five-field cron), or `timezone` (nonempty IANA timezone). Omitted fields preserve existing values; explicit `enabled:false` pauses recurrence. Empty/id-only, null, nested-patch, name and instructions arguments are rejected. Internal adapter validation still rejects empty mutations independently of the provider schema. Legacy non-mandated edits remain disabled-save reviews, with enable/disable reviewed separately.

This tool does not change task instructions. A preference-only memory request should capture memory and finish, not rewrite, replace or remove schedules. A separately requested responsibility change needs its supported control operation and existing authorization, not create/remove as a workaround. This guidance does not make pending memory applied or excuse an invalid tool outcome. Application uses the source-terminal and authority barriers below; a later operation receipt never rewrites a failed or partial source report as succeeded.

`TestBotScheduleUpdateProviderContract` exercises the real LiteLLM/OpenAI transport against a local controlled endpoint: the outgoing schema contains the supported fields and requires a patch, and incoming unknown/nested arguments remain intact until executable validation. `TestBotScheduleUpdatePatchBoundary` covers both storage scopes, invalid patches, explicit false, preservation of task/cadence metadata and no mutation on capture. `TestBotPreferenceOnlyScheduleGuidance` covers Chat, Home and background prompts. These tests are not evidence of fresh live model behavior.

## Verified enqueue is not applied scheduling

`botScheduleTools.enqueue` and mandated `propose_bot_control` schedule-create/edit/remove calls share `recordScheduleCapture`, which independently calls `ReadAuthorizedOperation` after enqueue. Both routes use the same authorized-operation factory, actual request mandate pin, source lease and exact call identity; the control payload's supplied revision and schedule bindings are preserved, not inferred. An eligible direct owner request therefore captures an authorized pending operation rather than a manual-review proposal or another confirmation. `schedule_pause` on the proposal route remains rejected with priority-pause/native-update guidance, and targeted resume remains separate. Non-mandated proposals and true source/policy denials are unchanged. `verifyScheduleCapture` checks the returned operation against the durable pending record, requested payload, mandate, idempotency key and source provenance (including the payload digest). Missing, unreadable or mismatched records produce no trusted outcome. A pending-shaped JSON result or operation ID alone is not evidence.

Only successful read-back records a server-only `bot.ScheduleCapture` in the current call's `ToolOutcomes` ledger. The ledger snapshots the capture and consumes it once; ADK's serialized result metadata cannot create an attestation. The runner checks the run/owner identity, operation ID and pending response status again and rejects receipts mixed with changed-schedule, artifact or next-run claims. This works for direct scheduling calls and `execute_tool` without tool-name success exceptions.

The source report records an unchanged observation with a `bot-operation://<bot>/<operation>` source and a server acknowledgment that the operation is durably queued and pending. That acknowledgment takes precedence over a model's premature “Done” summary. It does not set `Changed` or `NextRunAt`, hide unrelated unverified effects, or assert that the scheduler has changed. The later worker-committed receipt remains the authoritative application result in Home.

Regression coverage: `TestMandatedScheduleControlUsesAuthorizedCapture` exercises create/edit/remove through the production durable issuer in personal/team fixtures, checks canonical source authorization, exact saved payload/revision, source-busy application, denied requests, and mismatched independent read-back without a manual proposal. `TestBotProposalMandatedScheduleSchema` preserves revision, closed-field and payload-union boundaries. `TestScheduleCaptureLedgerSnapshot`, `TestBotScheduleToolsProviderDurablePending`, and `TestBotScheduleCaptureOutcome` verify the ledger snapshot, independent read-back and runner rejection boundaries. `TestBotAuthorizedScheduleHTTPAcceptance` also checks pending-only source success despite premature model “Done”, and that the linked applied receipt follows source termination.

## Scoped schedule discovery

`botScheduleTools.list` reads only the current Bot's version and bound scheduler rows. All binding checks (owner, Bot, trigger, version) must pass before it records an unchanged observation in the server-only `ToolOutcomes` ledger. The source binds scope, Bot, run and exact function-call ID. Empty results are completed reads, not proof of a pending operation; failed/missing reads do not attest success. JSON returned by a model or same-name tool cannot mint this record. The runner consumes it once through existing read accounting, without a tool-name exemption or changed/next-run claim.

Bot schedule names are generated identifiers, so filter words match case-insensitively across the authorized trigger's task instructions as well as its name, ID and mode. All words must match. This is scoped keyword filtering, not semantic intent authorization; it never searches other Bots or the Bot-wide charter. IDs and result schemas remain unchanged. Filter misses explicitly distinguish no match from no schedules.

`TestBotScheduleListReadOutcome` checks both scopes, exact-call single consumption, empty/unbound reads, failures and binding mismatches. `TestBotScheduleListResponseCannotMintRead` rejects forged JSON and wrong-call observations. The cadence stage of `TestBotAuthorizedScheduleHTTPAcceptance` uses real HTTP admission, factory/runner and worker with a controlled model: filtered list → update using the returned trigger ID → independently read durable pending operation while the original job is unchanged → source termination → applied receipt and enabled two-minute job, with no approvals. Personal uses native calls; team uses `execute_tool`. These are source-level runtime tests, not fresh live-provider acceptance.

## Provider declarations and restored history

`newBotWiredChatAgent` exposes the mandate-filtered, owner-bound native instances together with Chat's discovery/dispatch bridge. The same bound instances populate `ToolIndex`; `botBoundTool.ProcessRequest` replaces ADK's raw executable registration with the wrapper. Direct scheduler calls from restored history therefore work **when currently authorized**, and `execute_tool` reaches the same scoped adapter. Historical calls are not permission grants. `TestBotSchedulerDispatchRestoredHistory` reconstructs real factory/runner resources over stored history in both scopes, checks the provider declarations and dispatch wrapper, verifies one read per direct/bridge call, and rejects foreign scheduler rows and an excluded native call.

A paused owner turn has a narrower operation-purpose mandate: `pausedControlConstraints` retains exact `propose_bot_control`, `ask_user`, **`list_scheduled_jobs`**, and selected typed control-operation resources only when present in the admission policy. Pause stops autonomous work, not authorized inspection of the current Bot's own control metadata. This filter is an intersection, not a new grant: finite limits, current policy/membership, revocation, live run binding and caller checks remain enforced. Shell, network, task execution, scheduler create/edit/remove, wildcard and future similarly named resources do not survive pause. Existing mandates are not upgraded.

The native listing and `execute_tool` paths use the same guarded own-Bot adapter, including owner/Bot/trigger/version checks and unchanged exact-call read evidence. Listing neither enables a job nor sets a next run. A requested targeted `resume_tasks` remains a distinct authorized operation: map the returned **trigger ID** to the matching current control-state **schedule ID**, then supply only that ID in `resume_targets.schedule_ids`. Other disabled schedules remain inert. Do not reconstruct a generic scheduler or widen dispatch from history. Pending operations still require source termination and later authorized worker application; source termination is not a `RunSucceeded` check, and a tool failure must not be relabeled as success.

`TestPausedScheduleReadMandate` covers durable paused issuance in both scopes, absent permission, unchanged limits, foreign references, wrong task purpose, policy removal and revocation. `TestPausedControlConstraintsExcludeAutonomousTools` covers exact classification. `TestBotPausedSchedulerDispatchRestoredHistory` covers native/bridge listing, foreign rows, excluded/future tools and revoked authority through the factory. The paused stage of `TestBotAuthorizedScheduleHTTPAcceptance` performs actual loopback HTTP owner admission → factory/runner listing → target learned from list plus current metadata → pending resume → worker application. It checks disabled state before and after capture, exact-call read evidence, the selected enabled job and the unrelated disabled job. Model choices and compute are controlled; this is not deployed or paid-provider acceptance.

## Atomic application

Application waits for `source.Run.Status.Terminal()` and the root ActiveRun barrier to be clear, not specifically `store.RunSucceeded` (`pkg/store/entstore/bot_authorized_schedule.go:162,195`; routine application uses the same terminal predicate in `bot_authorized_routine.go:211`). Terminal state clears a lifecycle barrier; it is neither evidence of a successful source tool nor authority by itself. Source outcome/report and later operation application are distinct durable facts. Readiness evaluates the current Bot and candidate version outside the transaction; both snapshots and the private grant are rechecked before writes. A root CAS fences version/revision/sequence and the no-active-run barrier **before any scheduler mutation**, so concurrent PostgreSQL applicants cannot both insert the deterministic job identity. A losing CAS returns the retryable `ErrBotConflict`; an already-applied replay returns its original receipt. No unique-constraint error is treated as successful application.

Occurrence acknowledgement preserves its exact persisted due-time CAS and changes only runtime fields. Its typed Ent update either sets the next occurrence or clears it, never both (PostgreSQL rejects duplicate assignments).

The transaction writes the immutable version, target scheduler state, receipt revision and publication intent. Unrelated jobs receive only version rebinding: their effective Enabled and NextRun are retained exactly, including disabled jobs with retained due dates. Paused/stopped roots are never resumed. Readiness or mutation failures leave the queued operation unapplied; retries cannot produce duplicate job identities or receipt intents.

Finite count, minimum recurrence interval and daily frequency bounds are checked over a year-plus-day horizon (including DST); runtime dispatch quota is separately enforced by mandate admission/reservation. Schedule operations cannot smuggle hook credentials, goal bindings, external delivery or configuration changes.

## Temporary daily admission exhaustion

The scheduled daily dispatch allowance is a retryable admission boundary, not a
terminal authorization denial. Exhausting it leaves the job enabled and preserves
its exact due occurrence/`NextRun` for retry. When the Bot persona's local calendar
day advances, the same occurrence may be admitted once under current authority and
normal idempotency checks; it does not acquire a new grant, duplicate run or catch-up
backlog. Permanent expiry/revocation/policy denial retains its terminal handling.
This change neither enables disabled recurrence nor makes Bot creation schedule work.
Deterministic personal/team time-advance fixtures exercise admission and recurrence
state; they are not evidence of a deployed scheduler or timezone-provider behavior.

## Queued occurrence reconciliation

Authorized schedule application reconciles already-admitted, unclaimed cron and goal-deadline runs inside that same root-CAS transaction. An edit that changes the trigger (including cadence, timezone or instructions), pause, removal, or effective disabled job cancels its obsolete queued occurrence with a terminal timestamp and durable run-state activity. Older stranded versions are cancelled conservatively rather than assigned today's authority.

An occurrence from the immediately preceding version may be rebound **in place** only when the complete enabled trigger is unchanged, its admitted instructions still match, and its bound scheduler job is effectively enabled at the new version. Only the run version changes: run/session identity, occurrence timestamp, request hash, idempotency/dispatch identity, mandate pin and caller ceiling remain unchanged. No second admission, redispatch or refreshed grant is created. Current policy, expiry, revocation and worker-identity checks remain required before execution.

Started or previously leased records are not repurposed. Claim/admission and reconciliation share the root write barrier; row updates additionally compare version, queued status and empty lease/fence. Manual runs and terminal history are untouched. Unrelated scheduler rows retain their exact effective enabled and next-run state. Queue updates, lifecycle/version writes, sequence allocation, run-state activity and the applied-operation receipt either commit together or roll back together. This is prevention/reconciliation on authorized schedule application, not a startup migration or permission to replay existing live queues.

`TestBotAuthorizedScheduleQueuedReconciliation` exercises due occurrence admission followed by edit/pause/remove/create, cancellation versus unchanged rebinding, disabled unrelated jobs, stale worker rejection, current policy and revocation, duplicate replay, active-lease fencing, and injected receipt failure with run/root/version/scheduler rollback in both SQLite scopes. `TestIntegrationPostgresBotQueuedScheduleReconciliation` covers edit/create/pause/remove, historically disabled unrelated schedules and forced claim interleaving against the guarded disposable PostgreSQL fixture.

## Progress-driven occurrence coalescing

For a version explicitly using `progress_v1`, scheduled admission finds an open assignment for the exact Bot and trigger while holding the root transaction barrier. Queued/running/waiting work and suspended/reconciling progress keep that assignment open. A new tick returns typed `BotAdmissionCoalesced`, links its immutable occurrence receipt to the existing run, and acknowledges/advances the scheduler row atomically without another run, dispatch or daily admission charge. Different triggers retain distinct assignments but share the Bot execution slot. Legacy versions retain their saved admission semantics.

Current lifecycle and scheduled authority checks precede new coalescing; a paused or unauthorized tick is not reported as successful. Exact occurrence replay returns its saved receipt even after pause. Coalesced ticks do not form a catch-up backlog. `TestBotProgressScheduledAdmissionHTTP` exercises production scheduler callbacks and actual loopback HTTP reads in both SQLite scopes: thirty ticks span queued, running and suspended states with one logical run and a daily cap of one, followed by pause denial and receipt replay. This controlled test does not establish deployed worker continuation or live-provider execution.

## New occurrences after interrupted work

An interrupted progress-mode occurrence does not permanently occupy its schedule
when the durable evidence proves a new occurrence is safe. Admission requires a
complete, bounded dispatch ledger and an exact old-run/fence/Home physical teardown
receipt. Pending model calls are allowed; pending tools, uncertain tool outcomes,
missing receipts and malformed/incomplete ledgers remain held. This is admission
of a new future occurrence, not replay or continuation of the old run. Earlier
coalesced ticks stay acknowledged and never become a catch-up backlog. Old run
status, report, usage and conservative quota reservations are not rewritten.

Recovered interruption can confirm teardown without an active-run pointer only
when the persisted recovery marker, activity, immediate successor fence and empty
lease agree. Verification is rechecked before commit to protect newer work. A new
scheduled employee receives bounded typed metadata about its latest earlier
terminal occurrence on the exact same trigger, including interruption even when
no final work projection or finished timestamp exists. This context cannot grant
old authority, overwrite the new assignment or authorize replaying uncertain actions.

`TestBotRecoveredScheduleCleanupHTTP` covers worker recovery/cleanup and admission
in personal/team SQLite. `TestBotScheduledNewRunProcessDockerAcceptance` additionally
kills an owned worker during a model call before its first checkpoint, reopens the
store in another process, honors lease expiry, and verifies that a live Docker
container blocks admission. After explicit harness removal and production teardown
verification, a real future tick creates a distinct run/session; the controlled
model sees the interrupted predecessor and publishes one result. Old accounting
is retained. This passed on November 17, 2026; evidence is in
`.tmp/new-run-process-acceptance-evidence.md`. It is real subprocess/Docker proof
with deterministic model adapters, not a production daemon restart, paid-provider
judgment test or automatic container-removal test.

## Receipts and publication

The typed schedule receipt records source linkage, observed trigger/job identity, version, removal and effective enabled/next-run state. It is written only after those postconditions are observed transactionally. Existing report publication drains the committed intent after commit and deduplicates its Home event. Reserved-key and applied-operation checks distinguish receipts from ordinary source reports; receipts are not suppressed by a prior conversational reply and never authorize external notifications.

## Verification

Personal and team SQLite tests cover source-busy queuing, exact idempotent replay and payload conflicts, revoked authority, semantic denial, schedule limits, create/edit/pause/remove, unrelated disabled-job preservation and version rebinding, and paused-root non-resumption. Failure injection after scheduler writes proves transaction rollback and retry safety; tampered canonical source digest blocks application. A connection-close/reopen test verifies the pending outbox, persisted applied receipt and NextRun, and deduplicated Home publication across two reopen cycles. A policy change during readiness is rejected by the transaction-local recheck.

`TestBotAuthorizedScheduleHTTPAcceptance` exercises both scopes over HTTP with natural-language-only admission and the actual `execute_tool` → `schedule_job` adapter. It asserts zero approvals, one enabled job with NextRun, closes the turn registry and database, reopens storage, invokes the multi-tenant scheduler lane and worker, and observes both schedule and run receipts in Home. Model and compute are controlled; that HTTP test does not verify deployed/live infrastructure. `TestIntegrationPostgresBotEmployeeOperations` separately exercises real routed PostgreSQL personal/team schemas: 12-way apply and occurrence races, injected transaction rollback, connection-close/reopen replay, scheduled-task quota reservation and ceiling enforcement after reopen, revocation, and permanent-delete metadata cleanup. It uses an explicitly guarded disposable loopback server. Database fixture teardown is not evidence of physical bot-home purge.

## Current recorded verification — 2026-11-09

`.tmp/employee-latest-postgres-final.md` records the combined `-race -count=3` selector `^TestIntegrationPostgresBot(Latest.*|QueuedScheduleReconciliation|EmployeeOperations|MandateModelReservation|FixtureReopenClosesPools|ControlProposals|MemoryAttributedUpdateGuard)$`: **210 named RUN/PASS records, zero failures/skips**, across real routed personal/team schemas. Separate API `TestBotRoutineCaptureOutcome` passed 24 named records over three repetitions, preserving pending-only source reports and rejecting forged/mixed receipts. Counts include parents/repetitions, not distinct user journeys. `.tmp/employee-postgres-repeat-fix.md` already records passing combined-plus-lifecycle and exact-original queue/employee/model race runs after the fixture-pool cleanup fix; original failures remain historical, not waived or current failures. Owned PostgreSQL cleanup passed; no live PostgreSQL employee deployment is claimed.

The [seventeen-check owned live proof](bot-release-checklist.md#employee-operations-final-gate-boundary--2026-11-09), recorded in `.tmp/employee-writer-live.md`, includes natural schedule creation, offline restart/tick, cadence edit, pause/resume and historical-disabled-schedule preservation on one fresh candidate, plus local exception denial/approval and physical deletion/peer preservation. It is not broad deployment acceptance. Production external-effect exception/reconciliation remains blocked: the [four-case loopback gate](employee-external-uncertainty-acceptance.md) uses controlled in-memory approvals and test-only classification, not human UI or durable production restart. A reviewed bounded provider/resource adapter and durable key/receipt protocol need design; no arbitrary grants, plan completion, user-daemon changes or Kubernetes verification follow from these passes.

## Boundaries

The daemon installs actual run-bound schedule capture adapters in the mandated catalogue. Only these installed adapters receive verified read/capture classification; generic tools and external effects retain their existing policy. The worker drains pending operations after source completion and checks candidate readiness separately from current-version activation. Future task pins are private, exact schedule bindings and do not inherit own-control resources. No new UI, approval auto-acceptance, or user daemon is introduced. Existing manual proposals and ordinary Home reports retain their behavior. Consumers must report queued versus applied truthfully and must not claim successful scheduling on enqueue alone.
