# Bots Architecture

### Recall availability and observed use

Bot prompt bootstrap excludes failed learned bytes and emits the fixed learned-knowledge-unavailable advisory on non-authority recall failures. Forbidden, cancellation and deadline failures remain fatal; error details never become prompt context. Local Code mode is unaffected.

Successful exact `bot_knowledge_get` and completed paged retrieval invoke an optional trusted callback after the read transaction closes. Scoped root metadata saturates per-head counters and deduplicates run/path/digest; searches, partial pages and bootstrap injection are not retrieval evidence. Private bounded exact run references survive client detach. Rotation retains its conservative entire-active-tree barrier and also rejects recorded runs until terminal teardown is confirmed. These are operational use signals, not evidence of semantic truth, importance or model comprehension.

### Reviewed learned-retention policy

Owner `GET /knowledge-retention` adds a read-only `availability` result (`available`, `empty`, `degraded`, or `unsupported`) and UTC `evaluated_at`. The optional file adapter `ReadCommitted(context.Context, BotID)` must validate the complete committed SQL head set against exact physical snapshot bytes under the root fence, resolving saved Home before that transaction and performing no nested SQL callbacks. Missing adapter capability is explicitly unsupported, never empty. Only successful full validation clears the Studio warning; refresh preserves review drafts and makes no publication, usage or health writes. Storage failures expose only fixed categories (`storage_unavailable`, `inconsistent`, `capacity`), not raw errors or invalid learned content. Forbidden/cancel/deadline failures propagate. This proves operational integrity and availability, not semantic accuracy or that the Bot understood a lesson.

Every accepted owner policy change atomically appends a deterministic, typed `owner_policy_action` committed no-change evidence journal alongside the root metadata CAS. The action identity binds actor, exact entry, reason, action and policy revision; it is separate from paid extraction provenance and never rewrites historical source/decision digests. Root metadata holds only current summaries; bounded retention pages expose `owner_actions` without raw tool evidence. Update and restore requests hydrate the scoped credential redactor before writes; direct owner update callers require that trusted context. A restored identity is automatically pinned only on admission, so later publications respect an explicit unpin.

Owner updates use typed `pin`, `unpin`, `mark_obsolete`, and `review_conflict` operations with exact active identity, expected policy revision, reason and explicit confirmation. `mark_obsolete` attests that a learned `procedures/` Markdown entry is an obsolete **derived note**; it cannot apply to actual versioned skills, preferences or failure/safety notes. Persisted typed reviewed policy retains its actor/reason/revision separately from the latest pin action. Default category protection remains present and is only interpreted by the deterministic planner; pins and decision references still block retirement. Conflict review releases only an explicitly present ambiguity protection, never category protection or pins. Replacement identities discard exact reviewed overrides.

Restore preparation uses a deterministic owner-action journal ID derived from Bot scope, exact review and actor. Pending retries use a root-scoped primary-key lookup rather than walking a bounded first history page. Historical source/decision evidence remains immutable, while fresh owner-action evidence retains original provenance. A newer same-path head must be explicitly reviewed via expected-head CAS and is never silently overwritten.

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

## Startup and resource ownership

The production composition root is `pkg/daemon/run.go`. Studio Chat, rather than optional messaging channels, supplies Bot infrastructure:

1. Construct daemon-owned `SharedChatExecutionResources` independently of provider initialization; its lazy backend, pool and browser wiring live above resettable Chat models/catalogs.
2. Construct Studio with a borrowed catalog, then run Chat prewarming. A provider initialization failure leaves settings available for repair rather than turning the HTTP server into a model-only availability gate.
3. Supply the same borrowed execution bundle through `productionBotChatResources` to Bot composition.
4. In worker-enabled modes, construct `newProductionBotWorker`, attach Home/files and interactive adapters, and install scheduler callbacks.
5. Start the worker and scoped scheduler; serve HTTP. Optional inbound channels initialize separately.

