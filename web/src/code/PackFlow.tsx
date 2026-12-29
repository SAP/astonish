import { ArrowRight, Lock } from 'lucide-react'

import { cn } from '@/lib/utils'
import { flowOf, gateModeOf, type PackDraft } from './packDraft'

export interface PackFlowProps {
  draft: PackDraft
  /** Flags treated as set (conditional work shows only when its flag is on). */
  flags: Set<string>
}

function Arrow() {
  return <ArrowRight className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
}

function Endpoint({ children }: { children: string }) {
  return <span className="shrink-0 rounded-full border border-dashed border-[color:var(--border-soft)] px-2.5 py-1 text-[11px] text-muted-foreground">{children}</span>
}

/** The flow of a pack, derived from its rules and gates: Request → kinds → delivery. */
export default function PackFlow({ draft, flags }: PackFlowProps) {
  const { columns, skipped } = flowOf(draft, flags)
  const roleName = (id?: string) => draft.roles.find(r => r.id === id)?.name ?? (id || 'any role')
  return (
    <div className="flex items-center gap-2 overflow-x-auto py-1" data-testid="pack-flow" aria-label="Process flow">
      <Endpoint>Request</Endpoint>
      {columns.map((col, i) => (
        <div key={i} className="flex shrink-0 items-center gap-2">
          <Arrow />
          <div className="flex flex-col gap-1.5">
            {col.map(id => {
              const kind = draft.kinds.find(k => k.id === id)
              const mode = gateModeOf(draft, id)
              const gated = mode !== 'auto'
              const dim = skipped.has(id)
              return (
                <div
                  key={id}
                  data-testid={`pack-flow-${id}`}
                  data-gated={gated ? 'true' : 'false'}
                  title={dim ? 'Only when a flag that is off is set' : gated ? (mode === 'risk' ? 'Needs approval when the risk is high enough' : 'Needs approval') : undefined}
                  className={cn('min-w-[8.5rem] rounded-lg border border-border bg-card px-2.5 py-1.5', dim && 'opacity-40')}
                >
                  <div className="flex items-center gap-1.5 text-[12px] font-medium text-foreground">
                    <span className="truncate">{kind?.label ?? id}</span>
                    {gated && <Lock className="size-3 shrink-0 text-[color:var(--warning)]" aria-label={mode === 'risk' ? 'risk-based approval' : 'approval'} />}
                  </div>
                  <div className="truncate text-[11px] text-muted-foreground">
                    {roleName(kind?.owner)}{kind?.review ? ' · review' : kind?.work ? ' · work' : ''}
                  </div>
                </div>
              )
            })}
          </div>
        </div>
      ))}
      <Arrow />
      <Endpoint>PR + Dossier</Endpoint>
    </div>
  )
}
