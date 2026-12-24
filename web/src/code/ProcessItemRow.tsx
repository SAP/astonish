import { Ban, CheckCircle2, Circle, CircleDot, Loader2, OctagonPause } from 'lucide-react'

import { processKindLabel, processRoleName, type CodeProcessItem, type CodeProcessPack } from '@/api/code'
import { cn } from '@/lib/utils'

const ICONS = {
  done: { Icon: CheckCircle2, className: 'text-[color:var(--success)]', label: 'done' },
  active: { Icon: Loader2, className: 'animate-spin text-primary', label: 'in progress' },
  assigned: { Icon: CircleDot, className: 'text-primary', label: 'assigned' },
  open: { Icon: Circle, className: 'text-muted-foreground', label: 'open' },
  blocked: { Icon: OctagonPause, className: 'text-[color:var(--warning,var(--destructive))]', label: 'blocked' },
  cancelled: { Icon: Ban, className: 'text-muted-foreground', label: 'cancelled' },
} as const

export interface ProcessItemRowProps {
  item: CodeProcessItem
  pack: CodeProcessPack
  /** Set when a server restart cut off the item's current handoff (its next attempt). */
  restartedAttempt?: number
  /** The Orchestrator redirected the item's handoff, or is stopping it. */
  interrupt?: { kind: 'redirected' | 'stopping'; reason?: string }
  /** The id of the pending approval gate on this item's document, if any. */
  awaitingApproval?: string
  /** Opens a document in the Files tab (only when the container runs). */
  onOpenFile?: (path: string) => void
}

/** One work item: id, kind (from the pack), title, owner, parent, docs. */
export default function ProcessItemRow({ item, pack, restartedAttempt, interrupt, awaitingApproval, onOpenFile }: ProcessItemRowProps) {
  const icon = ICONS[item.status] ?? ICONS.open
  const cancelled = item.status === 'cancelled'
  return (
    <li
      className={cn('flex gap-2.5 py-2', cancelled && 'opacity-60')}
      data-testid={`process-item-${item.id}`}
      data-status={item.status}
    >
      <icon.Icon className={cn('mt-0.5 size-4 shrink-0', icon.className)} aria-label={icon.label} />
      <div className="min-w-0 flex-1">
        <div className="flex flex-wrap items-baseline gap-x-2">
          <span className="font-mono text-[11px] text-muted-foreground">{item.id}</span>
          <span className="rounded bg-muted px-1.5 text-[10px] text-foreground">{processKindLabel(pack, item.kind)}</span>
          <span className="min-w-0 text-sm text-foreground">{item.title}</span>
        </div>
        <div className="mt-0.5 flex flex-wrap gap-x-2 text-[11px] text-muted-foreground">
          <span>{processRoleName(pack, item.owner)}</span>
          {item.parent && <span>for {item.parent}</span>}
          {item.loops > 0 && <span>sent back {item.loops}×</span>}
          {item.verdict && <span>{item.verdict.replace('_', ' ')}</span>}
          {awaitingApproval && (
            <span className="rounded bg-muted px-1.5 text-foreground" data-testid="process-item-awaiting-approval" title={`Gate ${awaitingApproval}`}>awaiting approval</span>
          )}
          {interrupt?.kind === 'redirected' && (
            <span className="rounded bg-primary/10 px-1.5 text-primary" data-testid="process-item-redirected" title={interrupt.reason}>redirected by the Orchestrator</span>
          )}
          {interrupt?.kind === 'stopping' && (
            <span className="rounded bg-muted px-1.5 text-foreground" data-testid="process-item-stopping" title={interrupt.reason}>stopping…</span>
          )}
          {restartedAttempt !== undefined && !interrupt && (
            <span className="rounded bg-primary/10 px-1.5 text-primary" data-testid="process-item-restarted">restarted (attempt {restartedAttempt})</span>
          )}
        </div>
        {item.answer && <p className="mt-1 text-[11px] text-muted-foreground" data-testid="process-item-answer">{item.answer}</p>}
        {item.docs.length > 0 && (
          <div className="mt-1 flex flex-wrap gap-1">
            {item.docs.map(f => (
              <button
                key={f.path}
                type="button"
                onClick={() => onOpenFile?.(f.path)}
                disabled={!onOpenFile}
                title={f.exists === false ? `${f.path} (not written yet)` : f.path}
                className="inline-flex items-center gap-1 rounded-md border border-[color:var(--border-soft)] px-1.5 py-0.5 font-mono text-[10px] text-foreground hover:bg-[color:var(--item-hover)] disabled:cursor-default disabled:hover:bg-transparent"
              >
                <span
                  className={cn('size-1.5 rounded-full', f.exists ? 'bg-[color:var(--success)]' : 'bg-muted-foreground/40')}
                  aria-label={f.exists ? 'written' : f.exists === false ? 'missing' : 'unknown'}
                />
                {f.path.split('/').pop()}
              </button>
            ))}
          </div>
        )}
      </div>
    </li>
  )
}
