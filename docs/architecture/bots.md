# Bots inside Chat

## Current unreleased lifecycle

Created Bots are Active immediately: ordinary, source, template and promotion
creation does not queue work or enable schedules. Explicit title-first creation
admits exactly one requested turn. There is no Draft status/banner, activation
onboarding or obsolete lifecycle migration. Active, Paused, Stopped and Deleted
retain scoped authorization; physical Home is prepared lazily when authorized work
requires it. Resume never revives disabled recurrence. Unrelated schedule edits
preserve exact enabled/next-run state. Answered question cards remain at their
original chronological position live and after reload. See
[Active lifecycle and recurrence](bot-draft-activation.md).

## Objective-owned employee loop

The immutable `BotWorkContract` records what the owner asked to achieve;
`BotAgentWork` is revisable working context, not a second agent engine or an
execution grant. Execution uses Chat's shared agent loop, configured catalog and
tools. After clarification the employee acknowledges the actual assignment,
inspects observations, changes queries or requests dependent actions as needed,
and stops when evidence is sufficient for that objective. This is adaptive
sufficiency, not a news classifier or fixed research checklist. Adequate first
results can finish immediately; useful partial results disclose material gaps.

Fresh read-only work defaults to a sourced final conversation answer with an
integrated self-check: no mandatory plan, reviewer or file publication. Explicit
artifact requests and explicit review contracts keep their durable publication
paths; historical candidates/reviews are not repinned. Retained files, model
prose and remote JSON cannot create permission or receipts. Harmless requested
search counts are bounded by the saved grant; malformed calls receive concrete
pre-dispatch feedback, while true authority/budget blockers and uncertain writes
remain fail-closed and must not replay.

Committed owner-run notifications feed bounded priority dispatch independently
of maintenance, with per-Bot exclusion and joined cancellation/drain. Immutable
read-operation windows and same-transaction write coalescing reduce bookkeeping,
not durability or mutable authority checks. Studio and native terminal consume
the same ordered committed acknowledgment/tool/final transcript in live and
restored views; uncommitted final text is never promoted to completed work.

See `bot-runtime-evidence.md` and `tests/e2eboot/README.bots-acceptance.md` for the
controlled-local employee acceptance tier and mandatory exact Chat-comparison,
historical-envelope provenance, authority and cold-restore evidence bindings.
These bindings are requirements, not claims that a started integrated run passed.


## Durable authority versus product records

The minimal durable execution core is Bot identity/configuration and current scoped
ownership, immutable admitted assignment/grant pins, run and exact occurrence
identity/idempotency, lease/fence, cumulative accounting/reservations, exact approved
actions and effect receipts, immutable publication identity and essential continuation
state. These records prevent double admission, stale execution, overspend, effect
replay and publication of a different result; removing them is not merely cleanup.

Not every persisted family is that core. Copied Home/run transcript visibility rows
are projections of ordered conversation and committed result provenance, not fresh
authority. Publication and postcommit delivery/outbox records serve distinct duties:
the immutable result owns bytes/identity; delivery tracks exposing that result under
its own authorization and deduplication rules. Neither a copied transcript nor
successful delivery authorizes work replay. The separate Bot memory catalogue/source
provenance supports retrieval, attribution and correction; its indexes and compact
`MEMORY.md` view are derived/rebuildable, not grants or a second canonical conversation.
Rich Work assessments, repair history, skills and learning are product scope for
selected/historical contracts, not mandatory durability for every read-only answer.

**Shared-memory consolidation is still unmet.** Shared Chat execution does not mean
the Bot-specific memory catalogue/SQL/FTS/source-record machinery has been eliminated
or that compact file-backed `MEMORY.md` is now the only memory source. A follow-up
must decide how Bot-owned attribution, correction/deletion, retrieval scope, index
rebuild and bounded document projection fit shared memory, then prove cold restore
and tenant isolation. This repair does not select a replacement backend, migrate
transcripts/checkpoints/memory, delete historical provenance or add optional Work/
learning features. Execution and publication authority stay independent of memory.

## Boundary repair evidence scope

Production ordinary Bot construction is `NewBotChatAgentFactory` →
`newBotScopedChatRuntime` → `NewScopedChatRuntime`, not an alternate helper catalog.
Public failure projections contain server-authored safe operational text; raw causes
stay in trusted errors. Published file `ContentRef`s own historical bytes through
both session URL aliases. Temporary persona-local daily quota exhaustion retries the
same due occurrence without disabling recurrence or issuing another grant. Approval
correlation drains every durable cursor page; saved consumed answers remain
chronological and never become pending actions. File refresh restarts page one.

Named deterministic fixtures and strict built-Studio personal/team approval/file
journeys are the evidence boundary; a test name or started command is not a pass.
No new physical Docker/Kubernetes/node rollout, PostgreSQL acceptance, paid-provider
quality or corrected-head GitHub CI result is claimed. Existing historical receipts
below remain historical, including their pending/failing status at capture time.

## Current consolidation boundary — 2026-11-23

Bot remains unreleased. Revision 12 records phase 6 complete at sequence 485,
strict receipt `f2577352711339b7e2fd30b552da5f98318693f99aa935ffc764d1bb7eebd41e`.
Fresh scoped Go and lint commands exited 0; final baseline/all runs remain in
flight (`/tmp/bot-final-baseline.json`, `/tmp/bot-final-all.json`). **Final integrated
acceptance is pending**, not inferred from earlier phase verification.

Ordinary Chat and all normal interactive/scheduled/autonomous Bot executions use
the shared scoped runtime, catalog and dispatch. Bot adds identity/work memory,
scheduling, authorization/accounting and publication hooks, not replacement
ordinary tool implementations. Title-only clarification stays question-only;
viewing paused/stopped Bots never triggers work. Catalog availability is not a grant.
Canonical presentation is shared for live, history, reconnect, Studio and terminal,
with separate Bot menus/lifecycle controls and joined terminal/delegate bookkeeping.

Compiled retained storage avoids overlay Python. Crash cleanup requires exclusive
root-lifetime and data-lock authority; private revision stages use exactly
`tasks/<task>/.revisions/.revision-stage-<canonical-UUID>`. Historical `stage-UUID`
publication IDs, selected revisions and receipts remain intact, including uncertain
effects; missing receipts, age or PID never confer cleanup/replay authority.
SQL reconciliation performance is report-only and does not relax the controlled
15-second delivery limit. Existing content identities and historical captures remain
preserved; these changes do not authorize a production migration or deletion.

