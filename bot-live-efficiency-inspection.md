# Live Bot efficiency inspection

Bot: `12379fe6-b102-4e20-9734-d03482ddf04f`  
Run: `23ef7859-518e-44cd-8af4-1f42b9dac385`  
Observed: 2026-12-05, approximately 09:55–09:59 EST. Read-only inspection; no production edits, restart, cancellation, or new assignment.

## Conclusion

The reported slowness is real. Live process sampling confirms substantial local work in worker tool-declaration preprocessing and fresh authorization/catalog reconstruction. It is not explained by the measured parent provider response time. The earlier controlled acceptance establishes correctness and removal of selected duplicate work, not acceptable latency for this production configuration.

## Timeline (EST)

| Time | Evidence |
|---|---|
| 09:50:01 | Assignment admitted and dispatched. |
| 09:50:10–14 | Initial parent model call: 3.95 seconds. |
| 09:50:18 | Awaiting owner's visible-area clarification; resources released. |
| 09:51:06–07 | Owner answer approved and assignment resumed. Human waiting is excluded from performance diagnosis. |
| 09:51:07–09:52:21 | About 75 seconds before the resumed parent model request. Recorded overlapping stages include Home-session 22.87 seconds, factory 18.23 seconds, startup 18.93 seconds, and preflight 13.57 seconds; these must not be summed. |
| 09:52:21–28 | Resumed parent model call: 6.31 seconds. UI says it will capture CNN's visible area. |
| 09:52:32–57 | Worker-construction trace: 24.58 seconds. This span lacks run identifiers, so chronological association is not an exact binding. |
| 09:52:28–09:58:26 | Nearly six minutes between parent provider calls; not one six-minute parent model request. |
| 09:58:26–31 | Next bound parent model call: 5.38 seconds. |
| 09:58:46–50 | Following bound parent model call: 3.99 seconds. |
| 09:59:25 | Snapshot still running; activity sequence 34; tool dispatch recorded, not yet settled. |

## Confirmed live stack

macOS process sample of daemon PID 37954 at approximately 09:59:08 shows:

`botEmployeeChatTool.Run → botEmployeeChatService.Send → executeWorkerTurn → runBotEmployeeWorkerTurn → ChatRunner.Run → ADK toolPreprocess → chatRuntimeTool.ProcessRequest → chatRuntimeBinding.bind → botSharedBinding.Bind → botFactoryBinding.checkGuard → botLiveGuard.check / MandateBudget.Check → VerifyBotMandateAuthorization → botMandateRuntime.verify → newProductionBotMandatePolicy → BotChatToolResources / FilterDisabledBotChatToolResources → botChatToolResources → buildChatBaseWithTools`.

The sampled catalog construction includes unrelated slide-tool JSON schema creation. This is runtime evidence of whole-catalog preparation during a CNN task, not merely a source-code hypothesis. Sample: `/tmp/bot-slow-daemon-sample.txt`.

The sampled Employee uses the blocking compatibility `Send` path, not the new asynchronous start/observe/await path. The capability exists but this execution does not demonstrate its use.

## Amplification in source

- `pkg/launcher/chat_construction.go:1702–1711`: each declaration's ProcessRequest binds/checks context.
- `pkg/launcher/bot_shared_runtime.go:579–594`: Bot binding performs fresh checks.
- `pkg/daemon/bot_mandate.go:55,85–88`: production policy builds resources, then disabled-resource filtering builds them again.
- `pkg/launcher/bot_chat_tool_resources.go:26–36`: both helpers call the same complete catalog constructor.
- `pkg/launcher/bot_chat_tool_resources.go:76–120`: constructor builds internal/browser/email/skill/base tools and MCP/A2A metadata.
- `pkg/daemon/bot_production.go:453–466`: isolation guard performs mandate check and budget check; the mandate budget also verifies mandate.
- `pkg/chatruntime/mcp.go:80`: log reports metadata-backed lazy group construction, not MCP process startup or network connection.

Depending on concrete guards, source permits three mandate verifications per binding and two catalog constructions per verification: up to six builds per declaration check. That is a conditional source count, not an exact measured invocation count.

There were 2,409 MCP group-build log entries daemon-wide from 09:50 through approximately 09:59:25. They lack run identity, so not all may be attributed to this Bot. The process sample independently confirms the target-shaped Employee/worker path performing this work.

## Implication

The previous single-final-index optimization does not eliminate repeated resource discovery inside authorization. The next performance fix should separate reusable, correctly version-bound tool metadata from fresh membership, revocation, mandate, lease, disabled-tool, budget and isolation decisions. It must retain the Employee layer and independent workers, and must not cache authorization or remove checks indiscriminately. Measure the production-sized tool catalog before and after, including per-declaration checks and nested isolation checks.

The new control interface also requires investigating why this Employee chose the blocking compatibility tool, rather than assuming tool availability changes actual behavior.

## Limits

The snapshot remained running during inspection. No final result or screenshot capture was certified by this inspection. Parent observations are native-adapter-bound and explicitly not wire-verified. Precise attribution of every construction message, total worker provider latency and exact CPU share need more instrumentation. No stale-binary explanation was assumed. Logs contained no scoped warning/error explaining the delay; routine unknown-home-attachment maintenance messages alone are not a proven cause.
