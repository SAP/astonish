import { useMemo, useState } from 'react'
import { ChevronDown, ChevronRight, FilePen, FilePlus } from 'lucide-react'

import { cn } from '@/lib/utils'
import type { FileChange } from './fileChange'

/** Rows shown before "Show all". */
const COLLAPSED_ROWS = 12

/** Shows the file a write_file / edit_file wrote: path, +/− counts and the changed lines. */
export default function FileChangeCard({ change, root }: { change: FileChange; root?: string }) {
  const [open, setOpen] = useState(true)
  const [all, setAll] = useState(false)
  const display = useMemo(() => {
    if (root && change.path.startsWith(root.replace(/\/$/, '') + '/')) return change.path.slice(root.replace(/\/$/, '').length + 1)
    return change.path
  }, [change.path, root])
  const rows = all ? change.rows : change.rows.slice(0, COLLAPSED_ROWS)
  const Icon = change.created ? FilePlus : FilePen
  const Chevron = open ? ChevronDown : ChevronRight
  return (
    <section className="overflow-hidden rounded-lg border border-[color:var(--border-soft)]" data-testid="file-change-card" aria-label={`${change.created ? 'Created' : 'Edited'} ${display}`}>
      <button type="button" onClick={() => setOpen(o => !o)} aria-expanded={open}
        className="flex w-full items-center gap-2 bg-[color:var(--header-background,var(--item-hover))] px-2.5 py-1.5 text-left">
        <Chevron className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
        <Icon className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
        <span className="min-w-0 flex-1 truncate font-mono text-[11px] text-foreground" title={change.path}>{display}</span>
        {change.created && <span className="rounded bg-muted px-1.5 text-[10px] text-muted-foreground">new</span>}
        <span className="shrink-0 font-mono text-[10px] tabular-nums">
          {change.added > 0 && <span className="text-[color:var(--success)]">+{change.added}</span>}
          {change.added > 0 && change.removed > 0 && ' '}
          {change.removed > 0 && <span className="text-destructive">−{change.removed}</span>}
        </span>
      </button>
      {open && (
        <div className="overflow-x-auto">
          <table className="w-full border-collapse font-mono text-[11px] leading-relaxed">
            <tbody>
              {rows.map((r, i) => (
                <tr key={i} data-diff={r.kind} className={r.kind === '+' ? 'bg-[color:var(--success)]/10' : r.kind === '-' ? 'bg-destructive/10' : ''}>
                  <td className="w-px select-none px-2 text-right tabular-nums text-muted-foreground/70" aria-hidden>{r.n ?? ''}</td>
                  <td className={cn('w-px select-none pr-1', r.kind === '+' ? 'text-[color:var(--success)]' : r.kind === '-' ? 'text-destructive' : 'text-muted-foreground')} aria-hidden>
                    {r.kind === '+' || r.kind === '-' ? r.kind : ' '}
                  </td>
                  <td className={cn('pr-4 whitespace-pre', r.kind === '…' && 'text-muted-foreground')}>{r.text || ' '}</td>
                </tr>
              ))}
            </tbody>
          </table>
          {change.rows.length > COLLAPSED_ROWS && (
            <button type="button" onClick={() => setAll(a => !a)} className="w-full border-t border-[color:var(--border-soft)] px-3 py-1 text-left text-[11px] text-muted-foreground hover:text-foreground">
              {all ? 'Show less' : `Show all ${change.rows.length} lines`}
            </button>
          )}
        </div>
      )}
    </section>
  )
}