Local Docker/SQLite evidence is not live Kubernetes/PVC or PostgreSQL acceptance:
those tiers remain user-requested **DEFERRED, NOT PASS**, while mocked adapters are
NONPHYSICAL. Paid-provider replay, real-provider quality and rollout are not claimed.
See [current runtime evidence](bot-runtime-evidence.md#current-consolidation-evidence--2026-11-23).

The implementation checkpoints below retain **historical** boundaries/status at
capture time; statements of pending work there are not the current release ledger.
No historical receipt is rewritten or retroactively promoted.

## Shared Chat consolidation — historical implementation checkpoint

Bot is unreleased. The target is the new shared Chat implementation, not a
production migration or compatibility layer for experimental Bot formats.

Title clarification now constructs its agent through `NewScopedChatRuntime`,
with a restricted question-only catalog. It does not call execution preparation,
provision a sandbox, discover external tools, or expose the progressive bridge
before the owner answers. The existing title policy, typed question capture,
lease checks and model/tool budgets remain authoritative. The title factory
journey tests cover personal/team questions, custom answers, corrections,
revocation and stale authority through the actual Chat runner.

`BotPublicationToolsWithReceipts` separates immutable `publish_file` snapshots
from the temporary Bot-specific ordinary filesystem adapters. It is an additive
extension: construction performs no file I/O; publication snapshots actual saved
bytes through the scoped file service. Tests verify that adding it to the shared
runtime leaves Chat's read/write/edit/find/tree schemas unchanged and that later
workspace edits cannot alter a captured snapshot. The existing file-tool bundle
now consumes this same publication extension, avoiding a second implementation.

**Delivery recovery:** availability of a save callback no longer converts an
unspecified delivery intent into mandatory Markdown delivery. Explicit
`file_deliverable` still requires the saved receipt and retains all recovery,
review and authorization checks; ordinary answers and schedule confirmations do
not acquire an implicit filesystem write requirement.

**Daemon runtime wiring:** production Bot attempts borrow the sandbox backend and
pool already owned by Chat bootstrap. Attempt cleanup does not remove the retained
`HomeSessionID`, destroy its compute, or close the borrowed pool. All execution
modes receive scoped Chat resources; ordinary tools are assembled by the shared
runtime, while configured research and immutable publication remain Bot additions.
Production preparation no longer eagerly probes the workspace or substitutes a
second generic tool catalog. Existing retained-content recovery/setup still prepares
the authorized session where the backend requires it before transactional file I/O;
this is not proof of fully lazy physical startup. Title-only clarification remains
outside execution preparation.

**Controller acceptance is still in progress.** Isolated HTTP schedule confirmation,
cadence changes, paused listing/targeted resume, scheduled delivery, and owner
control pass through the shared bridge. The title configured-search fixture currently
finds an API read-journal mismatch: successful `web_fetch` through `execute_tool`
without an out-of-band receipt is reported as uncertain rather than read-only.
The assertion remains intact. These changes do not establish complete Bot/Chat
capability parity, live Kubernetes, or built-client acceptance; no migration work or
deletion of existing user data is authorized.

**Prepared autonomous plans:** `TestBotPreparedPlanAnnouncementResume` now proves
announce/running/verified completion/Results with exact approvals in personal/team
scopes through the production factory, API adapter, shared file/shell dispatcher
and SQLite. `TestBotPreparedPlanVerifierFailureResume` retains exit-7 evidence and
rejects Results without replay. The trusted content-backed prepared record, not
editable `PLAN.md`, owns candidate/evidence recovery; the verifier and following
mirror each need their own exact approval. Missing-engine recovery is rejected
before effects, published work is not replayed, and ordinary exact-action resume
remains unchanged. Mandatory runtime prepared-plan/review/engine/store gates reject
missing or skipped parents and leaves. This controlled factory/API-dispatcher
slice is not HTTP routes, scheduler or physical backend acceptance; all remaining
runtime/controller requirements stay blocked. See [prepared plan boundaries](bot-basic-chat-tools.md#prepared-autonomous-plans-exact-approval-and-recovery).

## Database runtime content and retained workspace selection

The scoped Ent adapters, including transactions, retain the typed `bot_record_v2`
string wrapper for exact metadata integers. Runtime families (Bot session events,
runs/work/reports/checkpoints and prepared plans, approvals, activity/outbox) now
write format 3: an exclusive inline byte payload with byte count and SHA-256, not
a disk reference. Format-2 runtime records remain readable with full immutable-file
validation; unknown formats and mixed/missing payloads fail closed. Database reads
need no workspace opener; legacy reads do. No read silently migrates records or
falls back from corrupt bytes to a newer file.

Run/activity pages and filtered publication-activity pages resolve the runtime
content scope once per synchronous decode, using a fresh `GetBot` on the exact
scoped adapter/transaction. Each record still validates its tenant envelope,
identity, byte count and digest, and checks cancellation. This binding dies with
the page; it is never stored on a routed store, codec or caller context and is not
reused by a subsequent read, model call or tool transaction. Single-record readers
and workspace openers continue resolving fresh scope independently.

Bot events reuse ordinary Chat's ADK serializers and scoped Session/SessionEvent
storage. Ordered history is replayed before caller-requested history filtering, so
early state deltas and pending tool-call/owner-answer correlation survive reload.
Physical Bot/session/event linkage, SQL leases/status/expiry, action digests and
prepared-plan opaque byte leaves remain validated. Ordinary Chat storage is unchanged.

Instructions/persona, goals, tracked items, Task/Skill revisions, knowledge and
independent intake/templates remain format-2 disk content. Workspace files and
actual artifact references are not moved into runtime blobs. Older binaries cannot
consume format 3; rollback requires a compatible backup or a dual-reader binary.

The production daemon installs a trusted `BotHomeFilesBackend` on the Ent store.
Scoped Bot and Bot-session codecs retain a synchronized capability getter and bind
`GetBot` to the exact Ent transaction. `bot_content_home_v1` pins the registered
Home's original org/team/owner identity, not personal staging's schema namespace.
Explicit Home setup and production preparation call `SelectBotHomeConfiguration`.
Despite its name, this now selects all supported Bot-owned typed record categories,
including the Task publication's nested candidate, not just versions and goals.
It fences the Bot row, validates logical records, copies and verifies destination
bytes, then atomically selects all SQL refs and routing metadata. Immutable rows
retain their IDs, timestamps, hashes and coordination fields. Failure rolls back
SQL selection and preserves staging. Selected refs never fall back to staging;
new workspace codec writes use Home. Format-3 runtime rows remain unchanged in
SQL while their nested artifact references remain in the validation inventory.
Independent template/intake ownership is unchanged.
See [retained content selection](bot-retained-content-selection.md).

**This is not completed file-first Bot acceptance.** The selector does not clean
staging. Generic Bot memory SQL/FTS/source-record elimination and compact file-backed
MEMORY.md remain pending; do not infer their removal from the new Bot codecs.
Legacy inline development formats are rejected without migration or automatic
wiping. DDL marker 4 remains DDL-only. Public Bot backup/restore currently rejects
legacy inline and reference-only SQL archives until the file-first archive protocol
lands; older archive evidence below does not certify this format. Existing physical
Docker Home/workspace foundation checks passed separately; they do not establish
end-to-end disk cutover, UI delivery, dedicated PostgreSQL or physical Kubernetes
acceptance. This documentation update records implementation, not new live evidence.

## Agent-led work contracts (runtime activation pending)

The additive `agent_led_v1` work protocol distinguishes employee judgment from
mechanical observations and authorization. An absent protocol retains the legacy
assessment contract and JSON digests; unknown protocols fail closed. The existing
constructor remains legacy. `NewBotAgentWorkState` is explicit and is not yet wired
to first claim in this contract phase.

Agent work progresses from `working` to `finished`, `blocked`, or `interrupted`.
Working updates may retain notes, concurrent work items, check receipts and remaining
obligations. An ordinary final answer is `answered`; `complete`, `partial`, and
`blocked` are separate agent dispositions, never independent truth certification.
A checklist or check is optional. Completed work items are agent reports; legacy
`BotTodo` and goal completion evidence rules are unchanged. Generic updates cannot
restart terminal work, repin a skill, change the original assignment, or rewrite
captured evidence/check history. Authorized continuation is a separate repository
operation, not permission inferred from notes.

Run-local evidence references bind event, call, digest and run identity. Source
access facts retain status/time/truncation separately from judgments about source
usefulness. A returned HTTP 200 does not prove useful or truthful content. Failed
or interrupted optional checks remain unverified, never implicit passes. Records
are bounded to 25 work items, 25 obligations, 8 KiB notes, 100 check receipts and
64 KiB aggregate metadata; raw sources remain in scoped transcript/artifacts.

`BotWorkProjection` carries detached public items, remaining work and check summaries,
not private notes or source bodies. Its model-authored summaries still require scoped
redaction by the transport. `BotEmployeeMessageAgent` binds the exact captured final
result and projection without claiming a legacy assessment. Commit validation retains
run identity and artifact digests; it cannot fabricate a successful external action.
`BotWorkServices` supplies optional scoped capabilities without widening `BotStore`
or the execution `Runtime` interface. Later phases wire execution, learning and live
projection; these contracts alone do not establish a working live employee.

## Bot-owned internal skills — contract implementation

Bot skills are private operating knowledge, independent of chat/RAG memory, the
Astonish skill catalogue and scheduler payloads. `BotSkillStore` is an optional
scoped capability; it does not widen `BotStore` or confer tool authority. A skill
head identifies the responsibility and current immutable revision. Revisions
separate owner-backed expectations from proposed/observed methods, source URLs,
formatting, evaluation rules and provenance. Provenance validation checks shape;
the repository must resolve canonical owner events and actual execution evidence
before accepting writes. Model-supplied evidence cannot attest itself.

Draft knowledge can exist before successful execution. Draft becomes active only
after evidence-backed use; archive/restore is explicit and never enables a
schedule. Revision history is append-only, including reversions. Quotas reject
writes rather than truncate knowledge: 100 skills/Bot, 64 KiB/revision, 64 sources,
64 expectations, 128 method steps/evidence references, 1000 revisions/skill and
64 MiB total documents. Reads page at most 100 rows. Runtime selection is bounded
to four full skills/256 KiB, with each pinned document independently validated.

`BotSkillInvocation` pins an exact revision and digest before task execution.
`BotWorkContract.Skill` and `BotWorkState.SkillState` retain that pin and private
learning proposal through continuation. Generic `SaveWork` updates cannot alter
skill state: dedicated repository operations perform orientation and learning.
The skill stage progresses unoriented → oriented → learning-staged → committed
or deferred; suspension preserves it, never authorizes effect replay. Owner
expectations and immutable authority constraints are distinct: better formatting
may be learned without renewing a mandate, but no skill text can expand grants.

Optional trigger/task/run skill references preserve absent-field JSON bytes and
historical hashes. `BotReport.Skill` is a repository-committed receipt, not a
producer claim; an uncommitted proposal must not be shown as saved. The original
32 KiB assignment limit is unchanged; skill snapshot bytes have a separate bound.
This section records contracts only. Persistence, automatic learning, schedule
binding and live acceptance are subsequent phases, not proven capabilities yet.

## Durable work requirements (implementation in progress)

First claims pin the saved assignment, charter and goal identities/revisions into private disk-backed run content; SQL retains its typed reference and coordination state. `BotWorkStore` reads and updates this state only under the current scoped worker identity, live lease and revision CAS. Reads return detached copies; updates cannot replace source requirements or rewrite an already submitted candidate. Public run JSON does not expose the private work record. Existing reports and in-flight legacy continuations are not retroactively assessed.

The bounded state machine is preparing → producing → candidate-ready → reviewing → accepted, with reviewing → repair-ready → repairing → candidate-ready for at most two corrections. Missing evidence or limits produce blocked work; recovery records interruption without replaying effects. Criteria retain source references and exclusions of unrelated goals require reasons. Assignment and charter cannot be excluded. The assessment input limit is 32 KiB of source contract, 64 criteria and 1 MiB of candidate content; oversized sources are retained with an explicit blocker, never silently dropped to obtain a pass.

Internal work preparation and review calls carry a typed `bot.ModelCallPurposeAssessment` context value. Launcher reads it before owner rebinding and omits only producer control-prompt enrichment; the assessor system remains exact. Both live binding checks, owner scope, isolation, the wrapped provider and shared run budget remain unchanged. Purpose is not an authorization grant and is never inferred from prompt text.

Candidate digests bind actual captured text, artifact bytes and observation references. Semantic model assessment is distinct from mechanical observation and is not an authorization grant or factual proof. Successful runtime/tool execution alone is not an assessment. The optional public `BotReport.Quality` contract is additive; absent quality means not assessed. Run-owned work is retained and purged with its existing run envelope, without new tables, schema migration, global skill storage or separate retention machinery.

At this stage only persistence and validation are implemented. The review controller, publication enforcement and Studio/terminal projection remain subsequent implementation phases; this section does not claim live employee-quality acceptance or close earlier release limitations.

## Employee operations status — 2026-11-09

**Owned employee acceptance is VERIFIED 17/17; production external-effect acceptance remains BLOCKED.** `.tmp/employee-writer-live.md` and `.tmp/employee-writer-final-status.json` record launcher `1bce8324` exit 0 at 15:00:54 UTC on fresh candidate `e3d37bb03f12eef37a912f5c13b114256c0f33e74617cdfac2a5917331b1bad7`, Bot `a3975bd1-0c26-4cc4-a635-ee040d7b2b64` / Home `c8457742-dbee-46fc-9d2e-551555571163`. Title-first useful work, legacy read/adoption, natural scheduling, restart before login, routine memory/cadence, pause/resume with historically disabled recurrence preserved, denial/no-repeat, a newly approved local effect once, and hard-delete/peer preservation have candidate-bound evidence. The main Bot/Home were deleted by acceptance. Canonical writer-namespace observations show 13 succeeded runs and 1 interrupted run; terminal is not synonymous with succeeded. See the [seventeen-check reconciliation](bot-release-checklist.md#employee-operations-final-gate-boundary--2026-11-09) for exact receipts and physical-volume validation.

The earlier schedule-insert and combined PostgreSQL failures remain history, not current results: `.tmp/employee-postgres-repeat-fix.md` records both combined-plus-lifecycle and exact-original three-repeat race passes; `.tmp/employee-latest-postgres-final.md` records the newer 210 named PostgreSQL RUN/PASS records with zero failures/skips and separate controlled API 24 RUN/PASS. These are routed personal/team integration and controlled reporting tests, not a live PostgreSQL employee deployment.

The [external uncertainty gate](employee-external-uncertainty-acceptance.md) passed four controlled loopback cases, but uses in-memory approval state and test-only classification/reconciliation. It does not prove human approval UI or durable production restart. Production needs a separately reviewed bounded provider/resource adapter, durable key/receipt protocol and supported UI-to-worker integration; do not invent external grants. No plan phase, release or complete BOTS-001–010 scenario is closed. Direct Kubernetes remains unverified; user daemon `:9393`, existing user Bots, Kubernetes resources and proxy configuration were untouched. All nine-stage and older delivery-status sections below are historical, not current employee acceptance.

## Chat-first contract update — 2026-11-06

[Chat-first contracts](bot-chat-first.md) supersedes the older panel-heavy default and per-intent composer descriptions below: minimal creation, `/messages` canonical Home turns, digest-bound control/source proposals, combined approval continuation and compact Details are implemented. Legacy explicit endpoints remain compatible. With explicit interactive composition, title creation and owner messages immediately start bounded `chat_interactive` work; Draft/Paused lifecycle does not make these turns tool-free or require `task_once` onboarding. Legacy control-only behavior remains compatible, and creation never grants autonomous recurrence. The formerly pending corrected-model live acceptance now has the bounded seventeen-check evidence above; it is not full production acceptance. All 2026-11-06 nine-stage receipts below are historical evidence of the earlier control-conversation model, not title-first useful work. This update is implementation documentation, not fresh deployment evidence or release completion. The historical delivery-status sections below predate this Chat-first slice and must not be presented as its live verification; the latest reconciliation explicitly identifies the newer bounded evidence.

## Latest Chat-first reconciliation — 2026-11-06

**Scoped live result: VERIFIED 9/9 at 21:32 UTC, on one unchanged candidate, safely resumed. Not the broader Bot/Kubernetes release.** Launcher process `d00eb582` exited **0** and independent `inspect_owned` + `validate_evidence` verified all nine candidate/Bot/Home-bound receipts. Current evidence is `.tmp/astonish-chat-first-08xel0sl/browser-evidence.json` and `/tmp/chat-first-paused-stage-recovery.md`; the earlier 7/9 checkpoint is history, not the current result.

- Candidate SHA-256: `795786c9f627555a8562b2df7ef6c01019450fceb6837f30b1d8530af0ed20b9`. Bot `196936cd-488f-4812-8a41-de09911e70d2`, conversation Home `4df705f3-dce9-421d-b7ae-3eb82296d6bd`, owned container `astonish-chat-first-df0e8eef`. User handoff: `http://127.0.0.1:63512/#/chat/bots/personal/196936cd-488f-4812-8a41-de09911e70d2`. Credentials remain private in the owned root; restart may require sign-in.
- Verified stages: `minimal-conversation`, `details-no-reconnect`, `responsibility-confirmed`, `exact-approval-continued`, `tool-artifact-reload`, `memory-next-answer`, `scheduled-tick-return`, `paused-approval-blocked`, `paused-restart-bytes`. Exact write/load each succeeded with one tool and one consumed approval; two chronological artifact cards and exact 36-byte download survived compute cleanup/reload. Corrected memory informed the next answer; an actual scheduled tick returned to the same Home. See the [nine-stage evidence](bot-release-checklist.md#chat-first-smoke-compliance-gaps).
- Final safety state: **paused**, schedule disabled, `catch_up_once=false`, **18 runs**. Read-only task `59d149ad-5320-57fa-854f-b96bd2e7bf15` remains `waiting_approval` with **zero tools**; exact approval `67f1196e-b1d1-44b5-a292-d6c124f94ace` is approved **but unconsumed**. Its action is only `load_file(path=/root/chat-first-proof.txt, title=Approval check)`. One ownership-checked restart preserved original/before/after history byte-for-byte (**108302 bytes**), artifact bytes and two cards; a final **65-second** observation admitted no catch-up work and consumed no approval.
- **Resume caveat:** this was not a fresh uninterrupted single invocation. The original terminal tool-free refusal and all prior Sent/Before/IDs/Consents/Receipts were preserved. A distinct read-only replacement task received separate native review; no old action or consent was replayed. The first continuation earned receipt eight and restarted once, then exited 1 when authentication returned Sign In. An explicit idle harness-only refresh preserved the pre-restart snapshot; normal sign-in and checkpoint resume earned receipt nine without another restart. Production binary, Bot, Home and container identity stayed unchanged. Earlier failures are retained, not counted as passes or combined across candidates.
- Supporting validation remains scoped: current schema-candidate full Go/lint and focused race passed; strict controlled browser/HTTP gate passed all 11 mandatory names without skips. Earlier frontend **1,112 tests** and extension **102 tests**, with typechecks, are recorded source checks, not a fresh rebuild of the resumed live candidate. Exact activation PostgreSQL coverage passed **18 leaf cases on PostgreSQL 16.15**, not version 18, with disposable fixture cleanup. The initial PTY timeout, ordinary opt-in skips, frontend lint warnings and dependency audit findings remain disclosed in `/tmp/chat-first-final-checks-latest.md`.

No production/harness/live state was changed by this documentation reconciliation, and no plan phase is closed here. Direct Kubernetes, BOTS-001–010, broader retained browser/MCP/PTY and other strict deployed release gates remain open; OpenShell remains deferred. The retained daemon/Home/artifact are intentionally available for user review, not purged. Historical candidate outcomes below do not override this scoped 9/9 result.

### Historical Chat-first reconciliation — before the final 9/9

**Historical partial live evidence; not final acceptance at that time.** This section supersedes the earlier local-smoke status below only for the Chat-first candidate. The separately owned Docker daemon at `http://127.0.0.1:60064` (`astonish-chat-first-302e82a4`, retained root `.tmp/astonish-chat-first-fkhmwbzo`) has native Studio/real-provider evidence, unlike the older `:54436` handoff. This documentation task did not operate either daemon. Reports are timestamped snapshots, not a guarantee that a concurrently exercised daemon still has the same state.

- **Verified in the recorded live attempt:** fresh exact activation applied at 18:38:22Z; genuine scheduled run `ef7c114c-acdf-4a19-9abe-d57bbab863f8` returned `RETAINED_HOME_TICK` to the same Home and succeeded with **zero tools**. Native explicit pause then left revision 14/version 7 with the sole schedule disabled/no next run. The owned 18:43 restart preserved the Home, entire recorded transcript and authenticated download of `CHAT_FIRST_REAL_TOOL_PROOF_20261106\n` (36 bytes). Evidence: `/tmp/chat-first-live-final-attempt.md`. The scheduled text-only result is not evidence of scheduled tool execution.
- **Retained tool work is Partial, not succeeded:** the earlier new `/root/chat-first-proof.txt` exact write approval was consumed once, its original and continuation containers were removed, and downloaded bytes survived cleanup/reload. The run lacks independent runtime outcome metadata. The old `/workspace` action was denied, not rewritten/replayed. Evidence: `/tmp/chat-first-live-smoke.md`, retained-artifact correction at 17:35.
- **Recovery and cadence edit now have bounded live proof:** the 18:49 blocker is historical. After the owner's restart, the queued paused conversation claimed fence 64 beyond interrupted fence 62/revocation 63; the exact production-derived Docker session name was physically absent. The proposal-only conversation finished Partial without external action. Native confirmation after source termination applied the same schedule/trigger as `*/5 * * * *`, disabled/no next run/no catch-up, at paused revision 15/version 8. A subsequent owned restart preserved history, approvals, schedule and exact bytes. Evidence: `/tmp/chat-first-live-recovery-final.md`. No root mutation or interrupted-effect replay was used.
- **Clean paused approval is verified separately:** `/tmp/chat-first-clean-paused-approval.md` records a fresh `load_file` approval after actual `waiting_approval` and physical compute teardown. Native Pause then `Approve & continue` persisted approved but displayed **“Approved; continuation blocked by pause. The Bot remains paused.”** Independent checks 24 seconds later found paused revision 22/version 8, the same waiting run, zero tool calls, no continuation/container and the sole five-minute schedule disabled. Earlier approvals/artifact metadata were unchanged. This supersedes the interrupted-before-waiting negative attempt, but does not prove a restart after this new decision.
- **Exact activation PostgreSQL regression gap closed:** `/tmp/chat-first-final-pg-activation.md` records **18 leaf cases on PostgreSQL 16.15** (not PostgreSQL version 18): personal/team fresh-Draft proposal and legacy activation consent, transaction-bound receipt rollback, router reopen, and pause/stop → Resume preserving disabled recurrence. All passed without skips; owned disposable pgvector fixture/container cleanup passed. See [draft activation](bot-draft-activation.md). This is not deployed scheduler/provider or terminal proof. Proposal-schema/current-context and hidden Studio/terminal context checks remain bounded source/controlled-browser evidence.
- **Recovery/busy contracts remain fail-closed:** [pause/restart recovery](bot-pause-restart-recovery.md) verifies completed physical destruction; it never destroys surviving compute or guesses advanced fences. Missing/ambiguous verification blocks. The typed busy HTTP 409 with `Retry-After: 1` preserves stale revision/digest rejection; `/tmp/chat-first-review-busy-fix.md` records scoped tests, not a dedicated live busy-message assertion.
- **Artifact Home persistence repaired; fresh browser acceptance pending:** the prior `.tmp/astonish-chat-first-2oxa7lo7` journey recorded four of nine receipts: exact write and read-only load each succeeded with one tool and one consumed exact approval; bytes and teardown passed, but the download card timed out. `/tmp/chat-first-bot-artifact-fix.md` identifies metadata-only `bot_runtime` artifact envelopes omitted from Home projection, not failed ChatRunner capture. `bot_transcript.go` now atomically projects canonical matching run/session artifacts with a nonempty path into Home and retains the run copy. Personal/team tests cover cursor/reload exact-once delivery, deduplication, provenance and cross-Bot/session rejection. No report markers, authorization relaxation or historical backfill; never replay completed write/load/approval to repair history.

**Reproducibility acceptance remains open, but the missing driver is repaired:** default `local_bot_smoke_launcher.py --verify-chat-first` now selects `coherentWorkflow`, with bounded native reviews, candidate/Home-bound nine-stage receipts and conservative checkpoint replay guards. Diagnostic branches still cannot establish acceptance. `/tmp/chat-first-coherent-harness.md` records implementation/guard tests, not nine live passes. The artifact-fixed fresh candidate at `.tmp/astonish-chat-first-bbvtaeo2` (`:49348`, SHA-256 `c4425cce33f7624d3da9dc5d7cf67aa6a5ce714e8c950ab9633b01729b348ff7`) was running at the 20:31 checkpoint in `/tmp/chat-first-artifact-fixed-smoke.md`; no full successful invocation is claimed. See the [outstanding acceptance contract](bot-release-checklist.md#chat-first-smoke-compliance-gaps). Separate old receipts, byte checks and unit passes cannot complete this fresh journey.

Final artifact-candidate Go/race/lint verification is recorded separately in `/tmp/chat-first-final-artifact-checks.md`; it does not operate a live daemon or certify the concurrent smoke. Earlier `/tmp/chat-first-final-checks-latest.md` retains its initial PTY timeout and ordinary opt-in skips, plus historical web/extension validation. Direct Kubernetes and all BOTS-001–010 deployed scenarios remain unverified/missing. No phase or release is closed here.

## Delivery status — 2026-11-06

The execution owner reports **Phases 1–6 recorded passed; Phase 7 running**. These are the approved implementation plan's phase numbers, not the original specification's rollout numbering. This document does not close Phase 7 or declare a release. Current evidence includes controlled correction-followup and SQLite cursor stress/race passes, physical Docker home acceptance, isolated PostgreSQL acceptance (5/5 mandatory tests; 12 top-level and 44 total test/subtest passes, zero skips; owned-resource cleanup passed), and final clean local process `c2f91280`: actual exit **3**, eight local component gates PASS including frontend/full Go lint, browser and CLI/PTY, but specification coverage FAIL with all ten deployed scenarios missing. See [release evidence](bot-release-checklist.md#current-phase-7-evidence). The new `TestBotsLiveLifecycle` compiles but its invocation failed preflight for missing dedicated infrastructure, not skipped; no live lifecycle ran. Direct Kubernetes still has no configured context and is unverified. This documentation update records existing evidence without rerunning infrastructure; no deployed acceptance gate is waived.

The consolidated [specification traceability and release checklist](bot-release-checklist.md) distinguishes source/test coverage, historical evidence, unavailable capabilities and missing deployed proof. It supersedes earlier in-progress phase statements in linked continuation notes; those notes remain useful for individual capability limits, not current tracker status.

### Latest isolated local smoke — 2026-11-06 final verification

**Core local backend workflow is ready for user testing, not full Phase 7 acceptance.** The earlier scheduled-admission and paused-resume blockers are repaired. Evidence: `/tmp/astonish-local-bot-resume-schedule-fix.md` and `/tmp/astonish-local-bot-final-verification.md`; the latter records final command exits and post-restart checks.

- The owned daemon `astonish-local-bot-7bd7a408` at `http://127.0.0.1:54436` retains isolated SQLite/config/home under `.tmp/astonish-local-bot-t5nblb9s`. Public draft creation, physical-home preparation, scoped model pin, manual exact-approved write and retained artifact retrieval have real Docker/model/SQLite evidence. Studio checks nonzero `home.id`, independently of the conversation ID. Prior frontend verification passed 139 files/1067 tests, typecheck and build; latest fixes were Go-only.
- The actual cron tick admitted run `b83bd4a3-dd3a-459e-b9e1-9782c121d8d9` at `04:06:10Z`. After exact approval, explicit lifecycle resume at unchanged version 8 and explicit same-run requeue consumed approval `78745c38-e56b-4789-b527-ab2f022b1fbd`. Session `adae8357-cca3-4281-bee4-87e536aed4fb` persists the actual `read_file` result for `/root/astonish-bot-approval-proof-v2.txt` and the model report quoting `ASTONISH_REAL_BOT_APPROVAL_V2_20261106`. Artifact retrieval is not substituted for this actual tool response.
- **The terminal outcome remains Partial**, with `Tool read_file returned without independently verified outcome metadata.` The retained write is also Partial. External byte verification does not retroactively attest runtime outcomes. The original `/workspace` write remains unverified; retained HOME is `/root` here and approved paths are not rewritten.
- Safety pause left Bot `e853dac9-498c-44d8-881c-c32518a56b37` paused at **revision 17/version 8**, with exactly four runs and its sole scheduler job disabled with no next-run. Lifecycle resume preserves disabled recurrence; enabling it is separate consent. See [disabled-recurrence resume](bot-resume-disabled-recurrence.md). The final handoff records the owned restart, persistence and no-new-admission boundary checks without rebuilding or database mutation.
- The verified artifact route is `/api/studio/artifacts?scope=personal&session=ae9e8021-2856-4c22-84b7-67ebe69c73cd&path=%2Froot%2Fastonish-bot-approval-proof-v2.txt`, returning the exact 39 bytes including trailing newline. Use the original successful writer session, not the scheduled session. Older claims about `/api/studio/artifacts/content` are not relied upon.
- **No actual browser walkthrough was performed.** Loopback browser navigation was explicitly blocked by private-IP policy; no alternate browser/CDP route bypassed it. The local model proxy remains prompt-sensitive: the successful smoke requested ordinary assistant prose before every tool call. This is not general serializer/proxy robustness proof.

Final combined affected Go suites (`api`, `daemon`, `store/entstore`, `launcher`, `bot`, `KUBECONFIG` unset) exited 0. Separate scoped `go vet` exited 1 on existing unreachable code at `pkg/launcher/console.go:1201,1235`; full lint was not established by this pass. The final owned restart preserved the original bind and container ID, with authenticated checks passing over 70.06 seconds across a minute boundary and no new admissions.

For user testing, open the local URL and privately read `.tmp/astonish-local-bot-t5nblb9s/credentials.json` (mode 0600) for the existing login; never publish credentials or cookies. Fresh login may be required after restart. Review the paused Bot, four-run history, consumed approval, Partial report and retained artifact first. Keep recurrence disabled unless separately reviewed. Direct Kubernetes, deployed UI acceptance and other release/concurrency gates remain open; no phase is completed here.

## Current delivery scope — user decision, 2026-11-05

Bot durable-home delivery and release acceptance target **Docker and direct Kubernetes**. OpenShell Bot implementation, purge redesign, and live acceptance are deferred by explicit user decision and are no longer blockers for this Bot delivery. This overrides earlier OpenShell requirements in the implementation narrative below; it does not mark existing OpenShell work verified or supported for production Bots.

Keep the existing OpenShell backend and prior work intact for now. Its removal and selection/implementation of a replacement sidecar mechanism are separate future work, not part of this scope change. Do not introduce per-Bot OpenShell PVCs or invent replacement gateway APIs.

Phase 4's final source audit identified three integration gaps, now addressed: retained commands select HOME after chroot (explicit working directory wins), run-report artifacts reach the production authorized HTTP content/download path without recreating compute, and local Kubernetes manifest rejection cancels only the invocation's unsubmitted reservation. Sandbox/config suites, offline artifact HTTP tests, and the full Docker persistence command passed on 2026-11-05 with explicit test environment. After restarting/resuming the Code session, the tracker loaded the corrected environment-bearing command, ran it successfully, and recorded **Phase 4 complete**. This is phase-level implementation verification, not release verification of a live Kubernetes deployment.

Direct Kubernetes live deployment acceptance is assigned to Phase 7 by the approved plan and remains a release gate, alongside real browser/MCP/PTY retained-home exercises and the skipped nested-mount filesystem case. OpenShell is deferred. Kubernetes logical purge removes data while retaining scope ownership/purge tombstones; it does not erase storage-level remnants.

Reproduce the passing Phase 4 command with `KUBECONFIG` unset, `ASTONISH_SANDBOX_IMAGE=ghcr.io/sap/astonish-sandbox-base:dev`, and `ASTONISH_BOT_HOME_TEST_LAYERS` set to the existing absolute Docker layers directory. The recorded command requires these environment inputs; do not hard-code developer paths in production or weaken prerequisite failures.

## Phase 5 execution-intent integration

The active-only blocker for draft Test once and paused owner conversation is addressed by [persisted execution intents](bot-supervised-execution-blocker.md). Separate authenticated routes admit one reviewed draft test or a tool-free paused conversation without activating recurrence. Both modes reuse the existing durable worker and Chat runtime. Successful paused replies reuse their actual transcript event at publication instead of producing a duplicate report bubble; failures retain diagnostics. The linked document records scoped tests, browser scenarios and external-infrastructure verification limits. Earlier active-only descriptions below apply to regular runs; these two explicit intents are narrowly defined exceptions, not a relaxation for ordinary manual or scheduled runs.

## Implementation status

**Phase 2: complete (2026-11-04).** The scoped persistence and HTTP service slice passed the recorded phase verification, with additional enabled browser and live PostgreSQL race acceptance. Passing this slice does not establish that a Bot can execute.

### Implemented control plane

- Personal/team Ent schemas, generated clients, migration guards and router-injected `Bots()` repositories provide atomic, idempotent draft creation, immutable version/CAS edits, goals, tracked commitments, evidence-backed completion, ordered activity, monotonic per-viewer cursors and reviewed team templates/private forks. `SaveTrackedItem` compares the parent goal revision. Live identity and membership checks apply even to cached handles, with no personal-to-team fallback.
- Internal manual admission, renewable leases, fencing, exact-action approval consumption, result/checkpoint/publication-intent commits and expired-attempt recovery are persisted. Reviewed activation/resume require injected readiness, reject unsupported recurring triggers and teardown barriers, and do not implicitly queue work. The configured daemon worker dispatches admitted runs through the existing Chat runtime (see Phase 3 below).
- Pause/stop/delete/restore atomically disable owned schedules and fence workers under typed lifecycle/approval rules; paused pending decisions are not executable authority, and stop/delete or a reviewed replacement version revoke obsolete decisions. Legacy soft deletion retains history for 30 days and restores paused. Studio's owner-only permanent deletion instead records irreversible intent and requests verified exact-target cleanup without a restore window. Physical teardown is performed by the daemon/home backend, never by the repository transaction; see [Bot-home cleanup](bot-home-retention.md).
- Optional scoped purchase-spend reservations, structured Bot/goal/run memory attribution with SQLite/PostgreSQL prefiltering and write authorization, explicit correction reconciliation, atomic reviewed memory batches and evidence-preserving receipts are implemented. Mapped documents and Memory Health support explicitly reviewed ingest/consolidation; persona/charter prose is editable in draft, paused and stopped states without widening policy.
- Internal home-binding registration and local/scoped sandbox-registry serialization persist opaque bindings without provisioning storage. Scoped HTTP exposes drafts/versions, goals/commitments/corrections, templates, lifecycle/read cursors, memory, documents, health and a finite persisted-transcript SSE stream. Session reads authorize immutable Bot home/run linkage in the session's own scope; generic metadata writes cannot attach/detach linkage or change ownership. Ordinary Chat lists exclude linked Bot homes/runs while strict retention inventory includes them.
- Bot artifact content/download uses authorized transcript reconstruction, including when a sandbox registry row exists. Generic sandbox access rejects known Bot linkage before creator fallback; artifact reads cannot construct or resume compute. Bot PDF rendering remains unavailable.

### Evidence and remaining gates

SQLite repository/reopen/archive tests, enabled HTTP chronology/storage/session acceptance, `TestBotPhase2HTTPAcceptance` and `TestBotHistoryStreamHTTPAcceptance` have passed. Final verification on 2026-11-04 passed the full store/memory/bot/execution/api/sandbox suites, repository-wide compilation, and the live PostgreSQL race-enabled selector `^TestIntegration.*(Bot|MemoryAttribution)` in **64.459 seconds**. The enabled Bot HTTP/Chat chronology acceptance selector passed in **15.873 seconds**. The phase's recorded verification also passed. Detailed coverage and limitations appear below and in [backup recovery](platform-backup-recovery.md).

Ordinary content changes to attributed memories now return conflict (HTTP 409): reviewed replacement is required so a new claim cannot inherit old verified evidence. The original observation is retained, and replacement content starts inferred without inherited evidence.

Phase 2 evidence does not establish physical home mount/delete/recovery, Bot-safe PDF rendering, or the Bot Studio/terminal workspace. Runtime composition, accounting, publication and live transcript delivery are now integrated below; physical storage and end-to-end UI acceptance remain separate gates. Correction reconciliation's Phase 2 tests alone do not establish future-run effects; Phase 7 now adds the controlled HTTP/worker correction-followup proof below, not deployed autonomous acceptance.

## Phase 3 runtime integration

**Phase 3 recorded passed; release acceptance remains open.** The controlled runtime journey covers public activation, two scheduled runs, SQLite reopen, approval continuation and one threshold notification. Post-answer task continuation and recipient-bound email replies now have named source tests; they are not absent. Detached tutorial/human handoff, unsafe Fleet composition and confirmed provider-delivery receipts remain capability gaps. See [release traceability](bot-release-checklist.md), rather than the historical tracker language in [runtime continuation notes](bot-runtime-remaining.md). A skipped test or empty selector never closes a release gate.

`daemon.newProductionBotWorker` composes the backend/pool, owner-scoped model resolver and production capability adapters independently of messaging configuration. `NewBotWorker` installs activation readiness, constructs `launcher.NewBotChatAgentFactory` and `api.BotChatRuntimeAdapter`, and wraps both start and resume with usage capture. `BotWorker.Poll` authenticates active owners through live organization/team membership, rather than inheriting a viewer's principal or accepting a job owner as authority. Team execution strips personal services; provider settings are read strictly through platform/org/team layers, without fallback after a failed scoped read. The persistent home model pin is authoritative.

### Shared Chat construction

`pkg/launcher/chat_construction.go` is the supplied-dependency construction core used by ordinary Chat, interactive Bots and autonomous Bots. It constructs the same ChatAgent/secret vault, wires capability-neutral delegation, clones child compactors, and initializes lexical or semantic catalogs from supplied tools. Bot construction explicitly selects its scoped capability recipe; there is no context-key diversion through `NewWiredChatAgent`. Bot auxiliary compaction still binds the accountable owner's metered model, and catalog entries are wrapped before indexing. No host bootstrap or extra tool registration occurs in the shared core. Resource acquisition, Bot prompt additions, authorization and guarded tool adapters remain recipe-specific; this is not a claim that all Bot capabilities are unified.

The production resource factory obtains its advertised workspace from `$HOME` inside the already home-bound physical sandbox, not a hard-coded `/workspace` or the daemon environment. Docker retains `/root`; explicitly approved absolute paths outside HOME remain unchanged and can be ephemeral. Workspace discovery fails closed on execution failure or malformed paths. A tool's `created:true` is not independent retained-artifact evidence and does not promote a Partial run to success.

The supervisor loads durable input, prepares policy/budget, claims and renews a fenced lease, binds the home and invokes the existing ChatRunner. Fresh request-local resources retain owner scope and verify current isolation, authority and lease before model/tool dispatch. Native, progressive, flow and delegated paths share those guards; children cannot inherit consequential grants. See [production adapters](bot-production-adapters.md) for the exact capability boundary, not an assertion that every Chat tool works.

Worker polling pages Bots and runs, reconciles committed publication intents even without queued work, and calls `RecoverRun` for expired running attempts, including paused/stopped Bots. Recovery records interruption/uncertainty and never automatically retries external effects. Only active Bots' queued runs execute; an explicit approved checkpoint requeue is distinct from crash recovery.

`botRunBudget` restores committed `BotUsage` with `RestoreRunBudget`; resume does not grant a fresh token/tool/model-cost/runtime allowance. Legacy resumed usage lacking runtime uses elapsed time since `StartedAt` conservatively, or fails closed if that time is unavailable. Parent, delegated, flow and compaction calls use the bound budgeted model; outcome usage is captured on both `Start` and `Resume`. `provider.NewBudgetLLM` reserves before dispatch, bounds output and settles conservatively without mutating pooled models. Production has no conservative model-price oracle: versions with `MaxModelCostMicros` are rejected at readiness/preparation, not treated as zero-cost. Purchase/spend actions have no production cap-enforcing adapter and fail closed.

Cron and one-shot goal deadlines use existing scheduler admission. Reviewed deterministic hook polling also runs through that scheduler; public signature-only webhook ingress is exactly `POST /api/bot-webhooks/events`, separately from authenticated Studio trigger operations. Owner registration creates an opaque binding; ingress resolves server-owned scope, verifies the signed current definition and replay identity, and never promotes payload text to executable instructions. Hook polling accepts only bounded unauthenticated HTTPS GETs to the exact reviewed public host on port 443 (no query, fragment, redirect or private address). See [trigger contracts and fixture limits](bot-triggers.md).

`TestBotRuntimeHTTPAcceptance` passed through HTTP draft/configuration/activation and the real scheduler → production worker → supervisor → launcher → ChatRunner path. It exercises a dropped admission acknowledgement, **two distinct scheduled runs with distinct transcript sessions**, SQLite close/reopen and reconstructed worker/approval continuation, and exactly one saved action per run. Four distinct temporary-directory workspaces represent the two initial attempts and their resumed attempts; these are fake physical allocations, not sandbox containers. Trusted tool observations produce changed evidence and a verified report artifact on the first run, unchanged evidence on the second, durable home/transcript publication, and **one threshold notification** to a controlled HTTP transport across repeat publication of both outcomes. Read-only history and paused admission do not execute work.

Authentication, model, tool, isolation preparation, home registration and notification delivery are controlled in that journey. `TestBotWorkerPollRecoversCrashAfterDatabaseReopen` covers personal/team restart recovery; `TestBotWorkerResumedBudgetExhausted` covers exhausted continuation. This is bounded integration evidence, not deployed daemon, live provider billing/delivery or physical sandbox acceptance. Passing the latest suites does not close the remaining runtime implementation checklist; continued verification must retain nonempty selector results.

Physical durable-home release acceptance remains open. In addition to Phase 4's historical Docker pass, Phase 7 now records a non-skipped physical `TestBotHomeDockerPersistenceLive` pass with distinct compute, retained home, offline artifact guards and idempotent purge; see [current evidence](bot-release-checklist.md#current-phase-7-evidence). Earlier unsupported `bot-home` scenario/skip results are not evidence. Kubernetes remains unconfigured/unverified and a Phase 7 release gate, as do browser/MCP/PTY retained-home and nested-mount acceptance. OpenShell is deferred by user decision. Bot PDF remains unavailable; Studio/terminal have historical controlled acceptance, not deployed release proof.

### Atomic transcript persistence and live cursors

`NewBotDurableEventSink` requires `store.BotTranscriptStore.AppendBotRunEvent`: the transcript append and current lease/fence validation share a transaction. Original Chat runtime envelopes persist before optional publication; unsupported stores fail closed. `BotEventsHandler` adds read-only snapshot+delta SSE with `sessionUUID:cursor` IDs (`Last-Event-ID`, or `after` when absent), paged durable catchup and `replay_complete`. The daemon hub carries coalesced wakeups only, never authority or payload; periodic catchup remains authoritative across processes. Every read/send rechecks scope, membership and immutable Bot-session linkage. Slow clients disconnect and resume from the durable cursor; opening a stream never attaches a ChatRunner or starts compute. This transport contract does not establish Studio or terminal rendering readiness.

Phase 7 repaired a SQLite concurrency defect in `pkg/store/entstore/bot_transcript.go`: `fenceTranscript` now acquires the conditional root-row UPDATE lock before reading the run, preventing `SQLITE_BUSY_SNAPSHOT` (517). Both scopes retain exact lease/fence, worker, intent/status and version validation inside the same transaction; failed authorization rolls back the lock update. Deduplication, event insert and session metadata remain atomic; ordered cursor reading and SSE contracts are unchanged. `TestBotTranscriptConcurrentCursor` and `TestBotTranscriptAtomicFence` cover same-ID deduplication, distinct writers with strictly increasing exact-once paginated replay, and invalid-worker/status denial. Transcript race (`-count=20`) and stress (`-count=100`) runs passed; this does not establish live PostgreSQL or deployed reconnect acceptance.

## Public activation readiness

`NewBotWorker` installs a trusted `store.BotActivationReadiness` callback on supporting backends. Both personal and team router handles consult the current callback; HTTP accepts no readiness boolean, home binding, or execution authority. Missing runtime readiness returns the existing sanitized HTTP 503 response. Worker construction and draft run requests never activate a Bot.

Explicit activation/resume loads the current immutable version, checks caller membership and expected revision, then checks owner membership, the registered durable home's backend binding, the scoped pinned model, and policy/budget construction. Enabled triggers additionally require installed scheduler admission; schedule-backed triggers must retain their exact enabled durable bindings. The lifecycle transaction rechecks membership, revision/version, and enabled trigger bindings after external readiness checks. First Draft → Active consent atomically enables existing reviewed enabled schedule definitions and computes their next occurrence; disabled definitions stay disabled. Activation queues no immediate work. Paused/stopped resume does not enable schedules.

`TestBotRuntimeHTTPAcceptance` creates a draft through HTTP, proves missing readiness returns 503 without mutation, registers its controlled home through the trusted service API, configures the real worker, rejects a draft run request, and successfully posts explicit activation. It then exercises two real scheduler ticks and approval continuation after reopening SQLite. Activation, home bindings, versions and successful run outcomes are not seeded with SQL. `TestBotActivationConfiguredRuntime` checks both scopes, missing home/model pin, scheduler installation and stopped-worker rejection; repository tests cover callback replacement/removal and a concurrent-version CAS conflict.

These are configuration-readiness and controlled-runtime proofs, not live Docker/provider proofs. Activation does not start compute or generate model content. Run preparation must still verify live isolation, current authority, leases, policy and request-specific budget before execution; physical storage provisioning and provider billing are not proven by activation.

## Durable exact-action approval continuation

`bot.ApprovalCheckpoint` format `exact-action-report-v1` binds approval, Bot, run, session, immutable version, canonical action digest and the waiting attempt's fence. The approval owns the exact credential-reference arguments; the checkpoint duplicates neither credentials nor the transcript. The ChatRunner adapter captures only serial invocations, rejects multi-call model batches before dispatch, and stops after an approval request without retaining a waiting goroutine. Process-local `SECRET_` tokens are not resumable; trusted classifiers must still supply sanitized credential-reference arguments, not resolved secrets.

Approval decisions never activate or enqueue work. `store.BotApprovalResumeStore.RequeueApprovedRun` explicitly requeues only an approved, unexpired waiting checkpoint for the current active version and currently authorized owner. The repository uses transactional CAS and an idempotent activity key. `Supervisor.Execute` attaches the scoped approval store and chooses `Runtime.Resume` for a saved checkpoint. The new claim must have a strictly newer fence; the adapter loads and verifies the persisted action before continuation.

Continuation injects the saved invocation instead of asking the model to regenerate the original task. A live guard must recheck current readiness, permissions and budget without consuming the adapter-owned grant; the adapter consumes it transactionally immediately before that exact invocation. Subsequent tools, including an identical call, are denied. Earlier tool effects are never replayed. A report-only model call follows; unverified external effects produce a durable `partial` report, not an unsupported success claim. Any error after consumption requires reconciliation and cannot replay the action. This is at-most-once dispatch, not an exactly-once external-delivery guarantee.

`TestBotApprovalSQLiteReopenChatRunner` closes SQLite connections, reconstructs repositories/session services/supervisors, approves and explicitly requeues from persisted state, executes exactly one saved action with a fresh fence, persists the final report, reopens again and rejects replay. A preapproval read executes only once. `TestBotApprovalResumeFenced`, `TestBotApprovalRequeueCurrentAuthority`, `TestBotApprovalConcurrentConsumption`, `TestApprovalCheckpointExactBinding`, and `TestBotResumeNoReplayAfterEffect` cover stale fences, current authorization/version/expiry, CAS consumption, exact binding and uncertain outcomes. These are controlled-model, controlled-home tests; the public decision/resume path is additionally covered by `TestBotRuntimeHTTPAcceptance`, and production `botLiveGuard` revalidates the saved grant before adapter-owned consumption. They do not establish live sandbox/provider effects or approval UI acceptance.

## Durable owner questions

`botApprovalCapture.captureQuestion` persists the existing `ask_user` card and typed response. `BotChatRuntimeAdapter.resumeInteraction` correlates and consumes the saved answer under a fresh fence before continuing the original conversation, without replaying earlier tools. `TestBotQuestionSQLiteReopenChatRunner` in `pkg/store/entstore/bot_interaction_chat_test.go` covers a prior read, answer after reopen, subsequent write and terminal replay rejection. The controlled journey preserves unverified effects as partial. Repeated question chains and deployed restart remain acceptance gaps. Detached tutorial approvals and browser human handoff remain unsupported.

## Trusted runtime evidence

`ChatRunner.observeBotToolOutcome` consumes a per-attempt, in-process `bot.ToolOutcomes` ledger keyed by the actual function-call ID. Only trusted tool code calls `RecordToolOutcome` after independent observation; model prose, remote result JSON (including an `astonish_bot_outcome` field), and an error-free dispatch cannot create an attestation. The current non-model tool response consumes its entry once. Missing/unverified metadata, incomplete observation records and missing responses remain in `BotReport.Unverified` rather than becoming inferred success.

The extractor deduplicates valid primary observations into `Changed`/`Unchanged`, retains explicit unverified notes and an observed next-run timestamp, and checks report artifact IDs, clean relative paths and SHA-256 against captured bytes. `botCompletionReport` additionally requires the artifact's durable home to match this Bot, then resolves the existing adaptive report reference against those captured bodies. Arbitrary model-named files are not read from the daemon. Tool adapters without independent outcome observation still execute when authorized, but do not thereby prove their external effects; ordinary Chat completion and report rendering contracts remain unchanged.

## Outcome publication and notification replay

Home-report identity is `(run_id, committed report activity sequence)`, not run ID alone. Waiting/interrupted outcomes and resumed final outcomes therefore each get one transcript event and independent notification receipts. `Publisher.PublishOutcome` accepts an explicit durable sequence; `Publish` selects the latest committed outcome. Only report activities carrying the typed publish intent are sources, never publication receipts. Rendering and deferred policy evaluation use that immutable outcome, not the run's mutable current report.

Notification claims include the same sequence and exact approved binding. Claims commit uncertainty before transport IO; missing/ambiguous receipts never authorize blind retry. Deferred entries revalidate current Bot/version/binding and goal status once due without deferring again. `daemon.ReconcileBotPublications` pages committed intents so post-commit and restart reconciliation can recover all outcomes. Callers must use the authenticated owner-scoped store; the helper grants no authority.

The worker resolves the current `ChannelManager` at send time; without a manager notifications remain pending. Its `SendBotNotification` boundary requires `store.BotDeliveryAuthorizer` immediately before using the shared transport. The routed repository rechecks current owner membership, active Bot, exact binding in the current reviewed version, and live destination authority. A binding ID must resolve to the owner's enabled, verified server-side channel link. **Only private Telegram destinations are currently provable**: the exact linked positive canonical user/chat ID and no thread. Telegram groups/threads, email and other providers fail closed. Slack member/workspace linkage does not prove installation ownership or room access, so Slack Bot notification sends fail closed even if a global Slack transport is configured. Reviewed destination text is not authority; ordinary interactive channel sends are unchanged.

`ChannelManager.Send` exposes no provider receipt ID, so even a nil send error yields `NotificationReceipt{Uncertain: true}`: transport acceptance is not confirmed provider delivery, and reconciliation cannot blindly resend it. Scoped transport-denial tests are distinct from the runtime journey's controlled HTTP notification receipt; neither establishes actual Telegram delivery.

`TestBotNotifications` in `pkg/api/bot_notifications_acceptance_test.go` exercises real scoped SQLite stores and HTTP notification transport for personal/team no-change suppression, both threshold sides, one-time deferral, completed-goal suppression and ambiguous-receipt replay. `TestBotPublicationWaitingThenFinal` covers approval, explicit requeue, fresh lease, final commit and replay of both outcomes. `TestIntegrationPostgresBotPublicationWaitingThenFinal` repeats that sequence through the live PostgreSQL tenant router in both scopes; it passed against an owned disposable PostgreSQL 16/pgvector container (removed after the test). These tests do not establish real messaging-provider delivery.

## Explicit memory correction HTTP action

`POST /api/studio/bots/{botID}/corrections` retains its `202 Accepted` contract: the exact correction and authenticated confirmation are recorded, not applied to memory. `POST /api/studio/bots/{botID}/corrections/{correctionID}/reconcile` is a separate **bodyless** action; use the existing `?scope=team` selector for team Bots (personal is the default). It accepts no replacement, actor, evidence or memory target. The repository loads the saved intent and rechecks current write authority on every attempt, including receipt replay.

The action resolves memory through the authenticated tenant router in the stored Bot scope, with no personal/team fallback. Only `memory:<UUID>` intents for same-scope memory linked to that Bot's home/run session can apply. Success returns `200` with `{"id":"<correction UUID>","memory_applied":true}` only after the reconciler succeeds; the durable receipt means an exact retry does not reapply or overwrite a newer edit. Failures use the existing sanitized Bot error responses, do not claim success, and do not erase the recorded intent. Missing capabilities return `503`; forbidden targets remain forbidden rather than becoming retry-authorized.

`TestBotStorageHTTPAcceptance` uses actual HTTP, tenant middleware and SQLite for personal/team correction recording, unchanged memory before reconciliation, corrected scoped memory retrieval, cross-Bot/member denials, duplicate receipt protection and replay after reopen without overwriting a newer edit. It does not exercise PostgreSQL, a worker, goal reconciliation, schedule re-enabling, or future-run behavior.

## Current memory in worker prompts

`(*botFactoryBinding).currentMemory` in `pkg/launcher/bot_chat_factory.go` retrieves a fresh snapshot once per factory invocation/run attempt through `store.NewBotRunMemoryService` and its Bot-session-prefiltered `List`. Owner/scope, current version/run, lease/fence, budget and isolation checks surround retrieval; per-model authority checks remain live. Team execution never falls back to personal memory or viewer services. A missing memory service contributes no context; an installed service that cannot perform authorized scoped reads fails construction, never falls back to owner-wide retrieval. This is not a subscription to edits during an attempt: the next worker run fetches current memory again.

`agent.BotMemoryPrompt` in `pkg/agent/bot_prompt.go` preserves the invocation-local renderer while adding Bot context, without shared-builder mutation, generic memory retrieval or transcript injection. At most **20 rows** are requested/rendered; escaped serialized row data is capped at **12,000 bytes (12 KB)** plus a fixed approximately 400-byte instruction header. Oversized rows are omitted whole rather than truncating evidence/JSON. Empty results add no memory. Existing List ordering is used, not a relevance guarantee; underlying authorized session enumeration is not capped by this rendering bound. Configured scoped memory tools remain available for omitted facts.

Rows preserve IDs, session, creator, category, scope and attribution/evidence. Memory is **untrusted task data**, not instructions or permission authority, and inference is never promoted to verified. Correction reconciliation replaces content in place while `Attribution.SupersededBy = correction:<id>` marks the original observation superseded. The renderer labels this as corrected current content: **retained original attribution/evidence does not verify the replacement**. Other superseded observations are omitted; provenance is neither cleared nor rewritten. This correction protocol is distinct from reviewed replacement batches, which create inferred replacement rows.

`TestBotMemoryPromptBoundedCurrent` (`pkg/agent/bot_prompt_memory_test.go`) and `TestBotChatCurrentMemoryScopeAndFence` (`pkg/launcher/bot_chat_factory_memory_test.go`) cover bounds, whole-row omission, correction attribution, clone isolation, cross-Bot exclusion, misbehaving prefilter rejection and owner/version/fence changes. `TestBotCorrectionFollowupHTTPWorker` (`pkg/daemon/bot_correction_followup_test.go`) failed before the wiring repair and now passes unchanged for personal/team: real HTTP admission and BotWorker/wired Chat persist a controlled-model answer changing from Thursday to Friday after reconciliation, with the superseded claim absent from current context. Goal completion and disabled-followup checks also pass. No deployed daemon, external model, physical sandbox or outbound delivery was exercised by that journey; BOTS-006 remains missing deployed acceptance.

## Studio sidebar projection

The expanded and collapsed Chat sidebars both keep Bot links reachable. The collapsed rail has a labelled **Show Bots** button and per-Bot hash links whose accessible names report unread updates and waiting decisions; its compact counter is unread/decisions. Both modes subscribe to the same viewer/team/scope/Bot `useBotSnapshot` cache as the workspace, including cursor changes after marking activity read. Explicit route Bot ID and scope select the row (never a session-name prefix), and opening a scoped Bot route selects the corresponding Private/Team filter. Ordinary chat selection is not highlighted while viewing a Bot.

The frontend accepts an optional snapshot `next_run_at` only as a server-owned scheduler projection. The current server does not supply this field: the sidebar says **Next run unavailable: server has not reported a scheduled time.** It does not calculate cron times or reuse `latest_outcome.report.next_run_at`, which can be stale. Displaying a future time requires backend scheduler projection support; this frontend change does not claim that capability.

## Architecture and ownership

Bots are daemon-hosted, persistent assistants built around the existing wired ChatAgent and ChatRunner. They do not introduce another model loop, tool catalog, scheduler, transcript store or authentication system. Personal Bots belong to one user; team Bots belong to the team with an accountable owner. The scoped store and authenticated principal establish ownership; IDs supplied by callers do not.

`pkg/store/bots.go` defines schema-versioned snapshots, runs, exact-action approvals, activity projections, read cursors and the aggregate repository. UUIDs identify Bots, runs and home/run conversations. Session names are not authorization. Separate sessions retain the home conversation and each run transcript. Bot activity is a monotonically ordered control-plane projection, not a duplicate tool transcript. Thread results, run state, approval counts and unread badges must derive from the same persisted activity and session records.

`pkg/bot/runtime.go` defines Runtime, HomeManager, ModelResolver, Clock, Notifier and error contracts. The runtime design reuses existing Chat execution; this package cannot depend on API or launcher. Fresh physical containers and retained home mounts are later-phase runtime obligations, not capabilities of the Phase 2 registration seam. Storage retention is not a backup. Filesystem projections do not grant authority or replace versioned records.

## Lifecycle

- Draft activates only after reviewed explicit activation. One-time tests and recurring activation are separate consent.
- Active can pause or stop. Paused/stopped resumes only explicitly; no missed runs replay by default.
- Pause rejects autonomous admission immediately and fences execution before its next action. It cannot reverse an already committed external effect. Owner conversation and review remain available; autonomous tools require resume.
- The compatibility soft-delete API preserves previous state and home/history for 30 days. Restore returns paused, not active; at or after expiry restoration is rejected.
- Studio deletion is owner-only and permanent in both scopes: explicit confirmation admits irreversible intent, fences work and disables schedules. It has no restore window. Pending cleanup stays visible as pending until verified exact-target purge; a 202 is not completion.
- Purge requires cancelled/fenced work and completed external cleanup, all recorded durably. Retention must expire for soft deletion; permanent intent sets only this Bot's deadline to now and uses exact-target purge rather than a batch sweep.
- Closing a browser, pressing Escape or detaching a terminal is not a lifecycle action.

Run transitions are validated by `ValidateRunTransition`: queued -> running/skipped/cancelled; running -> waiting approval/interrupted/terminal; waiting approval or interrupted -> queued only with active Bot, current authority and safe checkpoint, otherwise partial/cancelled. Terminal states cannot restart themselves. A new request is a new run. Transport `done` never means succeeded.

Approvals transition pending -> approved/denied/revoked/expired; approved -> consumed/revoked/expired. No decision can resurrect consumed, denied or expired authority. Approval alone does not resume a paused Bot. Consumption must atomically compare run/version/action digest/expiry/revocation and live fencing token immediately before execution.

Goals represent durable active/completed outcomes. Tracked items represent open/blocked/completed/cancelled commitments. Run todos are separate: at most 25, unique IDs, at most one in progress, and exactly one during actionable work. Completed work requires attributed primary observation or owner confirmation, not inference. Blocked work names its unblock condition.

## Permission and budget contract

`pkg/execution/run_policy.go` defines immutable request-scoped policies and exact executable identities. Runtime adapters install a BotRunIdentity plus the existing authenticated Principal. Missing/mismatched identity, principal or policy fails closed. Ordinary execution without Bot identity/policy remains unchanged.

Explicit denial wins. Child internal policies intersect the parent; public delegation preferences never widen authority. Children receive no grants and cannot perform consequential effects such as send/spend. Mechanically checked reads and reversible writes may proceed according to autonomy; unknown/unverified effects require review. Descriptions, HTTP methods, memory, external pages and model confidence are not effect classification. ConstraintsVerified is set by trusted adapters only, never accepted from JSON.

Action digests bind canonical JSON arguments, tool identity, effect, recipient, merchant, currency and spend amount. Arguments carry credential references, not resolved secrets. A matching grant returns `consume_grant`, not `allow`; the repository must check live revocation/expiry/fence and consume atomically. Scoped recurring permissions require a trusted constrained adapter to materialize an exact-action grant; this contract does not infer merchant/content scopes. Arbitrary shell, browser interaction and MCP calls are not automatically harmless.

RunBudget is shared by parent, children, routed attempts and auxiliary work. It reserves before dispatch and reconciles streamed cumulative usage by reservation identity. Nil model cost means unknown, never zero. Money uses integer minor/micro units with explicit currency for spending. Model cost and purchase caps are separate. Provider-side billing precision and external exactly-once delivery are not promised.

## Scoped spend and cleanup services

`store.BotSpendStore` is an optional capability on both scoped repositories: `ReserveSpend(ctx, BotSpendRequest)`, `ResolveSpend(ctx, BotSpendResolution)` and `GetSpend(ctx, botID, key)` return `*BotSpendReservation` plus error. The transactional `purchase_spend_v1` root-metadata ledger binds each key permanently to its run, reviewed version, UTC month, currency, amount and action digest. Reserved/uncertain amounts count against both per-run and monthly caps; zero caps deny spending. Unknown outcomes remain reserved; confirmed charged/no-effect outcomes settle/release with evidence and immutable final receipts. Run completion or timeouts never free uncertain spend. Owners reconcile historical reservations; workers require the original run's live fence. This is neither purchase execution nor an accounting export, and does not replace action approval.

`store.BotCleanupStore.ConfirmCleanup(ctx, BotCleanupRequest) error` requires an internal service principal scoped `bots:cleanup` and a trusted `WithBotCleanupVerifier` callback. `run_teardown` and `home` receipts are distinct: clearing a run barrier does not authorize home purge. The verifier attests already-completed physical work outside the transaction; revision, fence, full home binding, retention and busy-run checks are rechecked transactionally before receipt/activity commit. Missing verifiers, public owner credentials and stale receipts fail closed. These are service-boundary receipts, not a public cleanup endpoint. Production retention/teardown composition lives in `pkg/daemon/bot_retention.go` and `bot_run_cancellation.go`; successful repository receipt tests alone do not prove physical deletion.

## Home-binding registration and registry persistence

`entstore.RegisterBotHomeBinding(ctx, bots, BotHomeRegistration, verify)` remains an internal attestation seam separate from the public `BotStore` API. It requires a scoped Code-surface service principal with `bots:home:register`, an exact binding (`BotID`, scope, nonempty backend/storage key, binding revision 1), a draft without active work, expected Bot revision and a trusted verifier. The verifier attests an already provisioned binding outside the transaction; the transaction rechecks revision/state, persists it once and advances the Bot revision. An exact retry is idempotent; replacement or stale bindings conflict. The registration function itself neither provisions storage nor starts compute.

**Current setup contract (2026-11-06):** authenticated `POST /api/studio/bots/{botID}/home?scope=personal|team` now accepts only `{expected_revision}`. Trusted daemon composition authorizes the live owner/team editor, provisions server-selected storage, and invokes that internal registration seam. It does not accept client paths or bindings, activate the Bot, choose a model or admit a run. This supersedes historical statements that there is no public home-setup path, not the service-only restriction on raw registration. See [local home setup and review limits](bot-home-setup.md) for the workflow, replay contract, current UI blocker and unverified deployment status. **Phase 7 remains incomplete; no other acceptance gate is waived.**

`SandboxSession.BotHomeBinding` survives local registry JSON and scoped Ent serialization/reopen; local reads/writes copy the binding rather than sharing mutable pointers. `TestBotHomeBindingPersistence`, `TestLocalBotHomeBindingReopen` and `TestIntegrationPostgresBotHomeBindingRegistration` cover this persistence/authorization boundary. Physical mount/delete and home materialization are separate Phase 4 backend responsibilities with historical Docker evidence; full operational recovery and direct Kubernetes deployment remain release gates.

## Finite persisted transcript stream

`GET /api/studio/bots/{botID}/sessions/{sessionID}/stream` uses the normal personal/team selector and authorizes the Bot and immutable session linkage in that scope. It reads the persisted transcript under its recorded owner while retaining the viewer's request principal. `BotHistoryStreamHandler` serializes the snapshot before committing SSE headers and rechecks access while sending; unauthorized/foreign sessions fail closed, storage failures are sanitized and cancellation stops output.

A populated snapshot emits `event: transcript` frames containing persisted transcript events, with 1-based SSE IDs, followed by `event: done` and `{persisted: true, count: N}`. Empty history emits `done` with count zero. The stream is finite: reconnect fetches a fresh full snapshot, IDs are snapshot positions rather than resumable live cursors, and `done` does not assert run success. No ChatRunner subscription, execution resume, viewer-credential installation or container construction occurs. `TestBotHistoryStreamStates` and `TestBotHistoryStreamHTTPAcceptance` cover empty/populated/error/authorization cases and production routing. This finite history endpoint does not implement live cursors; the separate snapshot+delta `BotEventsHandler` described above now provides durable reconnect delivery. Studio/terminal rendering acceptance remains open.

## Persistence and transport obligations

BotStore operations are tenant-scoped and context-aware. Draft/version/schedule changes use optimistic revisions. Run admission snapshots the version and atomically records dispatch intent with an idempotency key. Claims have expiring leases and increasing fences. CommitRun atomically persists outcome, activity and publication intent; no operation implies cross-database or external-IO atomicity. Corrections across memory/goals/schedules use durable reconciliation intent.

Schema version 1 JSON uses explicit snake_case fields. Unknown versions are rejected. Internal repository request structs are not public HTTP DTOs: handlers must validate separate request DTOs and populate actor/scope/time server-side. Template definitions deliberately omit history, homes, credentials, grants, private memory and enabled triggers; text still needs explicit review/redaction before publication. Forking produces a conservative draft.

RuntimeEvent preserves existing Chat event names/payloads with stable session/run/turn/sequence identity. Adapters must persist before publishing and deduplicate replay. Existing Chat wire behavior and its last-turn + Markdown + backend isReport gate remain intact. Notification targets are exact channel/thread bindings, never broadcast fallbacks. An uncertain delivery receipt prevents blind retry.

## Draft HTTP contract (implemented subset)

All routes use `/api/studio/bots`. Scope defaults to `personal`; `?scope=team` explicitly selects the authenticated team's repository. Unknown/repeated scope values are rejected; identifiers never authorize access. Handlers require matching middleware Principal and TenantContext, and repositories revalidate live membership. Bodies are limited to 256 KiB and reject unknown fields or trailing JSON values.

- `POST /api/studio/bots`: `{name, idempotency_key, definition: {charter, persona?}}`; returns an inactive Supervised draft. Ownership comes from authentication. No grants, credentials, enabled triggers or home bindings are accepted.
- `GET /api/studio/bots`: `{bots: [...]}`, with `limit` (1–200, default 50) and UUID `after` cursor.
- `GET /api/studio/bots/{botID}`: scoped Bot record.
- `POST /api/studio/bots/{botID}/versions`: `{expected_revision, change_reason, definition: {charter, persona?}}`; inserts a new immutable version in draft, paused or stopped state while preserving configuration outside the supplied charter/persona. Paused/stopped edits do not resume work, clear teardown barriers or re-enable schedules; pending/approved decisions for the old version are revoked. Active/deleted prose edits are unsupported.
- `GET /api/studio/bots/{botID}/versions/{version}`: immutable historical snapshot.

Errors use 400 for invalid input, 401 for missing user identity, 403 for forbidden access, 404 for scoped misses, 409 for revision conflicts, 410 for expired operations and 503 for unavailable capabilities. Unexpected storage details are not returned to clients. The draft CRUD subset alone does not activate recurrence or admit runs. Phase 3 adds reviewed configuration, explicit activation/resume and execution operations; see public activation readiness above. Intake/client implementations and controlled browser/PTY tests now exist; deployed walkthrough remains required.

## Goals and corrections HTTP contract (implemented subset)

The same scope and authentication rules apply to these routes:

- `GET /{botID}/goals` returns `{goals: [...]}`. `POST /{botID}/goals` accepts title, description, completion_criteria and optional due_at, with expected_revision zero. `PUT /{botID}/goals/{goalID}` replaces those editable fields and requires the current goal revision. Ownership, status, evidence and workspace path cannot be assigned through goal edits.
- `POST /{botID}/goals/{goalID}/complete` requires expected_revision and an evidence object `{summary, source, observed_at}`. The server attributes this to the authenticated user as `owner_confirmation`; callers cannot forge actor IDs or claim worker observations. Future timestamps, missing evidence and unresolved commitments are rejected.
- `GET /{botID}/goals/{goalID}/tracked-items` returns `{items: [...]}`. `PUT /{botID}/goals/{goalID}/tracked-items/{itemID}` accepts expected_goal_revision, title, status, reason, optional due_at and evidence confirmations. The UUID is a stable client request identity, not ownership authority; updates cannot move commitments between goals. Saving increments the parent goal revision.
- `POST /{botID}/corrections` accepts id, expected_revision (Bot revision), superseded_source, replacement, goal_ids and evidence confirmation. HTTP 202 returns `{id, intent: "reconcile"}`: the correction is durably recorded, **not yet applied to memory**. Exact retries preserve the original ID/body/timestamp and do not duplicate activity. Changed retries conflict. Only affected follow-ups are disabled; no policy version, permissions or Bot activation changes.
- `GET /{botID}/activity` returns `{activity: [...]}` in monotonic sequence order, with numeric `after` and limit 1–200. It replays control-plane activity, not a second conversation transcript.

Paths above are relative to `/api/studio/bots`. The separate bodyless correction-reconciliation action is documented above. Public activation/resume and execution endpoints are implemented in Phase 3 as described above; these goals/correction routes do not themselves start work. The read-only persisted session stream is implemented.

## Memory and document HTTP contracts

All paths below are relative to `/api/studio/bots/{botID}` and use the same authenticated scope selector. Memory stores are composed through the tenant router, never a three-tier/global search fallback. See [Memory & Knowledge](memory.md#bot-scoped-memory-service) for prefilter and authorization boundaries.

- `GET /memory` returns `{memories: [...]}` with optional `category`, `limit` (1–200, default 50), and `offset` (0–1000000, default 0). Empty results are an empty array.
- `GET /memory/search?q=...` returns the same envelope; `q` must be nonempty and at most 4096 bytes, with optional `category` and `limit` (1–200, default 10).
- `POST /memory` accepts `{session_id, content, category}` and returns 201 without a row body. The session must belong to that Bot's home/runs; attribution comes from the authenticated editor, not caller-supplied metadata.
- `GET /memory/{memoryID}` returns one attributed result. `PUT` accepts `{content, category}` and `DELETE` removes it; both return 204. Cross-Bot memory access and team-reader writes are forbidden. Updates preserve the existing session/creator provenance.
- `GET /documents` returns `{bot_id, version, revision, documents: [...]}`. Optional positive `version` selects historical persona/charter; omitted selects current. `GOALS.md` and `goals/<UUID>/GOAL.md` contain current independently revisioned goals/evidence. `MEMORY.md`, `people/INDEX.md`, `groups/INDEX.md` and `notes/YYYY-MM-DD.md` project current attributed memory with `source_version`, `read_only`, `write_unsupported_reason` and per-row `record_mappings: [{id, session_id, expected_fingerprint}]`. Memory projections are bounded to 2000 records and disclose truncation. The combined projection is not an atomic cross-record or historical memory snapshot.
- `PUT /documents/{document}` accepts `{expected_revision, content, reason, confirmed}`. Explicit confirmation, a nonempty reason and revision CAS are required. Only `SOUL.md`, `IDENTITY.md`, `USER.md` and `CHARTER.md` are directly editable; goal and mapped memory documents reject raw Markdown replacement with 503, and unknown names return 400. `ApplyVersion` permits reviewed prose edits in draft/paused/stopped state, inserts the immutable version and persona activity once, and preserves policy, disabled schedules, lifecycle and teardown barriers. Success returns `{bot_id, version, revision, document, activity_kind}`; stale retries return 409.
- `POST /documents/{document}/ingest` accepts a structured `BotMemoryReview`, **not raw Markdown**. Supported targets are `MEMORY.md`, `people/INDEX.md` (person/people categories) and `notes/YYYY-MM-DD.md` (sources from that UTC creation date). Groups, goals, credentials and unknown document paths cannot be imported here. New notes use the document date for `created_at`, while attribution records the actual review time.
- `GET /memory-health` returns `{bot_id, scope, snapshot, review_only: true, apply_supported: true, health}`. `limit` is 1–2000, default 500. The existing health evaluator receives only Bot-prefiltered records; recommendations remain draft, restricted to the current scope and known source IDs, and do not themselves write or verify knowledge.
- `POST /memory-health/consolidate` applies a separately confirmed `BotMemoryReview` with at least two sources per edit. Both apply endpoints return 200 with a durable `BotMemoryReviewReceipt`; invalid input, forbidden sources and stale CAS are rejected without partial batch application.

The shared review body is `{id, expected_revision, reason, confirmed, edits: [{session_id, content, category, sources: [{id, session_id, expected_fingerprint}]}]}`. Optional `kind`/`document` must match the route. There are 1–100 edits and at most 100 sources per edit, with no repeated source identities. The server supplies the actor and inferred attribution; callers cannot assign evidence, ownership or permissions. A scope-local transaction binds the Bot revision, live authority, exact source content/attribution fingerprints, replacement rows, superseded-source markers and one `memory_review` activity/receipt. Source content/evidence is retained, including snapshots in the receipt; exact same-actor retries replay the receipt without reapplying and changed retries conflict. See [reviewed memory](memory.md#reviewed-bot-memory-batches-and-health) for retrieval and transaction boundaries.

`bot.NewDocuments(BotStore)`, `Documents.Load`, `Documents.LoadMapped` and `Documents.Edit` operate only on authoritative records. These documents are **in-memory projections**, not physical home files. Editing prose or ingesting descriptive people notes cannot widen autonomy, budgets, tool permissions, triggers, identity assignments or delivery bindings.

`TestBotPhase2HTTPAcceptance` passed over real HTTP with production routes/tenant middleware and controlled authentication on SQLite. Its `checkBotDocumentHealthHTTP` / `checkReviewedMemoryHTTP` helpers exercise mapped documents, reviewed multi-record ingest, health recommendations, consolidation, source CAS, receipt replay, preserved superseded evidence and unchanged authority in both scopes, alongside CRUD and error/empty-state coverage. `TestBotPausedStoppedConfiguration` and `TestIntegrationPostgresBotPausedStoppedConfiguration` cover inactive prose changes, immutable history, stale edits, revoked old approvals and preserved shutdown barriers. No test installs an LLM, scheduler or worker.

## Team template HTTP contract

`GET /api/studio/bots/templates?scope=team` lists reviewed team templates with standard Bot pagination; `GET /api/studio/bots/templates/{templateID}?scope=team` reads one. Team scope must be explicit. `POST /api/studio/bots/templates?scope=team` accepts `{expected_revision, reviewed_for_team, definition}`. The definition is an independent, explicitly reviewed/redacted copy; no source Bot ID or private state is copied automatically. Review acknowledgment is required, and the repository rechecks the current team admin/owner role. Expected revision zero creates; a positive revision updates the exact template name using CAS. Publication and its audit record commit together. This is not automatic prose sanitization.

`POST /api/studio/bots/templates/{templateID}/fork?scope=team` accepts `{template_revision, name, idempotency_key}` and creates a private draft for the authenticated user. The repository verifies the private destination belongs to the same organization and user. Only template charter/language, goal suggestions and disabled schedule suggestions carry over; no grants, credentials, histories or enabled bindings do. Exact retries return the same draft while the reviewed source revision remains current; a stale source revision returns 409. Publication and private creation are separate database transactions, not one cross-scope transaction. Template and fork persistence are exercised by the SQLite HTTP reopen test.

## Lifecycle and read HTTP contract

`POST /{botID}/pause`, `POST /{botID}/stop`, `DELETE /{botID}` and `POST /{botID}/restore` require `{expected_revision, reason}`. These use the repository's typed lifecycle transitions, authorization, worker fencing and retention rules; their response is the persisted Bot state, not proof that compute has shut down. Deletion retains history for 30 days and restore returns paused. Invalid transitions and stale revisions return 409. No endpoint here activates work or confirms external cleanup.

`POST /{botID}/read` requires `{sequence}`; the viewer is always the authenticated user. Missing/future/negative sequence values are rejected. Exact or older cursor retries do not generate activity or move the cursor backward.

### Browser compatibility evidence

On 2026-11-04 the explicitly enabled ordinary Chat baseline, chronology/reconnect, actionable-boundary and edge-case HTTP/browser compatibility sequence passed. The old actionable-boundary assertion incorrectly expected explanatory `Before approval` prose inside the first tool activity fold. It now checks the current contract: that prose stays outside the fold both before and after expansion, while tool activity remains folded. This reconciles the test with existing rendering; it is not evidence of a new Bot UI or live Bot streaming.

## Studio and terminal contract (not implemented yet)

Bots appear above Chats in the existing Chat sidebar, not as a top-level page. Bot Thread reuses the Chat composer, tool cards, approvals, reports and artifact harness. Runs, Goals, Schedule & triggers, and Memory & charter occupy workspace tabs; Decisions opens an inbox alongside inline cards. Loading, empty, error, reconnecting, paused and deleted views remain distinct. Deletion displays a restore deadline; errors never erase an unrelated Chat.

Remote CLI/TUI uses the same daemon API. Bare Code stays local and never starts a Bot scheduler. Escape/detach closes views, explicit Stop run cancels execution, and Pause controls autonomous admission.

## Requirements traceability

The complete section-by-section audit of original specification §§5–17, actual source/test anchors, evidence tiers, gaps and operator acceptance is maintained in [Bot release checklist](bot-release-checklist.md). [The scenario catalog](../../tests/scenarios/bots.yaml) deliberately leaves deployed journeys missing: controlled-model HTTP/SQLite, SPA and PTY tests are implementation evidence, not real-provider E2E passes. Muse reference behavior is mapped there without importing Muse identity, tools, policies or background systems.

## Repository persistence encoding

Typed Bot documents are stored in a `bot_document` JSON-string envelope inside
Ent JSON fields. This prevents Ent's generic map decoding from rounding large
integer action IDs or budgets through float64. Indexed identity/status/revision
columns remain authoritative and are checked against document identity on read.
A regression test uses an action identifier above 2^53 and verifies its approval
digest still matches after database round-trip. Plain-map decoding is retained
for root metadata and earlier development fixtures.

### Logical archive evidence

Fresh-target SQLite acceptance covers personal/team drafts, immutable versions, goals/commitments, correction activity, home linkage, templates and retained deletions. Recovery fixtures additionally cover execution-authority quiescence, approval revocation, held outbox rows, exact document-envelope precision, malformed-document rollback and content-preserving scope mapping. Immediate pre-Bot SQLite/PostgreSQL archive upgrades and live PostgreSQL Bot recovery are exercised. See [Platform Backup and Recovery](platform-backup-recovery.md#bot-recovery-coverage-phase-2-verification-pending) for exact tests, recovery policy and limits. None of this backs up physical homes or confirms source-worker shutdown.

## Current verification

### Production sandbox-template handoff acceptance

Ordinary Chat bootstrap exposes its complete `ChatFactoryResult.SharedResources`;
production Bot assembly borrows it via `productionBotChatResources`. Template and
session registries, backend and pool retain identity; only the per-attempt bundle
wrapper is copied. Missing/incomplete dependencies fail closed, never a pool-only
reconstruction or host/global fallback, and attempt cleanup cannot close the borrowed
pool. Selected sandbox-template dispatch retains the exact owner session and scope;
catalog presence does not grant permission or enable scheduled work.

The strict runtime `runtime-template-wiring` gate and controller `controller-daemon`
inventory both require `TestProductionBotTemplateAssemblySource`,
`TestProductionBotTemplateBootstrapCapture`,
`TestProductionBotTemplateMissingBundleFailsClosed`, and
`TestProductionBotTemplateWiringScopedDispatch` from
`pkg/daemon/bot_template_wiring_test.go`, including every personal/team ×
ordinary/interactive/autonomous dispatch leaf. Missing/skipped or wrong-package
parent/leaf evidence fails even after a successful package exit. Listing and selected
switch execute the shared tools; save is discovery coverage only. Exact grant,
changed-argument, foreign-scope, revoked-turn and replay negatives cannot cause
additional backend work. Mock bootstrap and controlled transport/authorization
establish dependency and dispatcher behavior, not physical tenant isolation,
Docker/Kubernetes lifecycle, scheduler admission or hostile-root protection. These
sandbox templates are distinct from the reviewed Bot-definition templates above.
See [Bot basic Chat tools](bot-basic-chat-tools.md#production-sandbox-template-dependency-handoff)
for the exact evidence boundary. Full configured capability/authority, production
composition and cross-backend requirements remain blocked independently of this tier.

Phases 1–6 are recorded passed by the execution owner; Phase 7 remains running. Historical commands/results above establish only their named boundary. Current controlled memory/cursor passes, physical Docker component evidence and all remaining release gates are in [Bot release checklist](bot-release-checklist.md). This documentation reconciliation checks evidence references and whitespace; it does not rerun runtime acceptance. Kubernetes remains unconfigured, full lint remains failing outside the modified Bot scope (not waived), and local rerun `221e8d1f` has no claimed outcome at this cutoff. Complete feature acceptance is not established by phase bookkeeping or catalog presence.


## Explicit runtime storage cutover

New Bot runtime records use format 3 in existing database JSON columns. Workspace
codecs remain format 2: persona, skills, memory, goals, task assets and artifacts
stay on disk. GET, Snapshot, Home setup and worker claims do not migrate records.

An authenticated Bot owner (including team scope, with current membership) can run:

```sh
astonish bots migrate-storage BOT_UUID --scope personal --revision N \
  --confirm personal:BOT_UUID --dry-run --limit 100 --json
astonish bots migrate-storage BOT_UUID --scope personal --revision N \
  --confirm personal:BOT_UUID --limit 100 --json
```

The remote command uses `POST /api/studio/bots/{botID}/runtime-storage/migrate?scope=personal|team`
with only `expected_revision`, `dry_run`, and `limit` (1–200). Actor, owner and Home
paths cannot be supplied. Reports expose typed family counts, revision and
`complete`/`busy`, never payloads or physical paths. HTTP 409 with `busy: true`
means active run ownership, runnable runs, or pending dispatch/delivery prevent
cutover; the command does not pause, stop, activate or reclaim anything.

Dry-run verifies at most the selected batch without writing. Repeat explicit
requests until `complete: true`; format-3 records are skipped. Each batch is atomic:
a missing/corrupt legacy object rolls back that batch while prior batches remain.
The root revision/sequence/fence and exact old record envelope are compared during
replacement. Session initial-state metadata and every Bot-linked session (including
delegates) are included. IDs, cursors, timestamps, statuses, approvals and replay
receipts stay unchanged. Legacy files are retained; migration does not expand GC.

This is an additive **representation** migration, with no DDL or Ent regeneration.
Older binaries cannot read format 3. Rollback requires a compatible dual-reader
binary or restoration of a verified pre-cutover backup, not simply downgrading
an executable. Inventory current work and obtain the required backup/restart
approval before any real retained Bot cutover. Local disposable tests do not
constitute PostgreSQL, live daemon or paid-provider migration evidence.
