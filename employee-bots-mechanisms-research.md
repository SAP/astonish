# Employee Bots: Grok product model, Hermes mechanisms, Astonish implementation gaps

## Conclusion and correction

**Preserve independent Employees as accountable agents above execution engines.** The goal is not to replace them with ordinary Chat or claim that fewer agent layers imply a better product. This report supersedes the architectural recommendation in `hermes-employee-comparison.md` to avoid parent/worker handoffs for simple work. The relevant question is how to make those handoffs, supervision, evaluation and finalization efficient and reliable.

Grok Bot is the closest documented product reference. Its official PM guide explicitly describes a manager who does not execute coding work, delegates to engineer Bots, and evaluates outputs against the goal. Hermes supplies useful concrete implementation mechanisms: event-driven progress, owned worker controls, durable completion receipts, continuation, notification grouping, classified retries and fencing. Astonish already has many safety primitives, but its private execution feedback and evidence-processing paths undermine efficient Employee ownership.

This investigation used official public Grok pages and read-only source/test inspection in `/Users/I851355/Projects/hermes-agent` and `/Users/I851355/Projects/astonish`. No production code was changed. No tests or controlled latency benchmarks were run. Authored test assertions are evidence of intended contracts, not passing results from this investigation. Numerical savings and the exact historical review failure remain unverified.

## 1. Grok: what an Employee is responsible for

### The manager/executor distinction is explicit

