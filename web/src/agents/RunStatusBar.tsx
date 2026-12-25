import type React from 'react'

import type { AgentRunView } from './types'

export interface RunStatusBarProps {
  run: Pick<AgentRunView, 'waitingUser' | 'lastRefusal'>
  /** Name of the lead agent ('Orchestrator', 'Employee'). */
  leadLabel: string
  /** Shown instead of the waiting note (e.g. approval cards). */
  waitingSlot?: React.ReactNode
}

/** The run's waiting-on-you note and its last refused action. */
export default function RunStatusBar({ run, leadLabel, waitingSlot }: RunStatusBarProps) {
  return (
    <>
      {waitingSlot}
      {!waitingSlot && run.waitingUser && (
        <p className="rounded-lg bg-primary/10 px-3 py-2 text-primary" role="status" data-testid="process-waiting-user">Waiting for your reply to the {leadLabel}</p>
      )}
      {run.lastRefusal && (
        <p className="text-[11px] text-muted-foreground" data-testid="process-last-refusal" title={run.lastRefusal.rule}>Last refused: {run.lastRefusal.reason}</p>
      )}
    </>
  )
}
