# Hermes vs Astonish: assignment ownership, execution reliability and efficiency

## Scope and evidence

Read-only source comparison of `/Users/I851355/Projects/hermes-agent` and `/Users/I851355/Projects/astonish`. No production implementation was changed, live sessions were manipulated, or benchmarks/tests executed. References to tests describe inspected assertions, not passing results from this investigation. The earlier Bot timestamps are supplied historical evidence, not a freshly captured trace. This report does not establish the exact independent-review error in that run.

Paths prefixed **Hermes** and **Astonish** are relative to those repository roots.

## Executive conclusion

Hermes is a useful reference, **not a perfect implementation of the Employee contract requested here**. It combines one model-driven agent core with persistent gateway machinery, durable execution admissions, child supervision and event-driven continuation. It generally avoids requiring a second semantic coordinator around simple work. It gives a parent concrete controls to inspect, steer, stop and continue children.

Astonish already provides important safeguards Hermes also needs: durable ownership, fenced execution, non-replay of ambiguous effects, retained artifacts and scoped authority. The main weaknesses in the inspected Employee path are an additional parent/worker model handoff, synchronous private-worker execution that prevents concurrent parent interaction through the same service, and conditional post-production review/repair that can outlive an already-visible file. Neither project proves that a model's final response alone satisfies an assignment.

The direction supported by this comparison is **persistent runtime ownership with event-driven supervision, a short execution path for simple assignments, result evaluation before authoritative final delivery, and final publication coupled to terminal state**. This is a recommendation for a subsequent design, not an implemented change or benchmark claim.

## Comparison

| Concern | Hermes | Astonish | Assessment |
|---|---|---|---|
| Persistent responsibility | Gateway, durable admission/routing, cron and background-completion turns | Bot supervisor, durable work/run state and leases | Persistence exists in both; neither needs an always-running reasoning loop to remain responsible. |
| Simple execution | Shared agent directly chooses tools and handles their results | Employee normally delegates to private Chat, then consumes its result | Astonish introduces a parent dispatch and synthesis around the worker loop. |
| Monitoring | Agent watchdog and child progress monitor | Lease, authorization, budget and cancellation supervision | Runtime liveness is distinct from semantic progress in both. |
| Correcting running children | Owned-child list, steer, interrupt and continue controls | Private Send holds its mutex for the entire worker turn | Hermes offers a stronger concrete control interface for active delegation. |
| Tool failure | Error is returned to model; alternative strategy remains model-selected | Completed failures can recover; unresolved effects remain fenced | Preserve ambiguity safeguards; add control/feedback rather than blindly retry. |
| Quality before final | Selected stop gates; generic coding verification off by default | Read-only fast path, otherwise evidence-bound review and bounded repair | Astonish is stricter but can impose avoidable calls/failure points. Hermes's speed is not proof of equivalent quality. |
| Final response | Accepted final text exits the loop; finalization/delivery machinery follows | Artifact readiness precedes overall work assessment/completion | Neither can be copied as a universal atomic final-and-done guarantee. |
| Work after final | Memory/skill review can run detached; other completion events start new turns | Review can still occur after a file becomes visible | Distinguish preliminary file availability from final delivery; requested task work must finish before final commit. |
| Efficiency evidence | Batching, concurrency and bounded recovery mechanisms | Shared engines, read-only bypass, no extra agent-led narration | No controlled head-to-head latency measurement was established. |

## 1. What Hermes actually implements

### Direct agent ownership within a turn

The core prepares a provider request, dispatches tool calls, appends their results, and returns to the model. The next model decision can inspect data, correct it or choose another approach. There is no universal separate reviewer on the ordinary successful path.

- Hermes `agent/conversation_loop.py:1657–1683,1762–1817`
- Hermes `agent/turn_tool_round.py:174–241`
- Hermes `agent/tool_executor.py:1398–1424`

Ordinarily, **R tool rounds require R+1 main-model requests**, before retries and auxiliary work. Multiple independent tools can share a round; causally dependent browser steps still need sequential observation. Hermes does not guarantee every screenshot assignment takes precisely three tool calls.

### Runtime supervision outside the model

The gateway preserves session/routing ownership; background completions can create new admitted turns. This supplies off-turn responsibility without continuously paying for model polling.

- Hermes `gateway/session_bot.py:1–5`
- Hermes `gateway/AGENTS.md:64–75,85–94,135–146`

Child supervision includes concrete controls:

- `list`: owned-child goal, status, elapsed time and transcript.
- `steer`: queues instructions after current tool calls; acceptance racing with completion is recorded.
- `stop`: cooperative interruption propagates to tools/grandchildren; this is not rollback proof.
- `continue`: completed-child reconstruction retains context, model, tools and transcript.