API-only mode does not start a Bot worker. Retained-file access uses the existing Studio backend, with a separately configured offline adapter where supported; absence does not authorize a host-filesystem fallback.

The worker and resettable Studio factories borrow the shared sandbox backend and tool-node pool. Settings Reset closes model/catalog-local resources, not the borrowed pool; idle and active Bot attempts retain the same execution owner. The worker owns its dispatch loops, leases and attempts, not the shared infrastructure or retained Home lifecycle. Stopping an attempt must not destroy retained Home data. Worker shutdown cancels and joins its work; daemon-owned execution resources shut down once, after all borrowers have been cancelled and joined.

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

Interrupted work stays a predecessor until exact teardown confirmation. For version-one controls, that confirmation is the matching immutable executor proof; for version-zero/legacy controls, it is the exact trusted generic cleanup receipt plus the per-run `teardown_confirmed_fence` marker. Missing executor metadata, logical lease fencing, terminal status, alias absence, unknown submission or verifier failure remain unresolved rather than permitting replay or successor admission. Legacy Revoking without identity remains uncertain, not Withdrawn. Started maintenance retries unresolved terminal-run executor cleanup after restart; terminal status alone does not release a writer barrier.

Imported source controls remain RestoredHeld audit history. Trusted restore into a verified fresh destination Home persists source/target admission evidence that releases the source-history barrier only for that exact destination binding. It never adopts, deletes or certifies source-deployment compute; untrusted metadata or a different destination cannot release the barrier. Private controls are versioned and unsupported versions fail closed. Compatible rewrites preserve controls and destination admissions; rollback to readers unable to preserve/validate them is unsupported.

## Assignments and continuation

Assignments persist their input and intent before execution. Work may need clarification, an exact action approval, additional owner authority or a safe progress continuation. These are distinct interaction types:

- A clarification answer supplies information, not an effect grant.
- An action approval binds executable identity, normalized arguments/effect/target digest, version, checkpoint and current attempt.
- Interactive execution requires the original caller ceiling plus live authority; the ceiling alone cannot recreate a caller after restart.
- Autonomous work uses validated run policy and, where applicable, a durable bounded mandate.

`BotTurnAuthorizationRegistry` is process-local, bounded and expiry-checked. It has no authority-restore API. Loss of the live caller context requires fresh authorization rather than substituting the daemon's accountable-owner principal. These caller-context loss rules apply to registry-backed interactive authorization. Production source-bound mandate admission is independent of the process-local registry; continuation still requires the persisted mandate and fresh validation of current authority.

Tool authorization precedes secret resolution, startup and side effects. Classification can describe a verified action but cannot replace its executable or arguments. Delegated execution retains narrowed scope, provenance and current authority rather than daemon-global access.

Effect receipts and checkpoints distinguish completed work from uncertain external effects. Recovery must not blindly replay an uncertain send or mutation. A committed progress checkpoint is not equivalent to completion; a restored tool result is not proof a new action was authorized.

Mandate admission, operator policy and cumulative accounting are rechecked at their respective boundaries. Reservation and reconciliation distinguish admitted capacity from actual usage across continuation. Production retains cumulative token, tool and model-cost accounting without enforcing historical local execution caps or whole-run time ceilings. Durable admission/concurrency limits, external-action spend, current authority, operational call timeouts and configured generation-health policies remain enforced.

Ordinary read-only answers use the agent-led flow. They do not require a separate reviewer, narration tool or file publication merely to produce a final answer. Pinned compatibility protocols may impose additional assessment rules, but those do not grant authority or replace current-run provenance.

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

The current terminal Bot client consumes canonical Chat events with projection metadata, not a legacy transcript-event envelope. The controls for lifecycle, scheduling, model selection, policy and run state are database-backed control state, not ordinary retained files. Studio Details presents those controls alongside eligible files without conflating the two.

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
