import type { CodeProcessRun, CodeProcessView } from '@/api/code'
import type { AgentRunView } from '@/agents/types'

/** Name of Code Cloud's lead agent. */
export const CODE_LEAD_LABEL = 'Orchestrator'

/** A Code Cloud process run as the shared agent-team view (same JSON shape). */
export function fromCodeRun(run: CodeProcessRun): AgentRunView {
  return {
    id: run.id,
    pack: run.pack,
    request: run.request,
    status: run.status,
    waitingUser: run.waitingUser,
    items: run.items,
    roles: run.roles,
    handoffs: run.handoffs,
    lastRefusal: run.lastRefusal,
    usage: run.usage,
    error: run.error,
    startedAt: run.startedAt,
    updatedAt: run.updatedAt,
    finishedAt: run.finishedAt,
    recoveredAt: run.recoveredAt,
    recoveries: run.recoveries,
    interruptReason: run.interruptReason,
    works: run.works,
    pendingWorkCleanups: run.pendingWorkCleanups,
    artifactsDir: run.artifactsDir,
  }
}

/** The view's current run as the shared agent-team view (null without a run). */
export function fromCodeProcess(view: CodeProcessView | null | undefined): AgentRunView | null {
  return view?.run ? fromCodeRun(view.run) : null
}