References: Hermes `agent/subagents/registry.py:59–111,133–196,224–313`; `agent/subagents/spawn.py:630–632`.

Async delegation can return a handle and enqueue consolidated completion for a new parent turn. Gateway/schema-pinned joined behavior can override detachment. Independent completions are configurable; consolidation avoids waking the parent for every child.

References: Hermes `agent/subagents/background.py:2–8,36–59`; `agent/subagents/batch.py:432–438,544–553`; `tools/delegate_task_tool.py:230–240`.

### Recovery and limits—not unlimited productive autonomy

- Core liveness defaults: 600 seconds idle, sampled every 15 seconds. Tool-running heartbeats can keep an unproductive operation alive.
- Async child defaults: 450 seconds idle, 1,200 seconds stuck in a tool, 120 seconds grace. These are not appropriate evidence of rapid recovery for a simple browser assignment.
- Provider recovery can add substantial backoff. Automatic transient recovery excludes meaningful already-streamed text and nontransient classes.
- Tool timeouts can abandon daemon workers and report unknown side effects; a timeout does not make replay safe.
- Constructor `max_iterations` defaults to `sys.maxsize`; a time-budget wrap-up instruction is not a hard deadline.

References: Hermes `agent/turn_liveness.py:23–25,123–148`; `agent/subagents/background.py:89–105`; `agent/turn_recovery_autorecover.py:44–112`; `agent/tool_executor.py:1490–1560,1873–1877`; `run_agent.py:243`; `agent/conversation_loop.py:138–169`.

### Verification and finalization

Generic code verification-on-stop is off by default. Enabled verification nudges the model rather than running checks itself, and limits nudges to two. This does not amount to universal semantic acceptance of images, research or other deliverables.

Hermes applies stop gates/output transformations before persisting accepted final text and breaking the loop. That ordering is useful: do not publish an authoritative final and then run a new acceptance gate. However, persistence failure is logged for a later finalizer retry; this is not a universal atomic delivery transaction.

References: Hermes `agent/verification_stop.py:1–3,62–88,169–220`; `agent/turn_stop_gates.py:95–117,161–218`; `agent/turn_final_response.py:414–459`.

Post-final detached memory/skill review also exists. It is maintenance rather than continued semantic ownership of the original deliverable, but it means copying Hermes literally would not satisfy an absolute prohibition on all work after final delivery.

References: Hermes `agent/turn_finalizer.py:623–648,902–928`; `agent/background_review.py:1212–1252`.

## 2. Where Astonish falls short from the requested perspective

### Extra orchestration around ordinary Chat

Fresh Bot work uses `agent_led_v1`, not a universal mandatory formal planning pipeline. Agent-led dispatch skips legacy preparation, and final narration does not require an additional writer call. It would be inaccurate to attribute all delay to compulsory planning.

Nevertheless, an executable request normally needs the Employee to call `employee_chat`, then needs another Employee model turn to consume the worker result and answer. That is extra orchestration relative to a direct Chat/tool loop.

References: Astonish `pkg/store/entstore/bot_transactions.go:796–814`; `pkg/store/bot_runtime.go:548–555`; `pkg/api/bot_runner_work.go:1670–1685`; `pkg/bot/employee_message.go:257–295`; `pkg/launcher/bot_shared_runtime.go:355–484`.

### Active delegation is not a rich controllable child lifecycle

`botEmployeeChatService.Send` holds a mutex throughout private worker execution. The Employee cannot concurrently use another Send on that service to observe/steer its active worker. Existing supervisor cancellation is real, but it is principally authority/budget/lifecycle control rather than a separate semantic monitor choosing corrective actions.

References: Astonish `pkg/api/bot_runner.go:189–221`; `pkg/bot/supervisor.go:252–305,382–403`.

This is the clearest Hermes pattern worth borrowing: expose durable, owned worker state and explicit control operations; keep supervision cheap and runtime-driven; invoke the Employee only when a meaningful event warrants a decision.

### Review costs and failure surface

Eligible fresh, runtime-attested read-only results bypass independent content review. Other candidates can require 1–2 generation calls per assessment. The separate text/Markdown repair route permits two repairs and three assessments: up to ten auxiliary generation calls, excluding worker execution. Other repairs can require a fresh Chat loop. Review uses the owner model, not necessarily an independent model/provider.

References: Astonish `pkg/api/bot_runner_work.go:129,158–168,239–248,307–327,1521–1568,1601–1603`; `pkg/api/bot_employee_review.go:475–525,637–655,684–691`.

The issue is not that evaluation should disappear. It should be proportionate to the assignment and use actual retained evidence before final publication. A rigid independent structured-review protocol is not automatically the best way for the responsible Employee to inspect a simple result.