The official [Grok Bot for PMs](https://grok.com/guides/bot/grok-bot-for-pms) guide, dated August 15, 2026, describes:

> “Eng mgr (Emily): does not code. Breaks work down, delegates to IC eng agents, checks the output against the goal.”

It adds:

> “These eng agents use Cloud Agents under the hood, can manage many of them at once, validate and test their outputs, and coordinate work with each other.”

The guide explains why independent agents matter: referenceability, parallelism and scoped memory. It describes expressing higher-order goals to a Bot that decomposes and allocates work, then reviews and integrates outputs. This directly supports retaining Astonish's Employee as a responsible agent, not merely an approval wrapper or a disposable executor.

**Qualification:** this is a documented operating configuration, not proof that every Grok Bot uses exactly this hierarchy or that its internal orchestration matches Astonish.

### Persistent identity and bounded ownership

[Create and manage Bots](https://docs.grok.com/grok-bot/bots) describes a Bot as a durable teammate with a name, a job, its own conversation and developing working context. [How Grok Bot works](https://docs.grok.com/grok-bot/how-grok-bot-works) explains role-specific memory, approval rules and unattended cloud execution. A primary Bot coordinates specialist Bots; recurring work with its own sources and rules gets its own owner.

The product contract is therefore more than answering the current prompt: retain the role, understand its job, perform or commission the work, handle boundaries and return the outcome.

### Asynchronous delegation and intervention

[Message and collaborate](https://docs.grok.com/grok-bot/chat-and-collaboration) documents asynchronous Bot-to-Bot messages: the receiving Bot wakes, handles the request and replies later; handoffs are visible in the conversation. It recommends one owner per stage to prevent duplicate work.

The same documentation allows new instructions during work. Direct user messages take priority and can redirect the turn. “Stop now” stops work but does not undo already completed actions.

These are relevant behavioral targets: independent execution must not make the accountable Employee unreachable, and control must not require waiting for the entire task to finish.

### Check results, remediate, then report

The [accounting-team case study](https://grok.com/news/grok-bot-accounting), dated November 16, 2026, gives concrete ownership examples: verify provisioned entitlements before notifying sales, investigate payment mismatches, correct permitted billing discrepancies and escalate exceptions or refunds requiring approval.

[Files and results](https://docs.grok.com/grok-bot/files-and-results) says the conversation should contain the final result or a clear link to it. For Cloud Agents, the owning Bot copies files referenced in the finished agent's final report and attaches them to its reply.

These examples support evaluation and useful delivery as part of the job. They do **not** prove Grok has a universal compulsory reviewer, a universal semantic progress detector, or a transaction joining network delivery and database status.

### Grok's public limits matter

- Current [initiative documentation](https://docs.grok.com/grok-bot/initiative) describes offering unsolicited work first rather than unrestricted autonomous action.
- Personal Bots share a computer, files and browser sign-ins; different roles/screens are not separate security principals. Astonish must preserve its stronger scoped authority boundaries rather than copy this sharing model.
- Grok's scheduler, retry algorithm, crash recovery, model-call budgets and final-status transaction are not public in these sources.
- No public latency bound or controlled performance comparison was established.

Use Grok as the **responsibility and interaction reference**, not as evidence of an undisclosed implementation.

## 2. Hermes: mechanisms compatible with independent Employees

Hermes paths below are relative to `/Users/I851355/Projects/hermes-agent`.

| Mechanism | Source evidence | Why it matters for Astonish Employees |
|---|---|---|
| Typed progress and lifecycle relay | `agent/subagents/progress.py:98–129,321–369`; `registry.py:212–222` | Maintain worker snapshots without model polling or exposing private text. Wake the Employee only for actionable events. |
| Background handles and completion queue | `agent/subagents/background.py:1–8` | Employee does not have to block its control path for the duration of execution. Completion becomes an admitted decision event. |
| Grouped completion notifications | `agent/subagents/batch.py:429–469` | Independent workers can execute concurrently without forcing a separate Employee synthesis for every small notification. Important failures must not wait behind unrelated slow work. |
| Owned steering and closure race handling | `agent/subagents/registry.py:113–131,166–196,258–283` | Send narrow corrections to a running worker at safe tool boundaries; record accepted but undelivered instructions instead of silently losing them. |
| Retained continuation | `agent/subagents/continuation.py:1–11` | Reuse transcript/workspace and already-paid reasoning rather than restarting the entire task. Hermes disables this in managed worker sessions at `89–98`; Astonish needs its own authorized semantics. |
| Stable admissions and payload digests | `persistence/sqlite/authority/_admission_store.py:65–110,157–193` | Reconnect/retry must identify the same assignment, reject changed payload reuse and fence competing execution generations. |
| Atomic committed result and terminal outcome | `_admission_store.py:226–254`; `gateway/session_bot.py:410–445` | Read completion from a receipt, not the latest transcript text or a visible file. |
| Separate notification delivery claims | `persistence/sqlite/authority/coordination.py:598–656` | Recover a lost notification without rerunning execution. Stale delivery workers cannot acknowledge a newer claim. |
| Classified, bounded retries | `agent/turn_recovery_autorecover.py:44–112`; `gateway/session_bot.py:520–524,560–626` | Distinguish transport failure, failed execution, unknown effects and owner cancellation. Persist retry identities/budgets; do not replay ambiguous mutations. |
| Timeout uncertainty and late-event suppression | `agent/tool_executor.py:1472–1561`; `tests/agent/test_sequential_tool_timeout.py:156–215` | Keep control responsive without pretending the operation stopped or allowing late results to overwrite replacement work. |
| Evaluation gates before accepted final | `agent/turn_final_response.py:405–454` | Complete checks and output transformations before authoritative finalization. Hermes can expose final text before flush, so its implementation is not a universal commit-before-display guarantee. |

### Do not confuse activity with progress

Hermes's watchdog and child monitors primarily detect liveness. The tool waiting loop itself refreshes activity (`agent/tool_executor.py:1506–1514`). A living tool can still be stuck or unproductive. This is a limitation to improve on, not a mechanism to copy uncritically.

Employee intervention should use meaningful milestones, repeated failures, lack of new evidence and remaining budget—not just a heartbeat or a model invocation on every event. Semantic interpretation remains the Employee's responsibility; mechanical monitoring remains the runtime's.

## 3. Astonish: concrete inefficiencies inside the required architecture

Astonish paths below are relative to `/Users/I851355/Projects/astonish`.

### A. Evidence is captured, then fetched again

`botEmployeeBindPrivateEvidence` scans the persisted transcript, validates provenance, serializes/hashes responses and retains complete bodies (`pkg/api/bot_employee_content_capture.go:32–65`). Immediately afterward, `botEmployeeCaptureEvidence` iterates all work evidence and requests bodies again in 16-KiB chunks (`pkg/api/bot_employee_review.go:325–353`).

The evidence lookup can restart at transcript cursor zero and serialize/hash a complete response again for each chunk (`pkg/api/bot_runner_work.go:753–803`). For a large response this is repeated scan and hashing work, not stronger evaluation.

**Conclusion:** reuse validated, digest-bound captured bodies or add exact scoped lookup/bulk hydration. Preserve provenance. This is concrete duplicated work; its elapsed-time impact needs measurement.

### B. New workers rebuild substantial scoped machinery

Workers borrow the existing wrapped provider and scoped dependencies; they do not inherently repeat top-level provider resolution or sandbox preparation (`pkg/launcher/bot_chat_factory.go:697–719`). Same-worker follow-ups reuse cached resources (`pkg/api/bot_runner.go:258–260,290–292`).

However, each new scoped runtime reconstructs redaction/credential hydration, recipe/resource wiring, classifier/catalog processing, tools and memory/guidance reads (`pkg/launcher/bot_shared_runtime.go:64–101,134–168,236–248`). It also constructs ordinary Chat indexes before rebuilding restricted worker indexes (`320–329,355–484`).

**Conclusion:** prepare immutable, owner-scoped runtime inputs once where safe; create fresh independent sessions and mutable state separately. Do not cache authorization decisions or merge independent memories. Construction cost is not yet quantified.

### C. Private execution blocks the Employee control interface

`EmployeeChatService` exposes synchronous `Send` (`pkg/bot/runtime.go:171–175`), and `Send` holds its mutex throughout execution (`pkg/api/bot_runner.go:189–221`). Private worker events are persisted, but its event sink does not provide ongoing conversational feedback to the Employee (`452–476`).

There is already runtime progress control at model boundaries (`pkg/agent/chat_agent_run.go:1034–1058`; `pkg/bot/progress_controller.go:100–112`). Therefore it would be wrong to claim no supervision exists. What is missing is a controllable, private Employee-to-worker lifecycle with useful intermediate feedback.

**Conclusion:** add or evolve owned handles, private progress snapshots, actionable event delivery and safe steering/stop/continuation. Do not replace the Employee with the progress controller or leak private worker streams into the public conversation.

### D. Correction after review is narrower than execution

The Employee can follow up with its existing worker before its answer. But automatic final review does not invoke the original producer (`pkg/api/bot_employee_review.go:375–377`). Supported repair is narrowly limited to text/formatting, one Markdown artifact, or specially bound read-only research (`526–545,625–681`). Other artifacts or runtime blockers can require separately authorized correction.

**Conclusion:** the accountable Employee needs an authorized route to request a targeted correction using the worker's retained context, with explicit effect and lease boundaries. This is not permission to replay the original task indiscriminately.

### E. Assessment cost must serve the assignment

Fresh read-only results already have a fast path; fresh work does not require legacy formal planning. Auxiliary retries are bounded, not infinite. Nevertheless, assessment plus text/Markdown repair can produce up to ten auxiliary generations, and structured validation can fail after a useful file exists.

**Conclusion:** distinguish required result evaluation from redundant evidence retrieval, redundant narrative assessment and schema-repair overhead. Make evaluation proportional and evidence-bound, retaining Employee accountability. Do not remove evaluation just to improve a stopwatch.

### F. Early files and final outcomes must not be confused

Save-first files are intentionally available before work completion. That should stay. The authoritative final answer is different: all assignment evaluation/correction must have ended before its durable final outcome is published.

**Conclusion:** final message and terminal work state need one authoritative commit and ordered projection. Network delivery is retryable separately; a disconnect must never cause execution or evaluation to restart. This is the user's required contract, not an implementation guarantee established from Grok's public pages.

## 4. What the reported delay proves—and does not

The supplied historical run shows 1m44s between screenshot availability and private-worker return, another 48s until review failure, and 3s to terminal settlement. That explains 2m35s of continuing Working after the image appeared.

It does not establish which intervening model/tool calls were unnecessary. The 4m32s from delegation to consent includes an unknown human-wait portion; it is not wholly runtime overhead. The exact review failure needs `[bot-review-validation-v1]` stage/reason diagnostics.

Measure separately: setup, worker creation, model purpose/context size/latency, evidence scans and bytes, tools, consent waits, Employee decision turns, review attempts, final commit and client projection. Count physical provider calls, not just logical iterations.

## 5. Synthesis: the implementation that makes sense

The target remains:

**Independent Employee owns the assignment → commissions independent execution → monitors actionable progress → steers, stops or requests targeted corrections when warranted → inspects and integrates actual results → commits final content and terminal outcome together.**

Runtime mechanisms support this responsibility; they do not replace the Employee's judgment.

1. Keep Employee control available while executors work; use event-driven supervision rather than continuous LLM polling.
2. Keep workers independent and retain their context/workspace; correct narrowly instead of rebuilding the entire assignment.
3. Eliminate duplicate evidence hydration and unnecessary scoped setup without weakening identity or authorization checks.
4. Coalesce routine notifications while delivering important failures promptly; avoid accidental model-turn amplification.
5. Separate execution retry, correction, capacity waiting and delivery retry. Unknown external effects require reconciliation, not blind restart.
6. Evaluate once against the real goal using actual results; additional evaluation must be justified by changed evidence or a failed requirement.
7. Make final delivery authoritative: final content and terminal state share one durable outcome; no further execution/review for that assignment afterward.
8. Establish latency and call budgets with equivalent controlled tasks and explicit human-wait exclusions. No speedup percentage is justified yet.

**Priority:** first verify the actual call/diagnostic trace and remove concrete duplicated evidence work; then introduce the missing Employee-worker control/feedback mechanisms, optimize safe construction reuse, and enforce final-outcome projection. This is a research conclusion, not an approved implementation plan.

## Sources

### Grok primary product sources

- https://grok.com/guides/bot/grok-bot-for-pms
- https://docs.grok.com/grok-bot/bots
- https://docs.grok.com/grok-bot/how-grok-bot-works
- https://docs.grok.com/grok-bot/chat-and-collaboration
- https://docs.grok.com/grok-bot/files-and-results
- https://docs.grok.com/grok-bot/initiative
- https://grok.com/news/grok-bot-accounting

The PM guide, collaboration page and how-it-works page were directly fetched during synthesis; other pages were inspected in delegated research. Public product descriptions are not proof of private implementation or measured reliability.
