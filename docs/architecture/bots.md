# Bots Architecture

## Shared retained files and safe warm execution

New Bots use the persistent Linux file service on the deployment's one shared
Docker named volume or Kubernetes PVC. `BotFileService` registers a versioned
binding using the canonical Home session UUID and generation UUID:
`v1/orgs/<org>/{users,teams}/<owner>/sessions/<home-session>/<generation>/`.
Workload-visible bytes live in `public/`; protected content, knowledge, Task state
and receipts live in separately confined `private/`, with service-only durable
operation controls in `control/`. Compute mounts only its public subtree.
Authenticated API/tools resolve current owner/team membership and exact saved
binding, not a viewer-selected path or model-authored storage reference. Read/list,
preview/download and protected storage maintenance do not start execution or
per-operation helpers, and Files refresh does not renew compute idle time.

There is **no Bot migration or legacy Bot adapter**. Existing development data is
not adopted, rewritten or deleted. Released **Chat** sessions instead retain
explicit legacy adapters and their recorded recipe/storage, including historical
compute-dependent arbitrary-rootfs access; this exception is not a universal
compute-independent read guarantee. Older attachment descriptions below apply to
legacy/source adapters, not new shared Bot storage. Local Code stays host-backed.

Managed compute is daemon-owned, owner/recipe-scoped and reusable only after exact
clean release. Each assignment receives fresh run UUID/epoch authority bound to
physical incarnation; durable Bot admission/release controls pin immutable container
ID/pod UID. The protected Linux supervisor enforces cgroup v2 descendants, idmapped
public mounts and UID/GID 1000 without exposing private state or its socket/worker
binary. Seal, cancel/join, empty-cgroup proof and scoped-authority revocation precede
warm confirmation. Quiesced alone is not WarmIdle. Failed joins, transport loss,
cancellation or uncertain restart state require fencing and exact teardown rather
than handoff/replay. Stale cleanup cannot kill successor authority.