### Available file versus finished assignment

Save-first correctly makes immutable files available before work finishes. A file card is not a final answer. But that separation can leave the user looking at the deliverable while review is still running, then see partial/blocked if review fails.

References: Astonish `docs/architecture/bots.md:19–35`; `pkg/api/bot_runner_work.go:1534–1568`; `pkg/api/bot_employee_review.go:418–450,528–535`.

Preserve early file availability. Make authoritative final delivery mean that evaluation and corrections have ended and the corresponding terminal work state has committed. Do not equate creating a file with satisfying the task, and do not perform a new task-acceptance pass after final delivery.

## 3. Historical run: what timing establishes

Supplied Bot `91db3d0a-5676-48ac-8818-851a10dd1d7b` timestamps:

| Interval | Elapsed | Interpretation |
|---|---:|---|
| Execution start 04:16:34 → delegation 04:18:58 | 2m24s | Substantial pre-worker delay; cause not isolated by these timestamps. |
| Delegation 04:18:58 → Agree 04:23:30 | 4m32s | Includes time before and during consent wait; cannot attribute the whole interval to runtime overhead. |
| Agree 04:23:30 → screenshot saved 04:24:37 | 1m07s | Post-consent time until saved artifact. |
| Screenshot saved → private Chat return 04:26:21 | 1m44s | Work continued in the worker after availability. |
| Private Chat return → independent review failed 04:27:09 | 48s | Post-worker assessment stage. |
| Review failed → run ended 04:27:12 | 3s | Terminal settlement tail. |
| Screenshot availability → run end | 2m35s | Supports the reported prolonged Working indicator; does not prove UI was stuck. |
| Execution start → run end | 10m38s | Includes consent-related elapsed time; not a fair automation-only benchmark. |
| Agree → run end | 3m42s | Still a significant post-consent duration for this assignment. |

The exact review error requires its private `[bot-review-validation-v1]` diagnostic, not inference from the public blocked message. No exact error was established in this comparison. Browser load, model latency, retries, context size and setup require a per-stage trace before assigning numerical responsibility.

## 4. Recommended design constraints for the next plan

1. **Keep an external persistent runtime responsible for assignments.** It maintains ownership, budgets, worker handles and durable outcomes; it need not continuously reason or poll with an LLM.
2. **Avoid mandatory delegation for simple work where the same scoped execution loop can act directly.** Retain delegation for work that benefits from specialization or parallelism. Decide the exact integration only after tracing all authority boundaries.
3. **Make delegation controllable.** Owned status/progress, bounded steering, cancellation settlement, result inspection and continuation should be explicit operations. Stop requests must not be treated as proof of stopped/undone external effects.
4. **Trigger semantic intervention on meaningful events.** Failed results, lack of productive progress, unexpected outputs or budget boundaries can warrant an Employee decision. Routine heartbeats should not create model calls.
5. **Inspect actual results before final delivery.** Corrections create revisions; evaluation must match the assignment rather than impose the same independent review protocol on every output.
6. **Couple authoritative final answer and terminal work outcome durably.** Commit both in one authoritative transaction/ordered outcome, then project that outcome consistently to live and restored clients. Physical network receipt cannot itself be part of a database transaction; delivery must be retryable without rerunning work.
7. **No further assignment execution or review after authoritative final.** Any maintenance or separately scheduled work must not retain the original assignment's Working state or silently change its outcome.
8. **Measure physical calls and stage times.** Separate queue/setup, parent model, worker model, tools, consent wait, retries, assessment and publication. Compare equivalent tasks/models and exclude human waits. Set acceptance budgets from measurements, not invented speed claims.
9. **Preserve hard safeguards.** Tenant isolation, approval authority, leases, immutable artifacts, late-result fencing and no replay of ambiguous effects remain requirements.

## 5. Evidence limits and next step

This comparison supports a design direction, not claims that Hermes is faster in a controlled run or more reliable overall. Its authored tests cover stalled-child interruption, late-return deduplication, restart replay acknowledgment, grouped completion and final-stream contracts; they were inspected, not run.

Relevant test references: Hermes `tests/tools/test_async_delegation.py:255–327,487–554,950–1003`; `tests/gateway/test_stream_final_contract.py:1–18,63–85`; `tests/agent/test_turn_liveness_watchdog.py:208–338`; Astonish `pkg/api/bot_runner_work_transient_test.go:50–104,179–329`.

Before implementation, the next plan should validate the specific Astonish review diagnostic and stage telemetry, then define the smallest architectural changes meeting the user's responsibility, efficiency and atomic final-completion contract. Hermes should inform those changes, not be treated as a complete replacement specification.
