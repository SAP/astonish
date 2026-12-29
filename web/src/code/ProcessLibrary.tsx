import { Workflow } from 'lucide-react'

import type { CodeLibraryPack } from '@/api/code'
import { Skeleton } from '@/components/ui/skeleton'
import { cn } from '@/lib/utils'

export interface ProcessLibraryProps {
  packs: CodeLibraryPack[]
  loading: boolean
  selectedId: string
  onSelect: (id: string) => void
}

function Row({ pack, active, onSelect }: { pack: CodeLibraryPack; active: boolean; onSelect: () => void }) {
  return (
    <button
      type="button"
      data-testid={`studio-pack-${pack.id}`}
      aria-current={active ? 'page' : undefined}
      onClick={onSelect}
      className={cn(
        'flex w-full flex-col gap-0.5 rounded-lg border px-2.5 py-2 text-left outline-none focus-visible:ring-2 focus-visible:ring-ring/50',
        active ? 'border-[color:var(--border-soft)] bg-[color:var(--item-active)]' : 'border-transparent hover:bg-[color:var(--item-hover)]',
      )}
    >
      <span className="flex items-center gap-1.5 text-[13px] font-medium text-foreground">
        <Workflow className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
        <span className="truncate">{pack.name}</span>
      </span>
      <span className="truncate font-mono text-[11px] text-muted-foreground">{pack.id}@{pack.version}</span>
      <span className="flex flex-wrap gap-x-2 text-[11px] text-muted-foreground">
        {pack.builtin && <span>built-in · read-only</span>}
        {pack.forkedFrom && <span>forked from {pack.forkedFrom}</span>}
        {pack.defaultIn.length > 0 && <span>default in {pack.defaultIn.length} project{pack.defaultIn.length === 1 ? '' : 's'}</span>}
      </span>
    </button>
  )
}

/** The library column: built-in processes, then the team's. */
export default function ProcessLibrary({ packs, loading, selectedId, onSelect }: ProcessLibraryProps) {
  const builtin = packs.filter(p => p.builtin)
  const team = packs.filter(p => !p.builtin)
  return (
    <nav aria-label="Process library" className="flex w-60 shrink-0 flex-col gap-3 overflow-y-auto border-r border-border px-2 py-4">
      {loading && packs.length === 0 ? (
        <div className="space-y-2 px-1" data-testid="studio-loading">
          {[0, 1, 2].map(i => <Skeleton key={i} className="h-12 w-full rounded-lg" />)}
        </div>
      ) : (
        <>
          <section className="space-y-0.5">
            <h2 className="px-2 pb-1 text-[11px] font-semibold uppercase tracking-wide text-muted-foreground">Built-in</h2>
            {builtin.map(p => <Row key={p.id} pack={p} active={p.id === selectedId} onSelect={() => onSelect(p.id)} />)}
          </section>
          <section className="space-y-0.5">
            <h2 className="px-2 pb-1 text-[11px] font-semibold uppercase tracking-wide text-muted-foreground">Team</h2>
            {team.length === 0 ? (
              <p className="px-2 text-xs leading-relaxed text-muted-foreground">No team processes yet — fork a built-in to start.</p>
            ) : team.map(p => <Row key={p.id} pack={p} active={p.id === selectedId} onSelect={() => onSelect(p.id)} />)}
          </section>
        </>
      )}
    </nav>
  )
}
