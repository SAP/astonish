import { Ban, Bot, CheckCircle2, Circle, CircleDot, Code2, ExternalLink, Hourglass, Loader2, OctagonPause } from 'lucide-react'

import { cn } from '@/lib/utils'
import { AgentCodeMode, AgentCodeState, AgentExternalKind, kindLabel, roleName, type AgentItemInterrupt, type AgentItemView, type AgentPackView } from './types'

const ICONS = {
  done: { Icon: CheckCircle2, className: 'text-[color:var(--success)]', label: 'done' },
  active: { Icon: Loader2, className: 'animate-spin text-primary', label: 'in progress' },
  assigned: { Icon: CircleDot, className: 'text-primary', label: 'assigned' },
  waiting_user: { Icon: Hourglass, className: 'text-primary', label: 'waiting on you' },
  open: { Icon: Circle, className: 'text-muted-foreground', label: 'open' },
  blocked: { Icon: OctagonPause, className: 'text-[color:var(--warning,var(--destructive))]', label: 'blocked' },
  cancelled: { Icon: Ban, className: 'text-muted-foreground', label: 'cancelled' },
} as const

export interface ActivityItemRowProps {
  item: AgentItemView
  pack: AgentPackView
  /** Name of the lead agent for "redirected by the …" ('Orchestrator', 'Lead'). */
  leadLabel?: string
  /** Set when a server restart cut off the item's current handoff (its next attempt). */
  restartedAttempt?: number
  /** The lead redirected the item's handoff, or is stopping it. */
  interrupt?: AgentItemInterrupt
  /** The id of the pending approval gate on this item's document, if any. */
  awaitingApproval?: string
  /** Opens a document (only when the workspace runs). */
  onOpenFile?: (path: string) => void
}

const CODE_STATES: Record<AgentCodeState, { label: string; className: string }> = {
  [AgentCodeState.Starting]: { label: 'Starting', className: 'bg-primary/10 text-primary' },
  [AgentCodeState.Working]: { label: 'Working', className: 'bg-primary/10 text-primary animate-pulse' },
  [AgentCodeState.NeedsApproval]: { label: 'Needs your approval', className: 'bg-[color:var(--warning,var(--destructive))]/15 text-[color:var(--warning,var(--destructive))]' },
  [AgentCodeState.Done]: { label: 'Done', className: 'bg-[color:var(--success)]/15 text-[color:var(--success)]' },
  [AgentCodeState.Delivered]: { label: 'Delivered', className: 'bg-[color:var(--success)]/15 text-[color:var(--success)]' },
  [AgentCodeState.Failed]: { label: 'Failed', className: 'bg-destructive/10 text-destructive' },
}

const chip = 'rounded-full px-2 py-0.5 text-[10px] font-medium'

/** Link card of work handled outside the team (another Bot, a Code Cloud run). */
function ExternalCard({ item }: { item: AgentItemView }) {
  const ext = item.external
  if (!ext) return null
  const code = ext.type === AgentExternalKind.Code
  const Icon = code ? Code2 : Bot
  const label = code ? 'Open in Code Cloud' : ext.name || 'Another Bot'
  const href = code
    ? ext.sessionId ? `#/code/s/${encodeURIComponent(ext.sessionId)}` : undefined
    : ext.botId && ext.scope ? `#/bots/${ext.scope}/${encodeURIComponent(ext.botId)}` : undefined
  const state = code && ext.state ? CODE_STATES[ext.state] ?? { label: ext.state, className: 'bg-muted text-foreground' } : undefined
  return (
    <div className="mt-1 flex flex-wrap items-center gap-1.5" data-testid={`process-item-external-${item.id}`} data-external={ext.type}>
      {code && (
        <>
          <span className={cn(chip, 'bg-muted text-foreground')} data-testid={`process-item-external-target-${item.id}`}>
            {ext.projectId ? ext.name || 'Project' : 'New session'}
          </span>
          {ext.mode && (
            <span className={cn(chip, 'bg-muted text-foreground')} data-testid={`process-item-external-mode-${item.id}`}>
              {ext.mode === AgentCodeMode.Factory ? `Factory${ext.process ? ` · ${ext.process}` : ''}` : 'Normal'}
            </span>
          )}
          {state && (
            <span className={cn(chip, state.className)} data-testid={`process-item-external-state-${item.id}`} data-state={ext.state} title={ext.note && !ext.note.startsWith('gates:') ? ext.note : undefined}>
              {state.label}
            </span>
          )}
        </>
      )}
      {href ? (
        <a href={href} className="inline-flex items-center gap-1 rounded-md border border-[color:var(--border-soft)] px-1.5 py-0.5 text-[11px] text-foreground hover:bg-[color:var(--item-hover)]">
          <Icon className="size-3" aria-hidden /> {label}
        </a>
      ) : (
        <span className="inline-flex items-center gap-1 rounded-md border border-[color:var(--border-soft)] px-1.5 py-0.5 text-[11px] text-foreground"><Icon className="size-3" aria-hidden /> {code ? `Code Cloud${ext.name ? ` · ${ext.name}` : ''}` : label}</span>
      )}
      {ext.url && (
        <a href={ext.url} target="_blank" rel="noreferrer" className="inline-flex items-center gap-1 text-[11px] text-primary hover:underline" data-testid={`process-item-external-url-${item.id}`}>
          {ext.url.includes('/pull/') ? 'Pull request' : 'Result'} <ExternalLink className="size-3" aria-hidden />
        </a>
      )}
    </div>
  )
}

/** One work item: id, kind (from the pack), title, owner, parent, docs. */
export default function ActivityItemRow({ item, pack, leadLabel = 'Orchestrator', restartedAttempt, interrupt, awaitingApproval, onOpenFile }: ActivityItemRowProps) {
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
          <span className="rounded bg-muted px-1.5 text-[10px] text-foreground">{kindLabel(pack, item.kind)}</span>
          <span className="min-w-0 text-sm text-foreground">{item.title}</span>
        </div>
        <div className="mt-0.5 flex flex-wrap gap-x-2 text-[11px] text-muted-foreground">
          {!item.external && <span>{roleName(pack, item.owner)}</span>}
          {item.parent && <span>for {item.parent}</span>}
          {item.loops > 0 && <span>sent back {item.loops}×</span>}
          {item.verdict && <span>{item.verdict.replace('_', ' ')}</span>}
          {awaitingApproval && (
            <span className="rounded bg-muted px-1.5 text-foreground" data-testid="process-item-awaiting-approval" title={`Gate ${awaitingApproval}`}>awaiting approval</span>
          )}
          {interrupt?.kind === 'redirected' && (
            <span className="rounded bg-primary/10 px-1.5 text-primary" data-testid="process-item-redirected" title={interrupt.reason}>redirected by the {leadLabel}</span>
          )}
          {interrupt?.kind === 'stopping' && (
            <span className="rounded bg-muted px-1.5 text-foreground" data-testid="process-item-stopping" title={interrupt.reason}>stopping…</span>
          )}
          {restartedAttempt !== undefined && !interrupt && (
            <span className="rounded bg-primary/10 px-1.5 text-primary" data-testid="process-item-restarted">restarted (attempt {restartedAttempt})</span>
          )}
        </div>
        <ExternalCard item={item} />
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