Verified warm compute stops after inactivity without deleting retained files;
active operations cannot be idle-evicted. Studio settings/model/catalog Reset does
not close the borrowed execution owner. Resource release does not change the
existing immutable artifact/report three-signal gate, atomic canonical final/status
commit or zero post-final assignment dispatch. See [backend boundaries](sandbox-backends.md#current-shared-storage-and-managed-compute-boundary)
and [acceptance evidence](testing.md#shared-files-and-compute-acceptance--2026-12-09).
Docker acceptance is recorded separately; live Kubernetes remains prerequisite-blocked.

### Retained Home retirement is not warm release

A SQL executor marked **Released** has relinquished assignment authority; it does
not prove that its warm container or pod is physically absent. Authorized Home
retention/deletion must reconcile surviving compute before the separate signed
file purge. `BotHomeManager.Delete` first authorizes and validates the exact saved
Home, then projects its SQL personal/team scope into cleanup context bound to that
full backend binding. Personal ownership remains the UserID even when authenticated
OrgID/TeamID metadata is present; team ownership remains TeamID. The projection
neither changes tenant metadata nor rewrites the ComputeRunToken. Historical
empty-scope internal callers assert no projected ownership; trusted backend callers
use their canonical storage binding instead, never token-derived owner inference.

Kubernetes retirement permanently closes admission for the exact Home generation,
freezes pod UID/resourceVersion and full run token, and rechecks live authorization
before UID/resourceVersion-preconditioned destruction. Only positive physical
absence, joined local transports and retired attachment/recovery metadata permit
purge. Stale cleanup cannot destroy a replacement or successor epoch. A missing
attachment/recovery ledger leaves a durable missing-history marker and blocks purge
permanently; an empty scan is not recovered history. There is no migration,
reconstruction/adoption shortcut or automatic deletion of old development data.
The configured persistent file service is a legitimate shared-root attachment,
positively identified by its endpoint pod UID, authenticated command/key and exact
mount—not by labels alone. Other ambiguous/shared-root attachments block cleanup.

Retirement preserves the original scoped hierarchy and immutable file references:
`v1/orgs/<org>/{users,teams}/<owner>/sessions/<home-session>/<generation>/`
with distinct `public/`, `private/` and `control/` roots. Compute reconciliation does
not start a file helper or rewrite storage paths; signed purge is separately
reauthorized and never removes siblings or the shared volume/PVC.

New managed Docker/Kubernetes Homes classify storage from the just-authorized
Bot's explicit `Scope`, not from ambient TeamID: personal Bots use
`orgs/<org>/users/<UserID>` even when TeamID is populated; team Bots use
`orgs/<org>/teams/<TeamID>`. `NewOwnedSessionBinding` records that classification
in the canonical opaque reference and includes ownership in its deterministic
generation, with the canonical Home session as the session component. Ent content
selection rejects marked references inconsistent with the authorized SQL Bot scope
before opening content or persisting routing; the marker itself grants no authority.

An already registered Home is recovered by its exact saved reference, not replaced
by a new allocation. Existing unmarked shared references still validate against the
historical `NewSessionBinding` constructor and retain their recorded location,
including historical personal-platform team paths. No tree is reinterpreted,
migrated or automatically deleted. Source-based restore preserves the original
owner, session and marker (or its absence), changing only generation. Focused
constructor/SQL tests do not certify live Docker/Kubernetes storage or cleanup;
both-backend live acceptance remains required.

## Accounting-only execution and scheduler boundaries

Production Bot model dispatch uses actual-usage accounting: no token estimation,
output-cap admission, model-cost allowance, whole-run runtime allowance, tool-call
allowance or final-synthesis reserve is restored from historical budget fields.
Saved raster inputs pass through Employee preparation and provider wrappers without
consulting an estimator. Configured research and knowledge/distillation calls use
this same accounting path; joined actual usage remains recorded, including unknown
cost. Observed cumulative token maxima survive error, interruption and early
consumer exit, but are not a final bill: these calls settle with unknown cost.
Post-call pricing requires clean iterator exhaustion and complete billable usage,
not Employee answer completion. `pkg/provider/usage` carries typed, invocation-local
provenance and the inner decorator's one settlement through context; progress
consumes those exact counts/cost without calling `Price` or overriding unknown cost.
Wrappers need only forward context; no shared-model/global settlement state exists.
Native Anthropic opts out of ADK compatibility inference: a stream needs explicit
input usage in `message_start`, final output usage and a recognized stop reason in
`message_delta`, and `message_stop`. A completed `pause_turn` is billable while
remaining OTHER/non-TurnComplete; start-only usage, absent final counters/reason or
missing stop cannot attest a bill. Errors, metadata errors, cancellation and early
consumer exit retain tokens with unknown cost. Adapters without explicit provenance
retain their existing non-streaming or terminal ADK/tool-handoff usage contract;
legacy finite-budget helpers retain their final-snapshot fallback only when no
explicit adapter attestation is required. Pricing failure leaves cost unknown,
without failing generation. `TestAccountingLLMUsageProvenance`,
`TestAccountingLLMAnthropicHTTPUsage` and
`TestBotProgressAnthropicSharedSettlementHTTP` pin this distinction on fresh ledgers,
including the actual native TLS/SSE → accounting → progress → drained boundary path.
Historical daily-run counts no longer reject run admission or cron validation.

Cancellation, per-operation stall/timeouts, mandate expiry/revocation, exact scope,
external-action spend authorization, retained resource-size bounds and single-Home
writer/effect-lane fencing remain safety boundaries. Concurrent mandate occupancy,
maximum schedule count and minimum schedule interval remain scheduler resource
bounds, not model/token/tool allowances. Legacy finite budget helpers remain for
compatibility tests and are not selected by the production Bot composition roots.
Saved progress continuation restores occupancy and retained accounting without an
exhausted-spend admission gate; new external spend still requires dispatch-time
authorization under the unchanged mandate.

`TestBotMandateQuotaBoundaries` retains personal/team concurrency, unauthorized
spend, membership/revocation, exact-owner cleanup and overflow checks while asserting
that historical daily ceilings do not reject a third same-day run and rollover
preserves cumulative actual usage. `TestEmployeeSavedRasterNoBudgetHTTP`
(`pkg/launcher/bot_no_budget_http_test.go`) and
`TestEmployeeDialogCorrectionNoBudgetDocker`
(`pkg/daemon/bot_employee_dialog_no_budget_docker_test.go`) are controlled-tier
extensions: saved raster bytes traverse accounting-only model dispatch into Employee
final/correction, and both legacy/control Docker journeys inspect actual PNG pixels
and correct a DOM dialog. Exact identities are pinned in selector tests; physical
Docker prerequisites and paid-provider acceptance remain separate from classification.

## Retained follow-up settlement

Retained worker resources use the original authorized Employee-run lifetime (and
resource cleanup cancellation), not the first private dispatch's cancellation.
Each model/tool/correction binding retains the live dispatch cancellation and
deadline while resolving identity, stores, credentials and mode from the captured
owner. Cooperative boundary/permit/activity callbacks come from the current
worker dispatch; the joined progress drain remains worker-local. After the private
runner joins its final model iterator and tools, `BotChatResources.DrainProgress`
hands its remaining joined receipts to the service before completion is merged.
This bounded bookkeeping preserves dispatch identity and live settlement authority;
it does not invoke the Employee evaluator or drain another worker's live bridge.
A failed settlement remains a completion error and cannot authorize replay. Ending a turn
therefore cannot poison its continuation, and cancelling the run or cleaning up
resources still rejects subsequent use. No cancellation-free execution context
is introduced. PNG/JPEG inspection is recorded before a complete function-call
response transfers control to ADK's tool dispatch, so that same decision can bind
an exact inspected correction; partial/error responses and early text-stream exits
retain retry pixels without certifying transport.

Employee follow-ups retain exact supersession binding without asserting that a replacement must be produced. The original immutable inspection receipt is preserved. Only a trusted producer commit of a new revision records the correction-result obligation; that revision must be inspected before acceptance. A settled no-change response therefore leaves the Employee free to accept the original result, request owner input, or report a blocker using existing controls. The runtime does not infer quality from conversational follow-up text.

Operational producer failures retain saved bytes in the artifact registry, but do not attach unaccepted files as final report deliverables. This keeps failure reports compatible with existing completion validation without weakening candidate, authority, effect or publication checks. `TestEmployeeInspectedNoChangeFollowupDocker` covers legacy and control workers with real browser bytes, atomic final/state publication and zero post-final assignment dispatch. Its model decisions are controlled, not proof of paid-model judgment.

## Private worker dispatch ownership and exact approval replay

`bot_employee_worker_control.go` rejects Start without a configured WorkerFactory before persisting an accepted command. Each dispatch goroutine owns recovery: factory/model panics are sanitized, settlement writes use a five-second uncancelled owner deadline, and the lane and join channel are released on unwind. Lifecycle callback critical sections use lock-scoped deferred unlocks so a transcript panic cannot deadlock lane release or recovery. A second persistence panic during recovery is contained without serializing its payload or inventing a durable transition. A factory panic before private execution is failed/known; a dispatch-start append panic leaves the last durable queued state with no model execution, while an unresolved private dispatch retains pending effects and conservative settlement.

A parked steering boundary does not mean that its model iterator has joined. Continue requires the original done channel to be closed (or absent on restored joined history) before replacing its cancellation/join pair. Stop retains that pair and waits for actual unwind. Both live closed-channel and restored approval-waiting workers settle Stop idempotently to stopped/known and clear the private approval binding. Known no-effect joined workers retain that legitimate stop behavior. Nonapproval pending execution instead retries `dispatch_fenced / unknown`; even if its first terminal append failed and the next known append would succeed, joining cannot certify known effects or clear pending. Stop returns the retained persistence error and an unapplied conservative snapshot, including after a successful fencing retry. Continue and legacy Send cannot replay that dispatch. `TestEmployeeWorkerStopFencingPersistenceFailure` exercises actual Start → cancellation → model panic → selective fenced-append failure → Stop/retry and both replay routes; `TestEmployeeWorkerTranscriptPanicContainedSubprocess` bounds dispatch-start and recovery callback panic probes and checks closed done, released lane and unchanged conservative state. These controlled model/process tests do not certify live-provider or Docker behavior.

Authenticated approval replay records the old v1 exact-action `resuming` trace before control `continue_accepted`, settles that old trace, then starts the new v1 trace using the control dispatch ID. Exact server-side consumption remains immediately before the approved action; a record is not an effect grant. The strict persistence matcher is unchanged: both ledgers must agree on ordering, dispatch, approval and digest. Controlled HTTP/SQLite tests exercise A → exact resume → interrupted final explanation → joined continuation → B → exact resume in personal and team scope, including wrong-digest rejection, one execution per approval, consumed replay denial and private transcript isolation. A separate personal/team SQLite reopen regression exercises the mandate quota consumer over ordered A → resume → B history: pending approvals release occupancy, exact authenticated decisions reacquire the original cumulative charges without charging another daily run, and wrong digests or consumed actions do not grant replay. This does not authorize restarting an already completed assignment or demonstrate mandate quota occupancy against PostgreSQL.

## Exact saved-output registration and inspection

Pinned successful NodeTool `write_file`/`load_file` registration uses a private registrar capability through trusted correction/revision sink decorators, rather than a concrete bare-sink assertion. Matching readback/inspection digests and retained Home bytes are checked before calling the composed producer. The producer retains original owner/run authorization and exact trusted supersession; model-selected paths or supersession IDs do not grant registry authority.

UTF-8 inspection pages record only their returned byte intervals against the complete immutable artifact identity, including its content reference and digest. Adjacent/overlapping ranges merge; duplicate reads do not cover gaps. Whole-file inspection is recorded only for contiguous coverage from zero through the exact byte size. Requested limits and bytes opened but not returned are not coverage. Rune-boundary pagination remains byte-based. The final correction gate still requires the exact revision's inspection marker and binds it to the final candidate digest; readiness alone is not adequacy or confirmed effects.

PNG/JPEG inspection queues original pixels privately, rechecks authorization and immutable identity immediately before transport, and clones the model request without persisting inline pixels. Receipt recording and dequeue occur only after clean iterator exhaustion, a non-partial content response and consumer acceptance. Budget preflight rejection, model/stream error, partial-only EOF, cancellation and early consumer exit retain the queued identity for an exact-pixel retry. This is conservative transport evidence, not independent model-quality certification. `TestEmployeeWorkerBuiltinOutputRegistration`, `TestEmployeeTextPagesMultibyteConsumedRanges`, `TestEmployeePaginatedCorrectionInspectionAcceptance` and the raster transport regressions pin these contracts with controlled models; they are not a live external-service acceptance journey.

## Concrete terminal blockers and retained outputs

Trusted typed operational reasons preserve the specific blocker across runtime failure, Employee fallback, durable report and canonical final: unavailable media or cached-input estimation, unavailable required tool, unsupported provider output limits, and model timeout. Owner-facing wording identifies the blocked step and a safe next action without interpolating raw provider/tool diagnostics, credentials or rejected drafts. New owner answers never use the stock “I couldn't complete this request” sentence. Exact historical publications remain immutable; the old wording is accepted only by the compatibility codec's integrity validation, never minted for new answers. Both pre-PR agent-led observation variants (counted and generic) retain their exact old prefix and omit the newly added uncertain-effect warning. Current messages include that warning. Compatibility compares the complete envelope against exact canonical variants after verifying the unchanged source digest; it never strips warnings or normalizes arbitrary text. `TestEmployeeFallbackHistoricalUncertainRoundTrip` pins serialized base-derived interruption and authorization-denied variants and rejects altered text, reasons, failure kinds and evidence.

A terminal error uses deterministic closed-reason wording, not an extra LLM narration or synthesis attempt. The scoped transaction commits failed run state and its canonical final together; receipt/publication failure rolls both back. History restoration, reopen and SSE reconnect reuse the same final identity and text without another model decision or duplicate answer. Saved artifact readiness is independent of terminal success: already committed Home outputs remain retained and downloadable, but a saved file, observation or recorded artifact reference does not certify assignment completion or confirmed external effects.

`TestBotConcreteBlockerWorkerHTTP`, `TestBotConcreteBlockerBrowserAcceptance` and `TestBotBlockerFinalPublicationAtomicCommit` are composed controlled-tier roots for scoped worker/HTTP, installed headed Studio browser and SQLite rollback/reopen behavior respectively. `TestEmployeeSavedRasterSAPBudgetFinalHTTP` is also controlled: it exercises saved PNG/JPEG bytes through the real SAP adapter and production budget estimator using fixture OAuth/deployment/inference HTTP, not an estimator hook or paid provider. Their exact package/test/source identities are independently pinned in the selector tests. Isolated typed-reason, fallback, adapter and estimator contracts remain fast-tier tests. Passing selector self-tests prove classification only, not fresh browser, provider or assignment-success acceptance.

## Strict Employee ownership acceptance

`TestEmployeeOwnershipDockerAcceptance` is a controlled-provider production-factory journey, not live-model certification. Its required physical environment is supplied explicitly: existing Docker image, retained layer directory/base ID, and installed headed Studio browser. The actual executor overlay must expose executable `/usr/bin/chromium`, display :0, CDP 9222 and VNC 6901; no runtime download, headless substitute, layer mutation or user-daemon restart is permitted.

Normal and same-worker correction journeys bind exact original screenshot bytes to immutable receipts and Employee model inputs. The worker's misleading summary cannot substitute for inspection. Early artifact download does not end the assignment; a gated canonical final carries terminal authority to the client without polling. A reopened SQLite store and retained Docker Home serve the same identities/bytes without another provider dispatch or capture. The harness enforces one private construction and the three final production indexes; scoped HTTP gates retain stop/join, uncertainty, watchdog and exact approval-resume coverage without redundant physical setup. Fresh passing strict evidence, not source presence, is required to claim these guarantees. Synthetic purpose counts and timing observations do not establish paid-model quality or total latency.

## Joined invocation recovery provenance

An ordinary joined failed JavaScript, shell or MCP invocation does not settle consequential effects or permit recovery. Completion recovery requires a successful returned result or typed pinned read-only provenance supplied by the trusted concrete implementation/classifier; failure text, tool names and returned JSON cannot supply that provenance. Definitive exact nonexecution and independently verified settled outcomes retain their separate authority. The progress producer and API receipt consumer use the same invocation-bound receipt contract. Read-only joined failures remain correctable without certifying source facts, screenshot contents, successful effects or task completion; detached, canceled and unsafe operations remain fenced.

A one-shot sandbox `shell_command` whose process the trusted built-in transport observed exit (an exit status, including non-zero, or a timeout kill) carries typed `ToolInvocationExitedProcess` provenance. Its output and exit status are returned to the agent as ordinary tool feedback so the Employee diagnoses, fixes and runs again; the run is never stopped as "uncertain" for a joined shell exit. This is not success or effect evidence. Transport errors, cancellation, interactive waits, background sessions and same-named non-sandbox tools never receive it (`TestBotShellExitedProcessRecovers`).

A failed or partial run never ends silently. When the Employee presentation turn settles but its answer is rejected, the presentation is recorded unavailable immediately instead of waiting for authority expiry. The neutral no-answer terminal state then carries `terminal_message`: the exact server-built, integrity-checked canonical fallback explanation and next step (never model prose, never Employee speech). Studio `BotTerminalStatus` and the terminal TUI render it beside the neutral label (`TestNeutralTerminalMessageNeverSilent`). Presentation prompts ask for plain site names, and URL schemes are stripped from the answer before validation rather than rejecting it.

Owner attachments: complete UTF-8 text files (text/*, JSON, XML — for example a Markdown skill) are delivered whole to the Employee as delimited text in the admitted message, never as opaque media, so every provider and budget estimator treats them as ordinary input. The work contract inlines small text for criteria grounding; text larger than the contract budget is pinned by filename, size and SHA-256 (`referenced`) without truncation and does not block work; reviewers see an explicit "delivered verbatim, not empty" notice plus a bounded leading excerpt, never a silent empty source. Unsupported, binary, non-UTF-8 or empty attachments still block before execution, and the run fails with the closed `attachment_unsupported` reason so the owner is told which kind of file to send instead of a generic operational failure (`TestBotWorkLargeTextAttachmentIsReferencedNotBlocked`). History projects user uploads as `attachments` on the `user_message` event (thumbnail bytes only for images), never as standalone `image` events; Studio renders file chips and the terminal shows `[attached name]` (`TestBotLargeTextAttachmentDeliveredAndProjectedAsFile`).

Shared file-service control state is bounded: each operation leaves a lock and a receipt in its resource's `control/` directory, and before every operation the service prunes idle locks and terminal (`durable`/`failed`) receipts older than 15 minutes — longer than any grant lifetime. Started/approved/uncertain receipts, held locks, purge claims and markers are never pruned (`TestFileServiceControlPruneRetainsUnsettledState`). Without this, a long-lived Bot Home exceeded the 8192-entry control budget and every file, message and publication request for it was denied.

`publish_file` argument errors (absolute paths, missing title/purpose/summary) are recorded as exact nonexecution with corrective feedback, so the Employee fixes the call instead of the run stopping. Docker and Kubernetes Bot executors set `ASTONISH_BOT_HOME=1` so the canonical entrypoint binds the retained Home at `/workspace` (including the supervised public view), exactly where a Chat session sees its files; `HOME=/root` and installed packages live in the overlay. Files saved under `/workspace` are visible in Studio's Files view without compute. Closing a file-service read stream early (for example the bounded media-type prefix read during publication) is not reported as a failure.

### Environment restarts

When the Bot's compute dies, hangs or exhausts its process limit during a sandbox tool call, the pool replaces it over the same overlay and `/workspace` (see sandbox-backends §4.1). The progress wrapper turns the typed `sandbox.ErrComputeReplaced` from a trusted sandbox tool into recoverable feedback — `{"compute_restarted": true, "completed": false, "message": ...}` — records `bot.ToolInvocationComputeReplaced` provenance and settles the dispatch, because the effect was confined to the Bot's own sandbox and files, which remain inspectable. The Employee checks its outputs and decides whether to re-run; nothing is replayed automatically. A failed replacement, cancellation, or a forged error from a non-sandbox tool keeps the existing uncertain handling, and external-effect uncertainty (email, schedules, HTTP receipts) is unchanged.

## Read-only browser condition timeout recovery

The scoped first-party `browser_wait_for` handler selects protected CDP evaluation from trusted Bot run identity, not a model-supplied flag. Every condition evaluation uses `Runtime.evaluate` with `throwOnSideEffect`; it never retries without protection, awaits a promise or enables user gestures. The scoped wrapper records an unavailable-condition observation only after the protected handler has joined and returned a negative condition timeout or CDP's exact side-effect rejection. A rejection establishes that the protected check was refused, not that arbitrary JavaScript is read-only or that any page condition succeeded. Transport errors, cancellation, startup failures and detached outer browser timeouts carry no such proof and retain the normal uncertainty boundary. Ordinary Chat/Code calls remain unchanged.

`BotBrowserReadClassifier` still mechanically verifies the exact invocation arguments for read-only admission. Its conservative expression parser admits DOM selectors, ready-state comparisons and expression-bodied image dimension predicates (`Array.from(...).some/filter`) and the fixed callback-local text observation `innerText.trim().length` with zero method arguments; assignments, arbitrary calls, statement callbacks and unknown syntax retain the normal approval boundary. Syntax classification is not runtime execution-safety proof: page methods or getters may be replaced, so even an admitted predicate must pass protected CDP evaluation. An unavailable or rejected condition is not evidence that the predicate succeeded or that the assignment finished.

`TestEmployeeLegacySendWaitScreenshotDocker` reproduces both recorded image expressions and the link-text predicate `Array.from(document.querySelectorAll('main a')).some(a => a.innerText.trim().length > 30)` against a fixture containing one image and a hidden dialog, then performs successful navigation, screenshot capture and original-byte Employee inspection through blocking `employee_chat`. The legacy private worker retains `WorkerOnly`; only the Employee evaluates assignment progress. Recovery does not change the final-completion contract: the same completion callback commits the canonical atomic final, and the test timestamps all scoped assignment tool dispatches and non-learning provider/review calls to require zero activity after that commit. Independent JSON learning is explicitly excluded from assignment activity. This exact daemon root is registered as a controlled extension in `tests/testtiers/manifest.json` and the independently pinned selector fixture; controlled Docker evidence is neither paid-model certification nor proof of real CNN task completion.

`TestProtectedBrowserWaitHeadedAcceptance` (`pkg/tools/browser_wait_protected_test.go`) and `TestBotProtectedBrowserWaitHeadedReceipt` (`pkg/launcher/bot_browser_wait_protected_test.go`) are exact controlled-tier roots for installed headed Chrome checks and joined Bot outcome receipts. Both require explicit `ASTONISH_PROTECTED_WAIT_ACCEPTANCE=1`, use isolated product browser profiles and do not touch an existing user daemon; selector self-tests do not certify their execution. The isolated `TestProtectedBrowserWaitProvenance` remains fast-tier coverage.

## Discardable settled read-only workers

A private worker that returns recoverable read feedback or no final response remains `failed`, with no invented private answer or final deliverables. The Employee may discard that source attempt and use a different worker only when invocation-bound accounting proves every classified read response was observed, no control remains pending, the report is positively read-only and the failure is recoverable (or no error was returned). Aggregate settlement retains actual usage and trusted evidence without converting missing worker prose into assignment-level effect uncertainty. This is not worker success, accepted source content or assignment completion.

Missing responses, pending controls, blocked or unsafe progress boundaries, native/runtime failures and true unverified or unknown effects remain fail-closed; a later successful worker cannot clear that uncertainty. `TestEmployeeFailedReadWorkerThenSuccessfulWorker` (`pkg/api/bot_employee_discardable_worker_test.go`) composes the private worker service, controlled model turns and the actual Employee finalization boundary: unavailable feedback and nil source data keep the first worker failed, while a different successful source permits the Employee's read-only final; an injected uncertain write retains the pending fence. This exact composed root is registered in both the controlled manifest and independently pinned selector extensions. `TestEmployeeDiscardableWorkerMerge` in the same file remains a fast isolated contract. Selector self-tests prove classification, not fresh execution or paid-model judgment.

## Resume preparation and private-worker boundaries

Owner interaction continuation resumes the saved assignment under fresh authorization and lease; it is not lifecycle activation or replay of the original task. The production factory preserves the incoming `BotWorkerBoundary` when rebinding owner scope and constructing a private worker. Private execution keeps `WorkerOnly`, its own cooperative boundary and a worker-local progress bridge/drain hook (never the parent's shallow-copied queue): joined usage is settled without invoking the Employee's semantic progress evaluator during private bootstrap or model submission. Only the Employee evaluates assignment progress after its controller boundary. Before a private dispatch starts, `employee_chat` settles the Employee's own joined dispatches (including the model call that chose the delegation), so a cancellation during the private turn cannot lose the parent's settled usage. A progress checkpoint records the Employee service's merged private-worker effect state (confirmed or uncertain) in its read journal, so a fresh process restoring the checkpoint keeps attested write evidence (`TestBotProgressProcessRestartAcceptance/settled-write`).

`employee_worker_await` releases the parent's effect lane and observes runtime events with a bounded wait, not model polling. A terminal observation waits for the original dispatch to join, subject to cancellation and the wait budget. If a terminal-condition Await exhausts that budget and returns a snapshot before the dispatch joins, the next progress-enabled Employee turn drains the original worker joins **before** parent usage settlement, fresh work reads, progress evaluation/checkpointing or another model decision. Nonterminal progress/boundary waits and unsatisfied terminal waits awakened by the watchdog instead permit a responsive intervention-only model turn while owned private work remains live: only the sealed observe, await, steer and stop controls bypass the effect lane; start, continue, blocking `employee_chat` and artifact inspection do not. Pending receipts must belong to those live workers, and unknown effects or an unsafe progress ledger fence the boundary rather than granting intervention authority. A timeout or a saved file is not assignment completion. The sealed native adapter records the invocation-bound Await service return exactly once; the service must not mint a second outcome. Duplicate, missing or mismatched receipts remain fail-closed, and a read-only control observation is not proof that the private worker's effects succeeded.

Home setup, existing-Home recovery and interactive preclaim hydration use operation-owned `WithBotHomeFileOperation` attachments. Scoped context rebinding forwards that operation so bounded file work can share attachments, while every file access and commit still checks fresh binding/authorization. Deferred teardown runs on success, error and cancellation and joins cleanup errors; it does not delete retained Home data or close borrowed daemon infrastructure. Existing retained Home preparation verifies storage without starting compute. Executor-capable backends allocate compute only after the supervisor's durable leased reservation; preclaim preparation leaves the admitted run queued and unclaimed.

`TestEmployeeTitleResumeWorkerStartupDocker` and `TestBotHomeResumePreparationDocker` are exact controlled-tier roots alongside `TestEmployeeOwnershipDockerAcceptance`, not paid-model or deployment certification. The first covers title/question continuation, a gated private startup and actual Docker browser navigation; the second covers personal/team cold and warm Home preparation, bounded attachment creation and owned-helper detachment. Their physical prerequisites must be supplied explicitly and required execution must contain no skips. `TestEmployeeWorkerProgressAwaitReceipt` and `TestEmployeeWorkerProgressAwaitBoundary` remain isolated fast-tier contracts, not composed live journeys. Selector self-tests establish classification only; fresh passing Docker evidence is still required for lifecycle acceptance.

## Prompt-submission preparation contract

Home preparation failures are durably classified as `BotReportFailureHomePrerequisite` (`bot_home_prerequisite`) by the scoped queued CAS. Definitive protocol incompatibility fails immediately; transient failures receive at most three durable attempts. Terminal failure remains failed after repair: only a fresh owner request admits new work. Reconciliation recognizes the typed failed/finished state, not technical diagnostic strings (which may be absent on readback), and skips Employee narration, schedule coordination and historical question publication intents for that exact state. Existing failure activity remains visible; other failed runs still reconcile normally. The actual producer image must implement the Home file command: a mutable tag name is not compatibility evidence, and no runtime pull, retag or automatic replay repairs an incompatible image.


Preparation caches only immutable first-party `(group, name)` declaration identities, keyed by the skills/sub-agent feature flags. It never caches executables, request scope, settings, disables, credentials, authority or dynamic configured-search/MCP/A2A metadata. Configured Perplexity membership is added from each invocation’s current selection without constructing a provider; its exact `configured_search` group shares executable bare/qualified disable matching, including the bare mandate identity. `newProductionBotMandatePolicy` obtains one fresh `DiscoverBotChatToolResources` result per resolution and reuses that invocation's disable filter after composing baseline and Bot extensions; catalog growth must not multiply scoped discovery reads. Missing cached integration metadata supplies no authority, and scoped-store/malformed-metadata errors fail closed.

Because the durable task mandate is the only tool ceiling for a title-started or task run, this composition is what grants a new Bot the same default scoped Chat tools as the owner's Chat (including `browser_*`, file and shell tools). v3.9.4 lacked it, so such Bots were refused `browser_navigate`/`browser_resize` ("not in allowed_tools") and asked the owner for a configuration proposal; `TestProductionMandatePolicyIncludesDefaultChatBrowserTools` pins the default. Existing mandates are not rewritten. Bot runs bind the scoped browser manager to the durable executor admission's run context (`BotComputeRunContextPool`), not only to Chat compute turns; unadmitted legacy Bots keep the managed-pool browser denial.

Pure declaration packing performs **zero authority reads**. Only closed, exact concrete metadata-only tools/toolsets and recursively proven internal forwarding wrappers qualify; a public metadata-only claim, embedded recognized tool, name match or unknown wrapper is not proof. Schema packing is not dispatch permission. Actual model submission and tool execution still recheck fresh owner/membership, policy, live lease, isolation, cancellation, credential and budget authority at their existing boundaries.

`loadBotBootstrapDocuments` overlaps only the two bounded Home opens (`IDENTITY.md`, `MEMORY.md`) when the production `BotHomeManager` opts into concurrency; a missing `IDENTITY.md` is tolerated and projected empty. Other file adapters retain serial behavior. Streams are request-local, never installed as a runtime cache; each open resolves the scoped binding. Existing document validation retains ordered projection, full-file SHA-256 identity, UTF-8 truncation, 16 KiB identity/12 KiB memory prompt limits and bounded range checks. Error/cancellation cancels and joins opens and closes owned streams; authority is rechecked after the operation. This does not parallelize writes, grant file text authority or start compute.

### Bot-owned identity

A Bot has two bootstrap files: `IDENTITY.md` and `MEMORY.md`. `IDENTITY.md` is the Bot's own working description of who it is, who it works for, what it is for and how it handles things (what to reuse as-is, what to always confirm, preferences, recurring facts). It is plain prose with loose headings, never policy or permission authority; approvals, autonomy and tool policy are unchanged by its text, and the bootstrap header says so.

- **Writers.** The Employee, the part of the Bot that talks to the owner, updates it with the sealed native tool `bot_self_update` (target `identity`). It also maintains its `MEMORY.md` notes (target `memory_notes`) and saved references (target `reference`). Every write uses the sha256 compare-and-swap and the run-lease commit fence. Worker, research and control modes are refused. Helpers keep their confined `write_file`/`edit_file`; `botToolFilePath` also allows exactly `IDENTITY.md` besides `outputs/`. The bootstrap header tells the Bot to update its files when it understands a request, receives an owner answer, or learns how something should be handled, to consolidate rather than append duplicates, to stay under 16 KiB and to change them forward only; question resumes repeat this. The owner may edit `IDENTITY.md` in Studio for convenience: `PUT /documents/IDENTITY.md` with `{expected_source_version, content}` is a plain CAS file save (stale digest → 409), with no reason, confirmation or configuration version. Policy and private paths remain forbidden.
- **MEMORY.md is memory.** The Bot's own notes come first: what it knows, what it is working on, where outputs are. Below them is the automatic managed index block of settled runs only; a `waiting_approval` publication returns `bot.ErrMemoryIndexNotSettled` and is skipped. Note writes splice around the block and leave it byte-identical. New Homes start with `# Memory` and no empty template headings.
- **Saved references.** `references/<slug>.md` holds owner-provided skills or reference material the Bot was told to use. `IDENTITY.md` says when to use each one. They are text guidance, not formal Bot skill records.
- **No history.** No version history is kept; the file only evolves forward.
- **Seed and migration.** Home setup creates `IDENTITY.md` once from the configuration's persona identity, charter ("What I am for"), soul ("How I work") and user ("Who I work for") text, skipping empty fields. For existing Homes, non-empty `SOUL.md`, `USER.md` and `CHARTER.md` text not already contained in `IDENTITY.md` is appended once under the matching heading (a digest-guarded write; rerunning is idempotent). Legacy files are left on disk and ignored; they are never loaded or shown again.
- **Configuration fields stay.** `BotVersion.Charter` and `BotPersona` remain for validation (`ValidateVersion` requires a charter), work contracts, grounding and progress context. They only seed `IDENTITY.md`; editing `IDENTITY.md` never changes them.

`GET /api/studio/bots/{id}/documents` also returns `bootstrap_prompt`, rendered by the same `agent.BotDocumentsPrompt` formatter over the returned documents, so Studio shows the exact bounded bootstrap text the runtime injects. The field is read-only transparency and confers no authority; knowledge indexes are listed in `documents` but are read on demand, not bootstrapped.

The Studio Bot side panel (opened from the floating title) has two tabs. **Identity** shows the core documents (SOUL, IDENTITY, USER, CHARTER, MEMORY) as cards, the knowledge indexes, the verbatim bootstrap text, and a read-only summary of autonomy, goals, skills and schedules; edits happen only through the reviewed `PUT /documents/{name}` in a separate editor dialog, and only for the editable documents. **Library** lists the artifact registry; an empty registry serializes as `"artifacts": []`, never `null`.

### Observed latency and remaining acceptance gaps

The current combined controlled log supplied for this change reports admission-to-first-Employee submission **1.95–2.04 s**, actual required-read interval union **1.52–1.58 s**, residual **0.43–0.46 s**, and tool-return **96–127 ms**, against the originally reported roughly six-minute delay. Only nested actual content/Home reads count as required I/O; aggregate factory/document/authorization spans must not be subtracted or double-counted. These observations are not a fresh paid-provider benchmark or a universal latency guarantee. The final-UI samples **1.015 s / 1.15 s failed** the existing under-one-second gate: overall final acceptance is not all passing. Paid-model quality remains unverified.

The composed scoped SQLite/production-mandate roots are controlled-tier tests, even when their metadata work is fast; pure declaration and required-read-attribution contracts without storage remain fast. See [execution-tier guidance](testing.md#untagged-execution-tiers).

## Bounded Employee evidence measurement

`botEmployeeBindPrivateEvidence` returns a call-local map of complete trusted reference/body pairs. Review reuses only full immutable reference equality and a freshly recomputed digest; arbitrary candidate bodies are never a hydration cache. Other evidence uses `botAgentWorkService.completeEvidence` once per response identity, retaining public offset/limit reads, current-run private dispatch validation, cancellation and bounded transcript pages/bytes. No authority, failed lookup or mutable content is cached.

`entstore.WithBotExecutionCounterObserver` carries optional payload-free typed work/purpose counts across reconstructed owner contexts alongside the timing observer. Physical assessment attempts, transcript pages, complete-response serializations, hydrated identities and bytes are measured without source text, credentials or human waiting. Appended stage constants preserve prior numeric values. `BotExecutionIntervalUnion` accounts overlapping active spans once and excludes approval/admission aggregates. Controlled personal/team HTTP/SQLite acceptance verifies one serialization/hydration and unchanged model-purpose bounds; synthetic timings do not establish real-provider speed or explain historical elapsed time.

### Recall availability and observed use

Bot prompt bootstrap excludes failed learned bytes and emits the fixed learned-knowledge-unavailable advisory on non-authority recall failures. Forbidden, cancellation and deadline failures remain fatal; error details never become prompt context. Local Code mode is unaffected.

Successful exact `bot_knowledge_get` and completed paged retrieval invoke an optional trusted callback after the read transaction closes. Scoped root metadata saturates per-head counters and deduplicates run/path/digest; searches, partial pages and bootstrap injection are not retrieval evidence. Private bounded exact run references survive client detach. Rotation retains its conservative entire-active-tree barrier and also rejects recorded runs until terminal teardown is confirmed. These are operational use signals, not evidence of semantic truth, importance or model comprehension.

### Reviewed learned-retention policy

Owner `GET /knowledge-retention` adds a read-only `availability` result (`available`, `empty`, `degraded`, or `unsupported`) and UTC `evaluated_at`. The optional file adapter `ReadCommitted(context.Context, BotID)` must validate the complete committed SQL head set against exact physical snapshot bytes under the root fence, resolving saved Home before that transaction and performing no nested SQL callbacks. Missing adapter capability is explicitly unsupported, never empty. Only successful full validation clears the Studio warning; refresh preserves review drafts and makes no publication, usage or health writes. Storage failures expose only fixed categories (`storage_unavailable`, `inconsistent`, `capacity`), not raw errors or invalid learned content. Forbidden/cancel/deadline failures propagate. This proves operational integrity and availability, not semantic accuracy or that the Bot understood a lesson.

Every accepted owner policy change atomically appends a deterministic, typed `owner_policy_action` committed no-change evidence journal alongside the root metadata CAS. The action identity binds actor, exact entry, reason, action and policy revision; it is separate from paid extraction provenance and never rewrites historical source/decision digests. Root metadata holds only current summaries; bounded retention pages expose `owner_actions` without raw tool evidence. Update and restore requests hydrate the scoped credential redactor before writes; direct owner update callers require that trusted context. A restored identity is automatically pinned only on admission, so later publications respect an explicit unpin.

Owner updates use typed `pin`, `unpin`, `mark_obsolete`, and `review_conflict` operations with exact active identity, expected policy revision, reason and explicit confirmation. `mark_obsolete` attests that a learned `procedures/` Markdown entry is an obsolete **derived note**; it cannot apply to actual versioned skills, preferences or failure/safety notes. Persisted typed reviewed policy retains its actor/reason/revision separately from the latest pin action. Default category protection remains present and is only interpreted by the deterministic planner; pins and decision references still block retirement. Conflict review releases only an explicitly present ambiguity protection, never category protection or pins. Replacement identities discard exact reviewed overrides.

Restore preparation uses a deterministic owner-action journal ID derived from Bot scope, exact review and actor. Pending retries use a root-scoped primary-key lookup rather than walking a bounded first history page. Historical source/decision evidence remains immutable, while fresh owner-action evidence retains original provenance. A newer same-path head must be explicitly reviewed via expected-head CAS and is never silently overwritten.

## Save-first generated outputs

`common.GeneratedArtifactSink` is installed on the original owner/run binding and inherited by private workers and delegated calls. Concrete browser screenshot/PDF handlers and provider raster `InlineData` synchronously supply actual bytes, call identity, MIME and size. `botGeneratedArtifactSink` validates bounded streams, saves create-only `outputs/generated/<identity>/<basename>` working bytes, snapshots through the retained Home service, then commits the artifact registry before returning a compact receipt. Registration failure leaves working bytes intact but returns an error and no ready receipt; identity retries reuse staged bytes, conflicting digest/MIME fails. This does not grant tool execution or bypass tenant, mandate or lease checks.

Screenshots and generated model images use a separate memory-only observer for the existing image queue; the receipt and persisted model event contain no base64/InlineData body. Finalized recording handlers consume the scoped backend reader only after stop/stat, never start/status paths. Ordinary Chat/Code retain their existing handlers when no sink is installed. `publish_file` derives MIME from actual saved content and commits the same registry; an already-registered identical path/digest returns the accumulated receipt. Arbitrary reads, source edits, MCP claims and provisional recording paths are not automatic producers.

## Exact retained artifact inspection

For fresh Employee-led assignments, the sealed `employee_artifact_inspect` capability accepts only a current-run artifact ID (plus bounded text paging), never an owner, session, mutable path or storage selector. PNG/JPEG requires offset 0; an optional bounded text `limit` (such as the default 1000) is explicitly ignored, and the complete validated image is queued for the next private model decision. Read-only inspection resolves the saved current-run registry record even when a failed private worker's completion result omits artifacts; the original live lease, owner and Home guards still apply. Full supported text or labeled PNG/JPEG model input records an exact immutable inspection receipt; a partial page or unsupported binary does not attest full inspection. Inspection alone neither marks the artifact assessed nor certifies task success or external effects. The Employee uses its normal next decision to judge adequacy and may request a precise same-handle correction. Trusted per-dispatch `BotChatResources.BindArtifactCorrection` composition binds the original authorized producer sink to the inspected registry record; new bytes create a distinct superseding identity, leaving prior bytes downloadable. Final candidate evidence requires the new revision's exact inspection and consumed correction receipt; stale digests and unfinished corrections cannot qualify. Fresh fully inspected eligible results do not require an extra reviewer, while explicit criteria, historical review/repair state and uncertain effects retain existing review/no-replay rules. Completion and required-review reserve remains inside existing time/token caps.

The existing Employee review path opens exact registry receipts (or legacy run-local receipts) through `artifactReviewReader`, retaining owner/Home/live-guard checks and bounded size/SHA-256 validation. UTF-8 documents remain file-backed candidate bodies. PNG/JPEG inspection uses labeled digest-bound `genai.InlineData` only in memory, on both initial and existing bounded correction requests; image bytes never enter candidate bodies or SQL control metadata. PDF/video and other unsupported binary formats remain ready with explicit Unverified inspection rather than rejecting the collection or inferring content from a filename. External factual and execution claims retain their existing evidence validation.

Independent review transitions use `UpdateArtifactReview` only for the exact unchanged candidate and registry identity with the current lease and Pending review-revision CAS. Failed review cannot delete readiness, change bytes or retract the file library/card; work narration can still honestly remain partial or withheld. Adjustments use new immutable artifact identities with `supersedes_id`, retaining prior downloadable bytes. Ordinary requests acquire no new mandatory review calls, tool authority or trust changes.

## Saved artifact registry

The optional `store.BotArtifactStore` registers already-saved immutable `content-v1/` artifacts independently of completed work reports. Personal and team repositories validate current owner membership, exact selected Home, live run lease/fence, names, MIME, size and SHA-256 against opened retained bytes. A transaction preserves unrelated Bot metadata in the versioned `artifact_registry_v1` string envelope, advances the ordered activity sequence, records the availability receipt and appends a neutral Home event under `bot_artifact_ready_v1`. Registry writes are lease-fenced run bookkeeping: they guard on the current Bot revision but do not advance it, so owner revision CAS and authorized schedule operations pinned to the source run's Bot revision stay valid when that run saves files (`TestBotArtifactRegistry`, `TestEmployeeScheduleArtifactCrashRecoveryHTTP`). `WithBotArtifactReadyNotifier` queues availability notification on the scoped transaction's after-commit hook; rollback and duplicate retries never notify. Callers may also consume the returned committed receipt, but must not emit it twice. No read/list operation provisions compute.

Saved-file media types come from sniffed bytes; an extension may refine sniffed text (for example `text/markdown`) but never turn it binary, because host MIME tables map source extensions such as `.mmd` and `.ts` to binary types that review cannot inspect.

Deduplication binds run, trusted producer, tool call and output index; exact retries return the original identity and conflicting reuse fails. Revisions receive distinct immutable artifact IDs and may explicitly supersede an earlier artifact. Availability is not Employee review, completion or effect certification. Review transitions from Pending to Assessed, Failed or Unverified through an exact review-revision CAS under a live lease; review cannot rewrite artifact bytes.

Backup and staging-GC reference closure include explicit registry, ready-activity and ready-session content edges. Restore maps typed retained refs and registered destination Home identity, marks registry review Unverified and preserves provenance without importing execution authority. Unknown/malformed registry versions fail closed; arbitrary JSON/model paths never become content roots.

## Overview

A Bot is a durable, owner-scoped assistant with a persistent Home conversation, versioned configuration, assignments, retained files and optional recurrence. The daemon orchestrates its work through the shared Chat runtime. A Bot is not a separate model-provider implementation, a replacement scheduler, or a permanently running container.

The system separates five responsibilities:

| Component | Responsibility | Main implementation |
|---|---|---|
| Control plane | Authenticated creation, configuration, lifecycle, interactions and read access | `pkg/api/bot_service.go`, Bot handlers in `pkg/api/` |
| Durable state | Scope authorization, revisions, versions, admissions, leases and committed records | `pkg/store/`, `pkg/store/entstore/` |
| Orchestration and execution | Owner reconstruction, dispatch, recovery and scoped Chat construction | `pkg/daemon/bot_worker.go`, `pkg/bot/supervisor.go`, `pkg/launcher/bot_chat_factory.go` |
| Retained storage and compute | Home registration, confined file access and disposable execution sessions | `pkg/launcher/bot_home_manager.go`, `pkg/sandbox/bot_home.go`, backend implementations |
| Clients | Home conversation, controls, run inspection and canonical event rendering | `web/src/components/bots/`, `pkg/client/bots.go`, `pkg/tui/` |

This document describes the current design and its boundaries. General authentication, storage, scheduler and sandbox architecture remain documented in their respective subsystem documents.

## Shared tool execution policy

Production Bots deliberately default to **trusted enabled-tool execution**: `BotWorker.toolExecutionMode()` selects `ToolExecutionTrusted` when its test-only override is absent, and `productionBotPolicyRuntime` installs trusted dispatch for registry-backed private interactive work. All currently enabled tools run automatically, not just browser reads. This explicitly trusts external effects such as sends, writes, purchases, deletes, publication, security changes and scheduling through those enabled tools; unknown effect classification alone is not an approval requirement. Trust does not enable missing tools, broaden an admitted resource ceiling, bypass tenant denies or supply credentials.

`pkg/execution.RunPolicySpec.ToolExecutionMode` is typed and immutable after construction. Its zero value, `ToolExecutionClassified`, still preserves conservative effect-based authorization for callers and restricted integration/approval harnesses that do not opt into trust. Explicit `ToolExecutionTrusted` authorizes every exact enabled, non-denied, non-approval-restricted tool regardless of its valid effect classification, without relabeling effects or inventing constraint evidence. Identity, authenticated actor/scope, the exact allowed/denied tool ceiling and a valid exact action digest are checked before this trust decision; live lease, revocation, cancellation, configured budgets, target/argument validation and scoped credential resolution remain mandatory. A runtime mode cannot override a present RunPolicy's exact-tool restrictions.

`RequireApprovalTools` is an immutable exact-identity exception list for deliberately restricted execution paths and future explicit restrictions; it is not a blanket production confirmation gate. These tools require an exact-action approval even for verified reads; matching unexpired, non-revoked grants return `PolicyConsumeGrant`, not unconditional authority, and remain bound to the action's content, recipient and target fingerprint. `WithGrant` preserves mode and exceptions. `Narrow` intersects enabled tools, preserves denied tools/mode/exceptions and drops every grant. Trusted children may execute valid unknown or consequential effects only through their narrowed trusted tools; classified children and explicitly approval-restricted child tools retain the consequential-effect prohibition, and children cannot acquire grants. The public `TrustsTool(string) bool` is a capability query, not a substitute for policy evaluation or live authorization. Ordinary non-Bot execution is unchanged.

## Startup and resource ownership

The production composition root is `pkg/daemon/run.go`. Studio Chat, rather than optional messaging channels, supplies Bot infrastructure:

1. Construct daemon-owned `SharedChatExecutionResources` independently of provider initialization; its lazy backend, pool and browser wiring live above resettable Chat models/catalogs.
2. Construct Studio with a borrowed catalog, then run Chat prewarming. A provider initialization failure leaves settings available for repair rather than turning the HTTP server into a model-only availability gate.
3. Supply the same borrowed execution bundle through `productionBotChatResources` to Bot composition.
4. In worker-enabled modes, construct `newProductionBotWorker`, attach Home/files and interactive adapters, and install scheduler callbacks.
5. Start the worker and scoped scheduler; serve HTTP. Optional inbound channels initialize separately.

API-only mode (`ASTONISH_MODE=api`, the cloud layout) constructs the same production Bot worker but never starts its loops (`composeBotWorker`, `pkg/daemon/bot_api_admission.go`). API pods install Home setup, retained files and authorized operations, and enable interactive admission only when the durable mandate policy is configured, because the process-local turn registry cannot authorize a run on another pod. Creation, title start, messages and answers commit to the shared database. Worker pods discover queued runs on their poll interval (5 s by default) and run them, so there is no cross-pod notification. API pods install no dispatch notifier, scheduler callbacks or loops. Trigger readiness on an API pod follows the deployment's scheduler setting, because worker pods own the scheduler. Retained-file access uses the existing Studio backend, with a separately configured offline adapter where supported; absence does not authorize a host-filesystem fallback.

Instants written by the Bot repository are kept at microsecond precision (`botRepository.clock`, claim and renew). PostgreSQL `timestamptz` stores microseconds, while SQLite keeps nanoseconds. Activity decoding and lease comparison treat a value read back from a column as the same instant as the copy embedded in the record (`sameStoredInstant`, `sameBotLease`). Without this, every PostgreSQL deployment rejects its own mandate records ("invalid bot request") and terminal commits ("lease conflict").

The worker borrows the shared sandbox backend; the worker and resettable Studio factories borrow the shared tool-node pool. Settings Reset closes model/catalog-local resources, not the borrowed pool; idle and active Bot attempts retain the same execution owner. The worker owns its dispatch loops, leases and attempts, not the shared infrastructure or retained Home lifecycle. Stopping an attempt must not destroy retained Home data. Worker shutdown cancels and joins its work; daemon-owned execution resources shut down once, after all borrowers have been cancelled and joined.

Scheduler readiness is established when the Bot callbacks are installed. Activation of an enabled trigger requires that wiring, current owner membership, matching revision/version, registered Home and configured model readiness. This readiness check is not an eager model call or permission to create arbitrary compute.

## Durable authority and lifecycle

Product configuration and execution authority are different records:

- **Bot:** mutable aggregate with accountable owner, scope, lifecycle, revision and stable Home conversation identity.
- **BotVersion:** immutable configuration snapshot. A run uses its admitted version rather than whatever configuration a later edit selects.
- **Run/assignment:** durable executable input, intent, occurrence/idempotency identity and progress state.
- **Lease/fence:** exact Bot/run/worker identity, monotonically fenced attempt and expiry. Commits and effects must still belong to the current attempt.
- **Home binding:** server-registered retained storage identity. It is distinct from both the Home conversation ID and a run's session ID.
- **Interactions/approvals/mandates:** typed, separately validated records; none is interchangeable with model-authored consent text.

Revision checks prevent stale control changes. Version pins prevent configuration substitution. Fences prevent late execution results from committing after their authority is lost. Idempotency keys prevent duplicate admission or publication; they are not a substitute for authorization.

Lifecycle transitions are implemented by repository transactions around the state model in `pkg/bot/runtime.go`:

| Operation | Result | Boundary |
|---|---|---|
| Create | Active | Durable identity/configuration creation does not by itself admit an effect or enabled recurrence |
| Pause | Active → Paused | Fence work and apply the repository's approval/schedule rules |
| Stop | Active/Paused → Stopped | Stop executable work under reviewed control authority |
| Resume | Paused/Stopped → Active | Revalidate current activation and configuration requirements |
| Delete | Non-deleted → Deleted | Hide/gate public access and enter retention cleanup lifecycle |
| Restore | Deleted → Paused | Allowed only within the restoration window; does not reactivate recurrence |

Run state is separate from Bot lifecycle. Queued work is claimed into Running. It may complete, fail, cancel, wait for an interaction or become interrupted. Waiting/interrupted work can continue only through the corresponding admitted transition. A paused conversation, a one-off test, an approval answer and lifecycle resume do not implicitly enable one another.

## Production sandbox recipe acquisition

Production injects `BotWorkerConfig.SandboxTemplates` from the platform backend.
`BotHomeManager.ResolveSandbox` resolves the immutable version template before the
first canonical Home client is allocated. `ResolveBotSandboxRecipe` preserves
seed → configured base → oldest-first template ancestors and propagates actual
store errors; it never consults ambient viewer settings or an API global. The
shared Bot Chat adapter receives the same store explicitly, binds recipe selectors,
and uses context-aware first acquisition for email/catalog construction. Retained
Home identity, exact executor lease/generation and lazy readiness are unchanged;
incompatible existing recipes fail closed, never automatically rebased.

## Ownership and exposure

Ordinary remote Bot requests pass through the platform authentication middleware, then `botRequestStore` resolves canonical identity and scope. Personal/team selectors choose a repository; they do not confer authority. Repository selection never silently falls from personal storage to team storage.

Personal repositories require the scoped personal user and actual Bot owner. An organization/team administrator role does not replace another user's personal ownership. Team repositories support live team-member read access and additional role-specific management rules. Exact approval, interactive continuation and permanent deletion have stricter owner checks where required by their operation.

Studio creation currently exposes personal Bots. Existing team repositories and read APIs remain present. Consequently, **Bots are not universally creator-only objects**: team-readable working files, raw downloads and member cancellation are deliberate operation-specific policies. Preview redaction does not imply that exact authorized downloads are redacted.

The installation setting below controls Studio presentation only:

```yaml
feature_flags:
  bots_ui: true
```

`DefaultBotsUIEnabled` in `pkg/config/feature_flags.go` supplies the default when YAML omits the override. `/api/settings/config` exposes the effective `bots_ui_enabled` boolean. Missing/unavailable settings keep the client entry points hidden. This flag is not an authorization boundary, worker switch or API-disable mechanism.

Bot-linked session/file aliases resolve their authoritative scoped Bot and retention state before access. Generic Chat mutation/execution and disposable sandbox/VNC access must not become an alternate route into a Bot's retained execution identity. Reading retained history is not permission to resume compute.

## Shared Chat runtime

`NewBotWorker` builds the Bot Chat factory and runtime adapter around shared Chat. The scoped catalog supplies normal shell/file/process/browser/workflow/drill/MCP and delegation executables. Bot-specific publication, task-workspace, research and accounting/provenance adapters extend that runtime; they do not form a second general tool-dispatch engine.

General Bots are personality-driven workers, not research-first agents. A configured `BotResearchEpisode` retains search serialization, reservation accounting and source observation; its `needs_search`, empty or failed state never blocks ordinary browser, HTTP, web-fetch or MCP tools. Those tools still pass enabled-tool policy, live authority/isolation, session binding and budget checks. Optional search-first, explicit-URL and provided-material detail constraints apply only to the dedicated `researchOnly` continuation lane, not the general worker or interactive dispatch.

New production mandates capture concrete tool identities from the shared Chat declaration catalog (`BotChatToolResources`), including browser, shell/process, sandbox-template and configured cached MCP/A2A tools. Catalog admission does not start executables, discover remote cards or resolve credentials. Bare names, `group/name` disables and qualified integration identities are applied to both executable catalogs and the final composed mandate baseline; network origins and Bot-control resources are not treated as tool names. The runtime continues to enforce scoped stores, live membership, lease fencing, cancellation and budgets. Trusted production execution automatically authorizes enabled browser clicks/submissions/JavaScript and other enabled tools, rather than limiting automatic execution to HTTP(S) navigation, observations or screenshots. Browser read classification remains useful evidence and remains part of conservative classified execution; it is not the production trust ceiling. Explicit approval-restricted tools retain exact-action approval. Tool availability is not permission to bypass transport prerequisites, scoped credential requirements or tenant network rules.

Bot A2A execution uses persisted cards for both schema generation and invocation endpoint/protocol selection, matching admission's concrete identities without execution-time discovery. An enabled integration without cached discovery metadata contributes no Bot tool authority; use the existing authorized integration refresh before new admission. Existing mandates keep their captured resource ceilings: deploying a broader catalog does not enrich an old grant or replay a completed task. A fresh owner message receives a newly admitted mandate.

Each attempt reconstructs the accountable owner's active account, organization and team membership. `authenticateOwner` discards ambient viewer/service values before installing narrowly allowed execution context. In-memory dispatch hints are wakeups containing durable identifiers, not executable authority or saved model instructions.

The supervisor loads admitted input, validates Bot/version/run/trigger linkage, prepares current authority, recovers the registered Home where needed, claims the run, starts renewal, binds the run and calls runtime Start/Resume. Cancellation or lease loss cancels dispatch. Completion joins renewal and commits under the latest fence; a model's final text alone cannot certify an external effect.

Model resolution uses the authorized settings cascade and persistent Home model selection. A run session is not an independent override for that selection. Failed settings reads do not silently use bootstrap providers or another user's private credentials. Team execution does not borrow the viewer's personal store; production configured provider access is confined to its permitted scope.

Catalog construction remains lazy. The server selects the retained binding and mount target, pins `HomeSessionID`, and aliases the logical run session to that retained client. It does not execute a shell probe or create compute merely to discover a working directory. The first authorized executable uses the normal node readiness path, with immutable executor readiness rather than name-based recreation. Task workspace mutations also join that same configured, leased pool client before entering their commit barrier: automatic capture after a daemon-side configured search is a publication even when no NodeTool ran. Reads and receipt verification remain storage-only; neither the workspace backend nor the capture path invents a launch recipe or retries the search.

### Private per-fence executor control

Logical Home/run session IDs are routing identities, not proof that a physical writer has stopped. `BotRunExecutorStore` persists one reservation per exact run fence, including worker, selected Home scope/binding, canonical session and unique generation. `BotRunExecutorBackend` prepares, revokes and verifies immutable backend identity (Docker container ID or Kubernetes pod UID plus deployment/namespace locator). No generic backend signature or public run schema changes.

| State | Transition and recovery boundary |
|---|---|
| Reserved | SQL lease/root checks reserve the generation before preparation; revocation prevents submission and settles as Withdrawn |
| Withdrawn | Durable proof the reservation never reached Submitted; carries no physical identity and permits a successor without claiming physical teardown |
| Submitted | Persisted before backend create/start under lifecycle and SQL fence locks; failed or ambiguous identity recording never permits generic resubmission |
| Bound | Successful identity commit pins the exact resource; readiness checks it without recreating by canonical name |
| Revoking | Lease exclusion precedes durable revocation; join preparation/execution and delete only the matching immutable resource |
| Quiesced | Trusted exact-object verification confirms teardown for that fence; alias absence alone is insufficient |
| RestoredHeld | Backup-imported source controls carry no authority to delete or certify a source-deployment resource; reconciliation must not adopt them |

Interrupted work stays a predecessor until exact teardown confirmation. For version-one controls, that confirmation is the matching immutable executor proof; for version-zero/legacy controls, it is the exact trusted generic cleanup receipt plus the per-run `teardown_confirmed_fence` marker. Missing executor metadata, logical lease fencing, terminal status, alias absence, unknown submission or verifier failure remain unresolved rather than permitting replay or successor admission. Legacy Revoking without identity remains uncertain, not Withdrawn. The one exception is a version-two managed submission whose persisted intent was recorded before the backend call: after SQL exclusion, `ConfirmBotRunExecutorSubmissionAbsent` may withdraw that exact slot, but only after the backend's `VerifyBotComputeSubmissionAbsent` proves (under the same lifecycle lock as `AcquireComputeRun`) that no live incarnation, canonically named container/pod, or object carrying the exact reservation labels exists. The verifier observes only and never deletes by name; presence, ambiguity or an unreachable runtime keeps the submission fenced. An exactly destroyed/removed managed tombstone admits a fresh incarnation for the same owner starting again at epoch 1, since destruction ends the durable epoch chain. Started maintenance retries unresolved terminal-run executor cleanup after restart; terminal status alone does not release a writer barrier.

Imported source controls remain RestoredHeld audit history. Trusted restore into a verified fresh destination Home persists source/target admission evidence that releases the source-history barrier only for that exact destination binding. It never adopts, deletes or certifies source-deployment compute; untrusted metadata or a different destination cannot release the barrier. Private controls are versioned and unsupported versions fail closed. Compatible rewrites preserve controls and destination admissions; rollback to readers unable to preserve/validate them is unsupported.

## Assignments and continuation

Assignments persist their input and intent before execution. Work may need clarification, an exact action approval, additional owner authority or a safe progress continuation. These are distinct interaction types:

- A clarification answer supplies information, not an effect grant.
- An action approval binds executable identity, normalized arguments/effect/target digest, version, checkpoint and current attempt.
- Interactive execution requires the original caller ceiling plus live authority; the ceiling alone cannot recreate a caller after restart.
- Autonomous work uses validated run policy and, where applicable, a durable bounded mandate.

`BotTurnAuthorizationRegistry` is process-local, bounded and expiry-checked. It has no authority-restore API. Loss of the live caller context requires fresh authorization rather than substituting the daemon's accountable-owner principal. These caller-context loss rules apply to registry-backed interactive authorization. Production source-bound mandate admission is independent of the process-local registry; continuation still requires the persisted mandate and fresh validation of current authority. For durable interactive exact-action approvals, `DecideAndRequeueApprovedRun` validates the authenticated owner, live mandate and the scoped server-owned private-worker dispatch trace together; the owner decision does not broaden the mandate or authorize the rest of a worker script. Mandate occupancy is released while waiting and reacquired only at that same approved checkpoint with settled model charges and unchanged cumulative usage. Missing dispatch provenance, consumed approvals and uncertain effects never authorize replay.

Tool authorization precedes secret resolution, startup and side effects. Classification can describe a verified action but cannot replace its executable, arguments or actual target fingerprint. Delegated execution retains narrowed scope, provenance and current authority rather than daemon-global access. Trusted mode changes the enabled-tool approval decision, not historical records: prior approvals, consumed checkpoints and uncertain-effect receipts remain intact, and explicitly restricted integration paths still exercise durable exact-action approval. Prompt guidance must describe the selected typed runtime mode rather than impose classified-only prohibitions on trusted work; neither prompt text nor saved history can broaden authority.

Effect receipts and checkpoints distinguish completed work from uncertain external effects. Recovery must not blindly replay an uncertain send or mutation. A committed progress checkpoint is not equivalent to completion; a restored tool result is not proof a new action was authorized.

Mandate admission, operator policy and cumulative accounting are rechecked at their respective boundaries. Reservation and reconciliation distinguish admitted capacity from actual usage across continuation. Production retains cumulative token, tool and model-cost accounting without enforcing historical local execution caps or whole-run time ceilings. Durable admission/concurrency limits, external-action spend, current authority, operational call timeouts and configured generation-health policies remain enforced.

Trusted invocation completion is separate from result success. `RecordToolInvocationCompletion` binds a joined authorized continuation to its exact run, call, executable and arguments even when it returns ordinary execution feedback (for example JavaScript `TypeError`, a negative result envelope or nonzero shell exit). Progress can durably settle that invocation and return the original failure to the model for correction; neither a successful task, a read-only action, nonexecution nor independently verified external effects are inferred. Report effect state remains unknown without actual effect receipts. Cancellation, tool deadlines, stale leases, revoked scoped authority, budget/policy failures, duplicate invocations and explicit conflicting/unresolved outcome receipts remain fail-closed. Pending calls still block the next model boundary. Final failure summaries identify fixed safe stop categories for unresolved dispatch, stale execution and revoked authority; native wrapped causes remain intact and arbitrary tool/provider bodies never enter public diagnostics.

Ordinary read-only answers use the agent-led flow. They do not require a separate reviewer, narration tool or file publication merely to produce a final answer. Pinned compatibility protocols may impose additional assessment rules, but those do not grant authority or replace current-run provenance.

### Interactive caller window renewal

An interactive message records a caller ceiling that expires `store.DefaultBotRuntime` (15 minutes) after the authenticated request. Elapsed work never extends it. Only an authenticated owner answer or approval (approve-and-continue on a question, or continue-interactive answering a waiting question/plan definition) renews it: `BotTurnAuthorizationRegistry.RenewContinuation` registers fresh request authority with exactly the `RegisterContinuation` narrowing (same subject, org, team and authentication method, no viewer role, intersected roles and scopes) and replaces the live entry and the persisted `Run.CallerCeiling`. A rejected renewal leaves the prior entry and ceiling untouched. Mandate-bound runs renew the persisted receipt through the same check without retaining a registry entry.

Mandate-bound execution continues under the mandate; owner-facing publication authority is min(mandate, current caller ceiling), so a renewed ceiling is what publication sees. A question checkpoint created while the mandate is valid stays `waiting_approval` (the approval is not revoked) even if the caller window lapsed during the work; answering it renews the window. Effectful tools are never permitted by an expired ceiling.

When an owner-facing result cannot be published because the caller window, not the mandate or retention, expired, the reason is `caller_authority_expired` (`store.BotEmployeeReasonAuthorityExpired`, wrapped error `store.ErrBotCallerAuthorityExpired` alongside `ErrBotForbidden`). Its fixed text tells the owner the work is saved and to answer the pending question or use Continue; `approval_or_retention_expired` remains for mandate/retention expiry.

The text an Employee presents together with an `ask_user` question (for example a narration draft) is re-derived from the immutable durable transcript, not copied into mutable work state. `bot_work_read` lists recent `question_drafts` (`draft:<call_id>` ref, digest, bounded excerpt) and `bot_evidence_read` returns the exact text, bounded to 256 KiB with an explicit truncation marker. The resume instruction after a question answer points the Employee at these refs so model-context compaction does not force reconstruction. Drafts are data, never authority.

### Generic Employee outcome ownership

Employee response guidance explains the concrete result to its requester rather than emitting an operation receipt. Responses connect inspected findings to an explicitly stated purpose or established goal when useful, use the conversation's language and Bot personality, explain meaningful limitations without speculative causes, and optionally offer one relevant continuation without scheduling it. Image, content, research and formatting examples include adaptable response illustrations; their assumed facts cannot be copied into real results. No fixed paragraph, mandatory goal/timestamp/offer, extra model turn, or publication change is introduced.

`SystemPromptBuilder.applyBotPrompt` includes `botEmployeeResponsibilitiesGuidance` exactly once for Employee execution: interactive Chat/Home turns, explicitly interactive runs and manual/scheduled background work. Initial, cloned and durable-work-refreshed prompts share this guidance. Private Chat workers, title-confirmation-only stages, control-only conversations, ordinary Chat and Code do not acquire this responsibility paragraph.

The Employee owns the intended complete, useful, usable outcome: clarify only materially unresolved ambiguity, refine relevant context/constraints and anticipated defects from the request without inventing owner demands, and examine the actual deliverable and available evidence rather than accepting worker completion or metadata. Concrete corrections continue via `employee_chat` using the same exact `worker_id`, specific feedback and retained useful work; the Employee re-evaluates the corrected result. Accurately describing a known defect does not resolve it or justify successful completion. The Employee requests an authorized, budget-bounded correction when a defect prevents the intended useful outcome, or reports the unmet outcome as partial/blocked when correction is genuinely unavailable. Recognizing such a defect requires refinement and re-evaluation before successful delivery. It may faithfully organize, trim or refine content within its capabilities and delegates modifications beyond them. Finalized work uses existing retention/delivery tools when applicable; saved intermediates and ready files establish availability, not acceptance. Owner-facing communication remains personality-driven, concise and truthful about completion, partial outcomes and limitations. Learning preserves adaptable preferences and useful approaches, with current evidence for current claims, not a universal checklist or authority inferred from past success.

This is proportional prompt guidance, not a mandatory review call, research pass or fixed workflow. `botSavedArtifactGuidance` likewise requires assessing actual results against the requested outcome rather than making that responsibility conditional on an explicit inspection request; content inspection uses the same saved bytes when needed and available. Existing readiness, immutable-revision, retention, publication, approval, budget and unresolved-effect safeguards remain unchanged. Self-assessment never certifies an external effect or permits replay.

`botEmployeeWorkedExamples` follows the responsibilities in that same Employee-only branch. Four compact request/result/finding/action examples cover image adequacy, content completeness, research support and data-format fidelity. They illustrate same-worker targeted correction and Employee re-evaluation, not task-specific requirements or a mandatory reviewer/tool sequence. Shared branches explicitly permit immediate acceptance of an already satisfactory result. Routine authorized correction is the Employee's decision, not an owner approval step. Escalation is reserved for material owner-only choices, missing owner-only information and explicit runtime authorization boundaries. A reasonable targeted research attempt that cannot confirm a specific fact ends with useful supported findings and precise disclosure of that gap, rather than an unnecessary owner question or fabricated certainty; a result made unusable by a genuine blocker remains partial/blocked. They grant no authority and introduce no runtime quality validation. `TestBotEmployeeWorkedExamples` and `TestBotEmployeeWorkedExamplesExcludedModes` cover initial, clone and refreshed prompts plus excluded roles; model generalization remains a separate live-evaluation requirement.

**Capability boundary:** these prompt contracts prove rendered guidance, not model adherence or successful artifact examination/correction. They add no Employee tool, direct artifact reader, vision input, orchestration retry loop or file-delivery capability. Actual inspection and correction remain limited to evidence and capabilities exposed by the existing runtime; unsupported inspection must remain honestly unverified rather than inferred from a successful worker or ready receipt.

### Durable private worker control

The optional `EmployeeWorkerControlService` complements the unchanged blocking `employee_chat`/`Send` interface with six sealed Employee-only tools: start, observe, steer, stop, continue and await. Start commits a content-free control receipt under the original lease before asynchronous execution. Observe is a snapshot read; Await subscribes to coalesced sequence changes without provider calls. In progress-v1, a bounded terminal-condition Await may return its snapshot before the dispatch joins, but the next Employee turn joins the original worker before parent usage settlement, fresh work reads, progress evaluation or another provider request. A nonterminal Await or unsatisfied terminal watchdog wakeup instead keeps supervision responsive through an intervention-only model boundary while owned work is live, without settling outstanding worker receipts or creating a semantic checkpoint; unknown effects and pending receipts not owned by those live workers fail closed. Startup before the first Await remains asynchronous so construction cannot deadlock behind controller bookkeeping. The Await receipt attests only a scoped control-ledger observation, never worker success or external effects. Trusted function-call identities deduplicate commands across the run; reusing an identity with different arguments fails closed.

A run-owned effect lane serializes worker dispatches and parent executable tools within the same physical workspace. Parent model boundaries and waits release the lane. Sealed control adapters must bypass lane acquisition while retaining cancellation, ownership and live authorization checks; otherwise an observation can deadlock behind the execution it monitors. Steering is accepted durably and applied to the next request only after joined dispatches. Continue reuses the exact conversation and constructed worker, not new authority or budget. Stop cancels and joins before cleanup; unresolved effects fence continuation. Separate strict v1 dispatch and control ledgers remain private and restore from current-run history, never Home projection.

The API acceptance fixture uses personal/team HTTP admission, real SQLite storage, ChatRunner and actual sealed parent tool calls. It covers early handles, provider-free observation/waits, joined steering, same-history correction, injected-clock stall/intervention coalescing, stop/join with known and unresolved effects, transcript restoration with no uncertain replay, and exact owner approval through HTTP followed by server-selected resume and consumed-action rejection. Control and v1 ledgers share the exact dispatch identity; neither a receipt nor approval alone attests an effect. Finalization rejects queued/live execution, terminal receipts whose execution goroutine has not joined, and accepted-but-unapplied steering retained in either memory or the restored durable ledger. Provider-only cancellation may settle zero dispatched tools using the still-live original owner context; cancellation after a missing tool response remains fenced.

Productive fingerprints incorporate only new immutable artifact/evidence digests and settled obligation outcomes. Activity and waiting heartbeats never reset productive time. The trusted watchdog defaults to two-minute inactivity and five-second observation (bounded by the caller's remaining wait/context budget). An unchanged fingerprint emits one coalesced intervention; accepted steering acknowledges that wakeup without declaring progress or causing a second notification. The fake clock establishes runtime behavior, not real-provider speed or judgment.

## Bounded background work

The worker uses optional `BotRunCandidateStore` queries for dispatch, polling, maintenance and predecessor checks; `ListRuns` remains the complete public history API. Personal and team Ent adapters apply exact Bot identity, status/lease predicates, UUID cursor and page limit (at most 200) in SQL **before** runtime body hydration:

| Candidate kind | Selected work |
|---|---|
| Dispatch | Queued |
| Poll | Queued, WaitingApproval, expired/missing-lease Running and unconfirmed Interrupted |
| Maintenance | Expired/missing-lease Running, unconfirmed Interrupted, and terminal runs with unresolved executor cleanup |
| Predecessors | All Running (including a live foreign worker) and unconfirmed Interrupted |

Interrupted rows are settled only when private control metadata `teardown_confirmed_fence` matches the exact positive run fence. Missing markers and nonpositive fences remain candidates. A runtime-only physical verifier or an exact cleanup receipt establishes confirmation; the marker does not change public run history, grant replay authority or rewrite an unrelated Bot root fence. Status indexes narrow queries, but historical Interrupted rows still need the SQL JSON comparison: bounded hydration is **not** a constant-work SQL guarantee for arbitrary retained history. Selected malformed bodies still fail validation; excluded terminal bodies are not decoded. Adapters without the optional capability retain the legacy history path; optimized-store errors do not trigger that fallback.

Knowledge discovery similarly enumerates durable extraction journals rather than replaying report history from zero. Pending and Extracting journals are actionable when their lease is absent/expired; Prepared and FilesReady also admit recovery by their current worker. Committed, NoChange, Held and Aborted are settled and excluded. Discovery is causally paged by source sequence and journal ID with a versioned cursor independent of row retention, not a recent-report window. An earlier unsettled source blocks preparation/begin for a later correction; random UUID order is not causal order. Expired Extracting work is resolved as uncertain before fresh generation; it is not replayed. Prepared/FilesReady recovery resumes persisted publication work without regenerating the model decision. Legacy adapters lacking the optional pending interface retain report-identity discovery.

A started worker isolates learning in one joined auxiliary slot. Its FIFO mailbox holds at most 256 scope/route/Bot identity hints, coalesces duplicates and records one follow-up for an active Bot. Overflow drops only hints, never journals; maintenance refills from durable state and resumes at the first missed Bot. A captured refill key is retired only after a complete traversal proves it absent (for example after deletion); partial traversal/cancellation retains it, and completion cannot erase a newer overflow cursor. Learning cannot occupy the serial maintenance loop. Explicit `Poll` is the compatibility exception: it waits for and uses the same single learning slot synchronously. Stop/Drain cancel and join auxiliary learning, reject new activation and discard only in-memory backlog. Graceful Drain preserves admitted Poll execution until its settled progress handoff and declines subsequent learning without failing that Poll; Stop (including drain-deadline fallback) cancels Poll callers. Every hint reconstructs current owner/scope authority before journal access.

Payload-free stage timings distinguish learning queue wait, discovery, extraction, recovery and publication. Mailbox counters track enqueue/coalescing/overflow/start/completion/failure/cancellation. These are processing diagnostics, not external-effect receipts or a fixed wall-clock speed guarantee; they contain no prompts, credentials or source payloads.

## Scheduling and triggers

Bot recurrence uses the existing scoped scheduler and durable `bot_trigger` rows. There is no second timer database.

`AdmitScheduledRun` receives occurrence identity and resolves saved input transactionally. Admission checks active Bot/version, exact owner/trigger/job linkage, enabled state, saved occurrence and immutable trigger configuration. A manual request cannot impersonate scheduler admission. Scheduler payload routing hints are not identity.

Occurrence keys make admission idempotent. Open assignments may coalesce later occurrences according to the saved rules. An interrupted assignment does not automatically permit another attempt: ledger and teardown state must establish safe continuation or new occurrence admission.

Schedule controls are source/version/authority-bound operations. Some changes remain deferred until the originating run commits and releases its lease. Durable operation receipts coordinate recovery and final Home feedback without regenerating model work solely because presentation is unfinished.

Conversation, one-off execution and recurrence consent remain separate. Answering a question or continuing an approval does not silently enable a disabled schedule. Timezone, requested cadence, saved scheduler state and next occurrence must not be inferred from model narration when committed control state exists.

## Retained Home and storage

The storage model is hybrid:

| Data | Storage responsibility |
|---|---|
| Bot/run/control state, approvals, activity and runtime session records | Scoped SQL repositories with transactional identity/concurrency checks |
| Immutable configuration/workspace objects | Typed `BotContentRef` with scope, owner, kind, revision, key, size and digest |
| Pre-Home and independently owned intake/template objects | Configured `DataDir/bot-content` staging, outside compute mounts |
| Selected Bot-owned content and working files | Registered retained Home backend, using capability-specific confined operations |

Runtime record bytes are not universally externalized into Home files. Configuration selection copies the supported Bot-owned reference closure into the registered Home adapter without transferring ownership of independent intake/template objects. Selection does not itself authorize staging garbage collection. Explicit owner-authorized `CollectBotStagingOrphans` collects only old unreferenced document/full-memory objects with a grace of at least 24 hours. It rejects active leases/deleted Bots and retains the SQL root write fence plus publication/directory locks through typed live/backup closure validation, filesystem inspection and unlink. Memory writers acquire the SQL selection fence before staging and retain it through selection, so neither active writers nor rollback-selected snapshots are swept. Unknown kinds, opaque JSON, age alone and missing receipts confer no deletion authority; reads/startup do not run GC.

Home registration is server-owned and validated against tenant, Bot and owner. The selected backend binding, including its exact saved storage scope/reference, is durable authority for recovery; current personal/team principal selection must not reconstruct or substitute that scope. A stable conversation ID does not mean Home has been physically provisioned. `EnsureBotHome` remains explicit provisioning; `RecoverBotHome` checks only the registered selection, without allocation or compute startup. Missing storage, mismatched bindings or unsupported recovery fail closed, creating no replacement volume/subtree and never selecting viewer-owned storage. Attempt/container cleanup retains Home; physical purge belongs to a separate authorized retention operation.

Home preclaim preparation owns bounded retained-file attachment operations in `prepareExistingBotHomeSession` and `prepareInteractiveHome`; trusted caller/owner rebinding carries only that resource lifetime. `initializeBotHomeDocuments` owns its own bounded operation across all five required checks and create-only writes. Each compiled process still validates current storage/mount identity, source digest and commit authority; no mutable bytes, membership, lease or binding are cached. All helpers are joined and removed before preparation returns (including failures), and cleanup errors fail preparation before claim. Already registered Homes only recover their saved volumes: no overlay rehydration, executor launch or document reinitialization occurs.

Writes stage bytes and cross a live lease/CAS commit barrier before atomic selection. Reads validate scope, kind, revision, size and digest. Mutable working files cannot substitute for immutable selected records. Protected credential/runtime paths are not ordinary user files.

Docker provides retained Home/private workspace volumes; Kubernetes provides scoped PVC reservations and attachment identity checks; OpenShell provides gateway-backed retained operations. After positive compute absence, supported Docker/Kubernetes retained operations may borrow an operation-owned, exact-binding inert storage helper, including authorized publication writes. Helpers expose no shell/script workload path, use read-only mounts for reads and only required writable mounts for mutations, and are cancelled/joined/removed by their owner. Inspection, ownership or execution errors are not absence and never trigger retry through a replacement helper. An incompatible admitted template/layer chain rejects while preserving the retained overlay; it does not silently launch the old recipe or automatically rebase storage. Each backend exposes capabilities explicitly. Path operations enforce confinement and reject unsafe traversal/link/mount patterns according to the backend's implementation. An unsupported capability fails closed instead of falling back to daemon files.

Deletion cleanup uses durable reservations bound to owner, tenant, Bot revision and Home identity. Restoration expiry and matching physical deletion confirmation govern cleanup completion. Public content access remains gated by deletion/tombstone state while storage cleanup is pending.

## Tasks, skills and knowledge

Tasks organize durable work and its retained workspace. Design assets, working files, immutable references and internal execution receipts serve different purposes. Task scratch execution is available only where the selected backend explicitly supports it. Publication preparation resolves idempotency and the next candidate revision through targeted per-task SQL queries rather than loading a Bot's entire revision history, so a long-lived Bot with thousands of historical candidates keeps publishing; expected-head, parent and CAS invariants are unchanged.

Skills and learned knowledge describe methods or facts. They are not executable approval, policy replacement or authority escalation. Selection/commit validates ownership and source references; runtime reads use the exact selected revision rather than arbitrary retained paths.

Ordinary Bot turns load a bounded advisory index/evidence projection from SQL-committed knowledge heads, alongside the critical Home documents and `MEMORY.md`; extraction publication does not require a later `memory_save` to become recallable. `ReadCommittedBotKnowledge` resolves committed journals/heads and the exact saved Home snapshot under the publication root lock, verifies source/revision/digests and rechecks current authority after I/O. Prepared files, uncommitted filesystem residue and legacy memory/report rows are not recall sources. Scoped read-only `bot_knowledge_search` returns bounded head paths/digests and `bot_knowledge_get` requires both. Its pages pin the committed source digest and a separate escaped/redacted presentation digest; continuation returns the complete presentation without splitting UTF-8, with each encoded response at most 16384 bytes. Presentation bytes are advisory, not raw-file integrity evidence; learned Markdown is quoted, placeholder-escaped and redacted, never treated as instructions or effect evidence. Missing/inconsistent recall produces no partial projection or alternate-storage fallback.

Knowledge extraction selects complete mandatory current-run evidence plus bounded optional recent Home and prior-file context. Its versioned selection receipt records session/cursor ranges, counts, completeness, historical omission and full-content versus excerpted file paths. Current evidence is limited to 128 events/128 KiB; recent Home uses up to 24 events/32 KiB. Prior-file selection retains at most 64 paths, digest/size metadata, a 64 KiB full-summary budget and up to 256-byte UTF-8 excerpts for files that do not fit. That budget is allocated target-first: a file explicitly named by the correcting source receives its whole content whenever it fits what remains, and only then do other files reserve excerpt space, so a valid 60 KiB named target is not demoted by 63 unrelated reservations. Every one of the at most 64 paths keeps its exact digest and total summary bytes never exceed the budget. Excerpts do not establish exact prior content for replacement; publication retains its existing source/digest and overwrite checks. The final encoded extraction input remains subject to the store's input-size limit.

`Complete` describes the selected mandatory source, not exhaustive lifetime Home history. A Home-backed turn begins at its exact admitted owner-event cursor; separate run sessions start at their own beginning. Typed private-worker envelopes retain bounded issuer-owned tool evidence even when the outer event has no public content. Tool calls/results are paired by worker/dispatch, invocation, branch and call identity and included once; exact duplicates do not create another observation. Unknown envelope versions, malformed payloads and conflicting duplicates cannot certify completeness. Missing, ambiguous, unsupported, credential-bearing or oversized mandatory evidence remains Held rather than silently truncated into a learnable source. Private evidence is not promoted to public prose. Omitting older Home history alone does not make the current source incomplete. Readers without bounded transcript support fail closed for learning rather than loading lifetime history. See [bounded Bot learning transcript reads](sessions.md#bounded-bot-learning-transcript-reads).

Selection bounds learning context, not all storage I/O: the prior-file snapshot still runs under the existing workspace/backend file-count and byte bounds before selection, and safety checks include omitted prior-file content. Selection metadata participates in source/digest validation, with legacy digest compatibility only when selection is absent. Older binaries do not understand the additive selection receipt/private controls; rollback to such binaries after writing these records is unsupported, not a reason to discard metadata or weaken validation. Independent intake/template storage remains independently owned even when a Bot references it.

Before its first model submission, Pending extraction prepares a one-time lease/revision-fenced snapshot of current prior files after earlier causal sources settle, prioritizing affected complete files over other paths. Original issuer input, owner message, tool evidence and transcript provenance remain immutable; only prior-file context and its selection metadata may refresh. The prepared input and digest persist across restart. Both that refreshed preparation and a separate pre-dispatch verification of already-persisted prepared input use one bounded semantic source scan: it checks raw owner/outcome/prior-file fields and recursively decoded scalar values from the supported JSON-bearing conversation, review, and tool argument/result evidence. A scan that reaches its scalar/depth bound is incomplete and fails closed: intake suppresses duplicated evidence with `source_uninspectable`, and preparation/dispatch hold before budget reservation or model invocation. A secret matching newly registered or rotated credentials similarly holds the journal as `credential_source` — or `safety_unavailable` when no redactor is installed; initial source retention uses the same policy and suppresses evidence rather than storing a redacted digest substitute. Decoded model decision reason, paths, content, and evidence IDs receive the same credential check before publication. Redacted text is never substituted as a fake exact-digest replacement snapshot. Extracting uncertainty becomes Held rather than regenerated; Prepared/FilesReady publication reuses its persisted decision rather than calling the model again. Held and settled decisions are not replayed. Rollback to readers unable to preserve and validate prepared-input fields is unsupported. A stale expected knowledge head/file CAS settles durably as Held (`ErrBotKnowledgeStaleCAS`), excludes that journal from actionable discovery and preserves the newer selection. Transient backend/verifier errors are not automatically stale conflicts or terminal denials.

Cumulative accounting checkpoints preserve a known cost value across restart and merge; unknown cost stays unknown rather than inventing a price. Auxiliary extraction persists outstanding shared-meter reservations before generation and actual aggregate usage before settlement, without charging the same call twice or refunding an uncertain crash.

### Owner retention review API

`GET /api/studio/bots/{botID}/knowledge-retention` returns scoped committed heads, bounded journal pagination and retirement identities without provisioning Home or reading arbitrary filesystem residue. Authorized team readers may inspect this projection; only the actual Bot owner can change retention policy or restore a retirement, including when another team member has administrator privileges. Revoked membership fails closed.

Reviewed restore requires the exact retirement journal/identity, current policy revision, expected current head (or explicit absence), confirmation and a reason. The API hydrates a request-scoped credential redactor from the same stores as file previews; team scope excludes personal credentials and unavailable credential safety rejects before queueing. Historical content and source remain immutable. A new issuer-written owner-action journal records the exact review and original source and publishes through the existing root-fenced rotation publisher. Successful restored heads are pinned in the committed metadata. An exact retry while its publication lease remains valid resumes that journal instead of generating another owner action; a changed review or stale head must be reviewed again. No model generation or old paid extraction replay occurs.

### Retention bookkeeping and compatibility

The additive `BotKnowledgeRetentionReviewStore` exposes scoped `GET /knowledge-retention` and owner-confirmed `PUT /knowledge-retention` through the existing Bot authentication boundary. Listing reads committed/held journals in bounded causal pages (source sequence and journal ID), returns retirement identities/reasons without raw source/tool evidence, and never starts compute or writes defaults. Pin/unpin requests bind the exact active identity and current policy revision; unpin removes only the owner pin, never conservative category protection. Current entry metadata records the latest authenticated review actor/reason/action; it is bounded provenance, **not an immutable complete owner-action audit**. Restore uses the optional retained-Home publisher as described above. Reviewed obsolete/conflict overrides are not yet exposed.

Retention contracts are versioned independently of extraction source, prepared-input and model decision digests. The optional `BotKnowledgePublicationPlan` binds an exact decision digest and at most 64 retirement identities (path, raw content digest, extraction ID and head revision), with typed reasons and its own plan digest. The explicit disk-only knowledge codec retains this evidence; SQL retains only its digest alongside the existing content reference. Unknown versions, malformed identities, changed plan digests and overlapping addition/retirement paths fail validation. Absent plan fields preserve historical serialized input and decision shapes, including nil/empty slices.

The optional `BotKnowledgeRetentionStore` capability exists in personal and team scope without changing `BotStore`. Owner-authorized reads and explicit metadata-only CAS writes retain the existing SQL root lock; transaction-bound JSON updates preserve unrelated metadata and check root revision/sequence/fence. `knowledge_retention_v1` contains only the current policy and a maximum of 64 active-entry records with bounded successful-use/sequence counters, not an ever-growing audit history. Reads project exact scoped heads, reset metadata when an identity changes, and do not write defaults. Writes require every entry to match a scoped committed head/journal; unknown IDs cannot grant authority. Missing metadata defaults to a conservative 64-file/1 MiB policy: preference, procedure and failure/safety paths are protected, ordinary general knowledge is eligible, and unknown paths are ambiguous. No confidence, expiry or semantic supersession is inferred from prose; filesystem atime is not successful retrieval evidence. Historical retirement evidence belongs in immutable journals.

Publication-capable plans additionally bind a positive `PolicyRevision` and sorted unique complete exact `PreTree` (at most 64 heads); legacy plans missing these optional fields remain codec-readable but inert. `ValidateRotationPublication` is separate from legacy codec validation. Old helpers refuse rotation rather than silently ignoring retirement evidence. Ent schemas, generated clients, generic sandbox interfaces, executor fences and source/decision hash semantics remain unchanged.

### Atomic rotation publication and recovery

`BotKnowledgeWorkspace.PublishCommitted` checks the optional Home rotation handshake, then supplies a complete raw physical snapshot under scoped SQL root authority. The repository verifies committed provenance and content for every active head, conservative metadata, exact source/decision path references, and no active executor/predecessor. `PriorFiles` is a context inventory, not itself a decision reference: merely listing a current head does not protect it from retirement. Bounded deterministic exact path mentions in immutable source owner/outcome/tool evidence and decision reason/proposal content protect the matching current identity; incoming target paths remain protected independently. No semantic reference inference or source/decision digest rewrite is involved. Existing owner pins, conservative categories, conflict protections and entire-active-tree/live-run barriers remain unchanged. It persists the deterministic exact plan in a separately committed transaction before physical effects. The subsequent root-locked publication rechecks lease/revision/causal order, current policy revision and full exact SQL pre-tree.

Compiled Docker/Kubernetes publication stages the complete resulting learned tree, preserving historical receipts and removing only exact validated retirement identities. The receipt binds the plan digest/pre-tree alongside the unchanged decision/source identity. Directory exchange, fsync and exact full-tree readback precede scoped Bot/path/digest/extraction/revision CAS deletions and additions. Physical success followed by SQL rollback is not a distributed transaction: the saved plan and same physical receipt recover without model replay, fresh snapshot selection or reranking. Unrelated recall fails closed while committed SQL disagrees with physical bytes.

Fresh deterministic `no_safe_rotation`, `oversized_incoming` and positive overall workspace capacity refusals settle Prepared/FilesReady to Held and release causal discovery. Held is never automatically replayed. Active work and transient/deferred transport retain the decision and any saved plan; authority loss/cancellation/uncertainty never become safe deletion evidence. Safety, stale-CAS, no-change and Extracting uncertainty behavior remain intact.

### Pure rotation policy (selection only)

`PlanBotKnowledgeRotation` takes authorized exact active/incoming content identities, raw SHA-256 and byte counts, committed source sequences, conservative retention metadata, the unchanged decision, exact protected references and typed owner-reviewed changes. It rejects malformed/stale identities, inconsistent metadata, invalid UTF-8 and unbounded lists. It performs no I/O, file retirement, metadata write or publication; returned slices are independent of caller input. The caller must establish scoped readback and owner-review authority before invoking it. Source/decision serialization and digests are unchanged.

| Category or state | Selection rule |
|---|---|
| General `knowledge/` notes | Eligible unless pinned, referenced or conflict-marked. Explicit reviewed supersession ranks first, exact raw-content duplicates second, then lower successful use count, older last-used/source sequence, stable path/digest. No semantic similarity or prose inference. |
| `preferences/` | Protected by default. Only an explicit owner-reviewed same-topic relationship to an exact surviving preference, or reviewed same-path replacement, can supersede category protection. Pins and references still win; same-path incoming targets are never retired. |
| `procedures/`, `failures/` | Protected unless the owner explicitly reviews the exact entry as an obsolete **derived note**. Recency, low use or a duplicate alone never releases these categories. |
| Actual skills and versioned revisions | Outside the learned-content namespace and never candidates, including for obsolete-note overrides. |
| Owner pin, incoming target, exact decision reference | Never retired, even with a reviewed override. Supersession replacements are also protected. |
| Ambiguous conflict | Retain both entries and return their identities as `NeedsReview` (needs_review); a reviewed override cannot evict them. |
| Live lease or resumable active work | Protect the entire tree. A fitting nondestructive proposal can be planned; necessary retirement returns typed retryable `BotKnowledgeRotationDeferredError`, not terminal capacity refusal. |

Projected capacity uses raw UTF-8 content bytes with exact replacement deltas, at most 64 files/1 MiB (or the narrower configured policy). Publication receipts are not learned content; this does not exempt them from overall workspace limits. Duplicate groups always retain at least one projected copy across all selections, including mixed reviewed supersessions and duplicate retirements. Protected/incoming copies can be that survivor. Incoming content that cannot fit by itself returns typed `oversized_incoming`; exhaustion of safe candidates returns `no_safe_rotation`. Errors return no partial plan; publication classifies deterministic capacity under fresh scoped authority.

Manual policy checks: run the named `TestBotKnowledgeRotation*` tests and inspect ranking, protected-category overrides, duplicate survivors, exact file/byte boundaries, replacement deltas, malformed reviews, retryable active-work deferral and reordered-input determinism. Physical certification additionally requires `TestBotKnowledgeRotationDockerPhysical` with explicit rebuilt local helper image and retained layers/tool-template prerequisites; skipped opt-ins do not certify publication.

### Final manual retention acceptance

Repeat the same journey for a personal Bot and an owner-operated team Bot:

1. Fill learned knowledge to quota with eligible general notes alongside pinned preferences, procedures/failure notes and explicitly referenced paths. Finish all active work, then teach a fitting new lesson that requires rotation; verify only safe nonreferenced notes retire and protected guidance remains.
2. Inspect Memory's active/retired lists and retirement audit: exact paths, digests, reasons and original provenance must agree with the committed publication. With no safe candidate, confirm a visible Held capacity refusal and that a later fitting correction still learns.
3. Review an exact retired identity and current head/policy revision, cancel the restore, and confirm no head or audit mutation. Review again, explicitly confirm with a reason, and verify the restored bytes are active and pinned without replaying paid extraction or overwriting an unreviewed newer head.
4. Reopen the database/daemon and Bot conversation; refresh Memory and retrieve the restored lesson. Active heads, retirement history and owner actions must survive. Interrupted physical publication must recover its saved plan/receipt without reranking; unavailable/inconsistent recall must show the fixed warning rather than remembered content.

This is an acceptance checklist, not recorded release signoff. Controlled HTTP/SQLite fixtures and fake Kubernetes checks do **not** certify live Kubernetes, PostgreSQL, power-loss behavior or paid-model semantic quality/adherence. Physical Docker certification separately requires the rebuilt helper image and explicit retained layers/tool-template prerequisites; missing or skipped opt-ins are unverified.

## Publication and delivery

Publication projects committed work onto a public surface. It is not the act of running a tool, producing model text or ending a stream.

Report publication validates committed source identity, report sequence, eligible artifacts, presentation and required operation receipts. Speech and file eligibility are independent: a file-only publication can retain an authorized artifact without exposing private prose. Pending presentations or unfinished operations prevent premature claims.

Home conversation, private worker execution, run inspection and external notification are distinct surfaces. Private text and raw worker tool outcomes are not automatically promoted into Employee-facing narration. Projection occurs before generic artifact discovery so alternate aliases cannot reconstruct protected raw execution output.

External delivery validates exact authorized bindings and destinations. A transient destination/verifier outage before transport defers the unsent notification for retry rather than permanently skipping it; explicit authorization/destination denial remains distinct. A notification claim records uncertainty before transport I/O; ambiguous outcomes are not reclaimed for blind retries. Positive transport evidence is required for delivered state. Delivery evidence is separate from factual quality or the truth of an external effect claim.

Dedicated previews apply scoped redaction. Authorized raw downloads retain their exact-byte semantics, and team exposure policy must account for that distinction. Download tickets are short-lived, exact-object authorization mechanisms, not general login credentials; their membership/account checks remain part of redemption.

## Clients and canonical events

Studio and terminal clients consume the same committed control model and canonical Chat event projection. Home presents one accountable chronology; run views inspect attempts separately rather than interleaving private worker activity into that chronology.

The client reconciles snapshots and interaction state before enabling actions. Scope/owner changes, revoked authority and failed loads clear protected state. Cursor, generation and identity checks reject stale updates. Client detach does not cancel daemon work; explicit stop/cancel is a separate operation.

The current terminal Bot client consumes canonical Chat events with projection metadata, not a legacy transcript-event envelope. Before strict `BotFinalOutcome` DTO decoding, `botTranscriptEvents` removes only the documented transport keys `_projection`, `timestamp` and `invocationId`; unknown application fields still reject the frame. Both live follow and history replay pass through `Bots.Watch`, the same mapper and the sole transcript reducer, retaining one final report identity.

The Studio saved-file library retains selected artifact identity while background Loading or transient Error suspends preview access. Ready restores that same selection when the artifact remains; successful disappearance, Home/owner change or authorization/deletion invalidation clears it. Loading never claims the library is empty; transient errors offer Retry and non-actionable last-known rows, while unavailable state exposes neither protected previews nor rows. Desktop and mobile panes share these transitions. Snapshot failures use typed transient/unavailable classification: snapshot-only 503 retains the scoped selection but suspends preview until recovery; 401/403/404/410 clears protected snapshot content. Registry refresh follows fresh cursors over only the previously loaded page range and publishes that range atomically, with deduplicated ordered rows and the final continuation cursor. First-page absence is not deletion evidence for a selected later-page artifact; a later-page transient failure retains the entire last-known range for retry. Home mismatches invalidate the range rather than retaining cross-Home rows. Refresh never performs an unbounded all-registry scan.

Compact raster delivery exposes original Download independently of preview loading, preview-only 415/503 failures or unsupported preview size. Authorization/deletion 401/403/404/410 removes compact byte-access actions. Successful previews retain shared image-overlay controls; every original download uses the existing scoped adapter and same-origin exact-object ticket validation, not an unscoped URL. The controls for lifecycle, scheduling, model selection, policy and run state are database-backed control state, not ordinary retained files. Studio Details presents those controls alongside eligible files without conflating the two.

Clients must distinguish running, waiting, interrupted, error and completed states. A transport `done` event only closes that transport turn; it is not independent execution certification. Public exception text is bounded and redacted, while operational diagnostics remain separate from user-facing conclusions.

## Capability boundaries

- UI visibility does not disable Bot APIs, recurrence or workers.
- Personal ownership and team membership are different exposure models.
- Home conversation, retained storage and disposable compute are different identities/lifecycles.
- Scope selection, model narration, skills and saved checkpoints do not grant execution authority.
- Preview redaction does not promise universal redaction of exact raw downloads.
- Recovery must preserve uncertainty; it must not turn an ambiguous external effect into automatic replay.
- Backend capability checks are not certification that every deployment configuration is safe. Privileged development/lab settings are not multitenant production defaults.
- Architecture describes contracts. Test commands, candidate-specific results, release signoff and deployment evidence belong in testing/release material or historical records, not appended here as current design.

## Related architecture

- [Studio API](api-studio.md)
- [Agent engine](agent-engine.md)
- [Sandbox backends](sandbox-backends.md)
- [Sessions](sessions.md)
- [Remote CLI client](remote-cli-client.md)
- [Testing](testing.md)
s.
- Architecture describes contracts. Test commands, candidate-specific results, release signoff and deployment evidence belong in testing/release material or historical records, not appended here as current design.

## Related architecture

- [Studio API](api-studio.md)
- [Agent engine](agent-engine.md)
- [Sandbox backends](sandbox-backends.md)
- [Sessions](sessions.md)
- [Remote CLI client](remote-cli-client.md)
- [Testing](testing.md)

### Trusted invocation completion and effect evidence

`pkg/launcher/bot_progress_dispatch.go` records an in-process invocation completion only after an authorized trusted tool continuation returns successfully. `pkg/bot/tool_invocation.go` binds it to the run, call, concrete executable and argument digest; negative result envelopes, nonzero shell exits, cancellation and duplicate receipts cannot certify completion. This is evidence that the tool returned successfully, **not** independent verification of external effects, read-only classification, source usefulness or task success. Existing negative/conflicting effect receipts remain authoritative.

`pkg/api/bot_runner_report.go` consumes this separate receipt without adding a generic missing-effect-metadata warning. Unclassified completed invocations retain `unknown` external-effect state, including across progress restoration; they never become `read_only` or `confirmed`. The agent can assess completion from actual results without a false unresolved classification warning. Uncertain/error invocations retain conservative report and no-replay boundaries. Classified execution remains unchanged.

### Save-first generated-output boundary

Bot producers carry an owner/run-bound `common.GeneratedArtifactSink`. A successful
screenshot, model raster image, PDF or finalized recording saves exact bytes into
retained `outputs/generated/`, snapshots them immutably, and commits the versioned
artifact registry before returning a compact reference. The memory-only image
observer preserves model inspection without base64 in control metadata. Without a
Bot sink ordinary Chat/Code result behavior is unchanged.

The producer/run/call/output-index determines a stable snapshot and artifact identity.
Runtime reconstruction reuses the saved create-only bytes; existing registry records
are lease-rechecked through idempotent commit, and receipt accumulation deduplicates
by saved path and digest. Trusted revision adapters may supply `SupersedesID`; the
registry validates that relationship. Registry failure returns an error without a
ready receipt, retaining working bytes for recovery rather than repeating capture.

Only the pinned built-in NodeTool's independently verified `load_file` or
`write_file` receipt can register retained `outputs/` files at shared dispatch.
Read tools, source edits, arbitrary sandbox paths and model/MCP path claims are not
eligible. Explicit `publish_file` uses a stable saved-path/digest identity so loading
or publishing the same saved bytes does not create another artifact. Completion
report recovery registers its deterministic immutable snapshot when the registry is
available, while preserving existing report/review gates. Recording start/status
never publish; failed finalization never opens the recording stream.

### One-time final tool views

`NewScopedChatRuntime` guards the complete execution catalog first. Optional
`ChatRuntimeHooks.FinalizeToolView` and `FinalizeChildToolView` then narrow copied
containers, retaining exact executable/lazy-toolset identities, before any final
index or provider declarations are built. Ordinary Chat/Code callers leave these
hooks nil. Flow/drill execution and distillation retain the full guarded catalog;
the Employee's model-visible index does not grant direct execution. Sealed proposal
and Employee worker-control tools remain native, not progressive external targets.
Workers preserve qualified A2A identities and guarded lazy MCP sets. Each worker
still owns fresh inputs, bindings, secrets, conversations, compaction and cleanup;
there is no shared mutable agent or credential/authorization cache.

The controlled personal/team `TestEmployeeConstructionHTTPAcceptance` uses HTTP
admission and the production daemon worker: one Employee index plus one worker
and one narrowed child index (three physical builds, versus six with discarded
intermediate/replacement indexes), one worker construction across same-handle
correction. Payload-free counters report work counts; timing spans report actual
setup/execution, not synthetic provider speedups.


### Atomic committed Employee final outcome

Eligible fresh agent-led Employee finals are published in the terminal `CommitRun`
transaction. Their Home row contains `bot_final_outcome`; the canonical transport
emits exactly one `bot_final_outcome_v1` presentation frame, combining immutable
publication identity, final text, optional reviewed file publication and the bound
terminal `BotRunState`. Early `bot_artifact_ready_v1` means availability only.

The API compares the full outcome with the scoped committed final reader and
checks exact publication event, report sequence, Employee speech, text, timestamp
and optional file receipt before projecting. It constructs a new allowlisted row,
never forwarding original actions/private worker ledgers or storage references.
Canonical projection returns before legacy text/file branches and deduplicates by
event identity. Consumers apply content and matching-run state together; a final
for A cannot terminate B or generic transport. Historical/coordinator and ordinary
Chat behavior retain existing readers.

`ASTONISH_BOT_BROWSER_PATH=/absolute/installed/chrome bash
scripts/verify-bot-final-outcome.sh` builds Studio and runs the isolated production
HTTP/SQLite headed-browser gate for personal/team. Missing executable, skipped
cases or zero matched tests fail closed; no browser downloads or live daemon
restarts occur. Controlled provider counts do not prove paid-provider latency.

## Bot model usage is accounting-only

Production Bot parent, worker, auxiliary search/knowledge and Employee narration calls use `provider.NewAccountingLLM` with the original shared ledger. Dispatch does not estimate media/text tokens, require a known model tariff, reserve estimated usage, clamp output, or construct a synthesis budget reserve. Historic token, tool, model-cost and whole-run runtime caps do not block execution or correction. Actual cumulative provider usage is reconciled once per call; unknown cost remains unknown. The dedicated knowledge extractor likewise creates a zero-valued accounting identity, not a maximum-output hold. Generic `NewRunBudget` and ordinary provider budget contracts remain available outside production Bot execution.

Cancellation, live membership/mandate authorization, authority expiry, lease fencing, explicit operational call timeouts, effect uncertainty and durable receipts remain enforced. Mandate model settlement preserves the original local actual usage even when revocation prevents a durable write; it does not grant permission to dispatch again. External action-spend authority and scheduler daily/concurrent admission are not model operating budgets and remain unchanged. `TestEmployeeSavedRasterNoBudgetHTTP` proves saved PNG/JPEG through real SAP `gpt-6.1-sol` Responses HTTP and a same-ledger correction with zero historic caps and an estimator callback that must never execute.

### Artifact registry delivery

Personal Bot content lives in the owner's stable personal namespace inside the
organization (`store.PersonalBotContentTeamID(owner)`), never in whichever team
the viewer has selected; the artifact list, stat, preview and download accept
that namespace for personal Bots (and the request team for records written
before it), and nothing else. A malformed or foreign registry record is skipped
and logged rather than hiding the whole list. PNG/JPEG previews are capped at
16 MiB and 16 Mpx and at most four full decodes run concurrently.
