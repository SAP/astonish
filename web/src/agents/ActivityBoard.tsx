import { useEffect, useState, type ReactNode } from 'react'
import { AlertCircle, ChevronDown, ChevronRight, RotateCcw } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import ActivityItemRow from './ActivityItemRow'
import {
  AgentItemGroup, AgentRunStatus, groupItems, interruptStates, restartedAttempts, restartedHandoffs,
  type AgentItemView, type AgentRunView,
} from './types'

/** How long after a recovery the "recovered" row stays. */
export const AGENT_RECOVERED_SHOW_MS = 10 * 60 * 1000

export interface ActivityBoardProps {
  /** The run; unset while loading or when there is none. */
  run?: AgentRunView | null
  /** The view is loading (shows a skeleton until a run or error arrives). */
  loading?: boolean
  /** Load error; shown with a Retry button when there is no run. */
  error?: string | null
  onRetry?: () => void
  /** Name of the lead agent ('Orchestrator', 'Employee'). */
  leadLabel?: string
  /** Shown when the run has no items yet. */
  emptyState: ReactNode
  /** Opens an item document (unset while the workspace is stopped). */
  onOpenFile?: (path: string) => void
  /** Rendered after the recovered row and before the board (status bar, team strip). */
  header?: ReactNode
  /** Hide the "Interrupted: reason" line (the host renders its own footer). */
  hideInterrupted?: boolean
  /** Actions next to "Interrupted: reason" (e.g. a Continue button). */
  interruptActions?: ReactNode
  /** Item id → pending approval gate id ("awaiting approval" badge). */
  awaitingApproval?: Record<string, string>
}

function CancelledGroup({ items, run, leadLabel }: { items: AgentItemView[]; run: AgentRunView; leadLabel: string }) {
  const [open, setOpen] = useState(false)
  return (
    <section aria-label="Cancelled" data-testid="process-cancelled">
      <button type="button" onClick={() => setOpen(o => !o)} aria-expanded={open} className="mb-0.5 inline-flex items-center gap-1 text-[10px] font-medium tracking-wide text-muted-foreground uppercase hover:text-foreground">
        {open ? <ChevronDown className="size-3" aria-hidden /> : <ChevronRight className="size-3" aria-hidden />}
        Cancelled ({items.length})
      </button>
      {open && (
        <ol className="divide-y divide-border rounded-lg border border-border px-3">
          {items.map(it => <ActivityItemRow key={it.id} item={it} pack={run.pack} leadLabel={leadLabel} />)}
        </ol>
      )}
    </section>
  )
}

/** Remaining ms of the recovered row's window (0 when it is over). */
function recoveredRemaining(run: AgentRunView | null | undefined, now: number): number {
  if (!run?.recoveredAt) return 0
  const left = new Date(run.recoveredAt).getTime() + AGENT_RECOVERED_SHOW_MS - now
  return left > 0 ? left : 0
}

/**
 * The run's work items grouped by status (In progress, Waiting on you,
 * Blocked, Open, Done, and a collapsed Cancelled group), with the recovered
 * row, restarted/redirected/stopping badges and the interrupted line.
 */
export default function ActivityBoard({
  run, loading, error, onRetry, leadLabel = 'Orchestrator', emptyState, onOpenFile, header, hideInterrupted, interruptActions, awaitingApproval,
}: ActivityBoardProps) {
  const [now, setNow] = useState(() => Date.now())
  const remaining = recoveredRemaining(run, now)
  // Re-render when the recovered row's window ends.
  useEffect(() => {
    if (!remaining) return
    const timer = window.setTimeout(() => setNow(Date.now()), remaining)
    return () => window.clearTimeout(timer)
  }, [remaining])
  // A fresh run (or poll) re-evaluates against the current clock.
  useEffect(() => { setNow(Date.now()) }, [run?.recoveredAt, run?.updatedAt])

  if (!run && error) {
    return (
      <div className="flex h-full flex-col items-center justify-center gap-2 px-6 text-center" role="alert">
        <AlertCircle className="size-5 text-destructive" aria-hidden />
        <p className="text-xs text-destructive">{error}</p>
        {onRetry && <Button size="sm" variant="outline" onClick={onRetry}><RotateCcw className="size-3.5" aria-hidden /> Retry</Button>}
      </div>
    )
  }
  if (!run && loading) {
    return (
      <div className="space-y-2" role="status" aria-label="Loading activity" data-testid="activity-loading">
        <Skeleton className="h-4 w-1/3" />
        <Skeleton className="h-12 w-full" />
        <Skeleton className="h-12 w-full" />
      </div>
    )
  }
  if (!run) return <>{emptyState}</>

  const restarted = restartedAttempts(run)
  const interrupts = interruptStates(run)
  const groups = groupItems(run)
  const n = restartedHandoffs(run)
  return (
    <>
      {remaining > 0 && (
        <p className="rounded-lg bg-muted px-3 py-2 text-muted-foreground" role="status" data-testid="process-recovered">
          Recovered after a server restart{n > 0 ? ` · ${n} handoff${n === 1 ? '' : 's'} restarted` : ''}
        </p>
      )}
      {header}
      {run.items.length === 0 ? emptyState : (
        <div className="space-y-2" data-testid="process-board">
          {groups.map(g => g.group === AgentItemGroup.Cancelled ? (
            <CancelledGroup key={g.group} items={g.items} run={run} leadLabel={leadLabel} />
          ) : (
            <section key={g.group} aria-label={g.label}>
              <h3 className="mb-0.5 text-[10px] font-medium tracking-wide text-muted-foreground uppercase">{g.label} · {g.items.length}</h3>
              <ol className="divide-y divide-border rounded-lg border border-border px-3">
                {g.items.map(it => (
                  <ActivityItemRow key={it.id} item={it} pack={run.pack} leadLabel={leadLabel} restartedAttempt={restarted[it.id]} interrupt={interrupts[it.id]} awaitingApproval={awaitingApproval?.[it.id]} onOpenFile={onOpenFile} />
                ))}
              </ol>
            </section>
          ))}
        </div>
      )}
      {!hideInterrupted && run.status === AgentRunStatus.Interrupted && (
        <div className="flex items-center gap-2">
          <span className="flex-1 text-muted-foreground">
            <span data-testid="process-interrupted">Interrupted: {run.interruptReason || 'the server restarted while agents worked'}</span>
          </span>
          {interruptActions}
        </div>
      )}
    </>
  )
}
