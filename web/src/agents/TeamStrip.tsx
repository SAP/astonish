import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'
import { fmtTokens, workingLine } from './format'
import type { AgentRunView } from './types'

export interface TeamStripProps {
  run: Pick<AgentRunView, 'pack' | 'roles' | 'handoffs'>
  /** Opens a role's session in the transcript. */
  onOpenRole?: (roleId: string) => void
}

/** The run's pack roles: status dot, working line or turns/tokens, Open. */
export default function TeamStrip({ run, onOpenRole }: TeamStripProps) {
  return (
    <ul className="divide-y divide-border rounded-lg border border-border px-3" aria-label="Agents" data-testid="process-roles">
      {run.pack.roles.map(r => {
        const st = run.roles[r.id]
        const working = st?.status === 'running' ? workingLine(run.handoffs.find(h => h.role === r.id && h.status === 'running')) : null
        return (
          <li key={r.id} className="flex items-center gap-2 py-1.5" data-testid={`process-role-${r.id}`}>
            <span className={cn('size-1.5 rounded-full', st?.status === 'running' ? 'animate-pulse bg-primary' : st?.status === 'failed' ? 'bg-destructive' : st?.sessionId ? 'bg-[color:var(--success)]' : 'bg-muted-foreground/30')} aria-hidden />
            <span className="min-w-0 flex-1 truncate text-foreground">{r.name}</span>
            <span className="min-w-0 truncate text-[11px] text-muted-foreground" title={working?.title} data-testid={`process-role-status-${r.id}`}>
              {working ? working.text : st?.sessionId ? `${st.turns} turn${st.turns === 1 ? '' : 's'} · ${fmtTokens(st.usage.inputTokens + st.usage.outputTokens)} tok` : 'not involved yet'}
            </span>
            {onOpenRole && st?.sessionId && (
              <Button size="sm" variant="ghost" className="h-6 px-2 text-[11px]" onClick={() => onOpenRole(r.id)} aria-label={`Open ${r.name}`}>Open</Button>
            )}
          </li>
        )
      })}
    </ul>
  )
}
