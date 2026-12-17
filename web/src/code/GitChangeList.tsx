import { useState } from 'react'
import { ChevronDown, ChevronRight, Minus, Plus, Undo2 } from 'lucide-react'

import type { CodeGitChange } from '@/api/code'
import { cn } from '@/lib/utils'

export type GitChangeGroup = 'staged' | 'unstaged'

export interface GitChangeListProps {
  title: string
  group: GitChangeGroup
  changes: CodeGitChange[]
  selected?: { path: string; group: GitChangeGroup } | null
  busy: boolean
  onSelect: (path: string, group: GitChangeGroup) => void
  onStage?: (paths: string[]) => void
  onUnstage?: (paths: string[]) => void
  onDiscard?: (paths: string[]) => void
}

/** Status letter shown for a change in a group (VS Code style). */
export function changeLetter(c: CodeGitChange, group: GitChangeGroup): string {
  const l = group === 'staged' ? c.index : c.worktree
  if (l === '?') return 'U'
  return l.trim() || 'M'
}

const LETTER_CLASS: Record<string, string> = {
  M: 'text-amber-500',
  A: 'text-[color:var(--success)]',
  U: 'text-[color:var(--success)]',
  D: 'text-destructive',
  R: 'text-primary',
  C: 'text-primary',
}

function IconButton({ label, onClick, disabled, children }: { label: string; onClick: () => void; disabled?: boolean; children: React.ReactNode }) {
  return (
    <button type="button" aria-label={label} title={label} disabled={disabled}
      onClick={e => { e.stopPropagation(); onClick() }}
      className="rounded p-0.5 text-muted-foreground transition hover:bg-[color:var(--item-hover)] hover:text-foreground disabled:opacity-40">
      {children}
    </button>
  )
}

/** One collapsible group of changed files with per-file and group actions. */
export default function GitChangeList({ title, group, changes, selected, busy, onSelect, onStage, onUnstage, onDiscard }: GitChangeListProps) {
  const [open, setOpen] = useState(true)
  const [confirm, setConfirm] = useState<string[] | null>(null)
  if (changes.length === 0) return null
  const all = changes.map(c => c.path)

  const discard = (paths: string[]) => {
    if (!onDiscard) return
    if (confirm && confirm.join('\n') === paths.join('\n')) {
      setConfirm(null)
      onDiscard(paths)
    } else {
      setConfirm(paths)
    }
  }

  return (
    <section aria-label={title} className="py-1">
      <div className="group flex items-center gap-1 px-2 py-1">
        <button type="button" onClick={() => setOpen(o => !o)} className="flex flex-1 items-center gap-1 text-[11px] font-semibold uppercase tracking-wide text-muted-foreground">
          {open ? <ChevronDown className="size-3" aria-hidden /> : <ChevronRight className="size-3" aria-hidden />}
          {title}
          <span className="ml-1 rounded-full bg-muted px-1.5 text-[10px] font-medium normal-case">{changes.length}</span>
        </button>
        {onDiscard && <IconButton label={`Discard all ${title.toLowerCase()}`} onClick={() => discard(all)} disabled={busy}><Undo2 className="size-3.5" aria-hidden /></IconButton>}
        {onStage && <IconButton label="Stage all changes" onClick={() => onStage(all)} disabled={busy}><Plus className="size-3.5" aria-hidden /></IconButton>}
        {onUnstage && <IconButton label="Unstage all changes" onClick={() => onUnstage(all)} disabled={busy}><Minus className="size-3.5" aria-hidden /></IconButton>}
      </div>
      {confirm && (
        <div role="alert" className="mx-2 mb-1 flex items-center gap-2 rounded-md bg-destructive/10 px-2 py-1.5 text-[11px] text-destructive">
          <span className="flex-1">Discard {confirm.length === 1 ? confirm[0] : `${confirm.length} files`}? This can’t be undone.</span>
          <button type="button" className="font-semibold hover:underline" onClick={() => discard(confirm)}>Discard</button>
          <button type="button" className="text-muted-foreground hover:underline" onClick={() => setConfirm(null)}>Cancel</button>
        </div>
      )}
      {open && (
        <ul>
          {changes.map(c => {
            const letter = changeLetter(c, group)
            const name = c.path.split('/').pop() || c.path
            const dir = c.path.slice(0, c.path.length - name.length).replace(/\/$/, '')
            const isSel = selected?.path === c.path && selected.group === group
            return (
              <li key={c.path}>
                <div role="button" tabIndex={0} onClick={() => onSelect(c.path, group)}
                  onKeyDown={e => { if (e.key === 'Enter') onSelect(c.path, group) }}
                  aria-label={`${c.path} ${letter}`}
                  className={cn('group flex cursor-pointer items-center gap-2 px-3 py-1 text-xs transition hover:bg-[color:var(--item-hover)]', isSel && 'bg-[color:var(--item-hover)]')}>
                  <span className={cn('min-w-0 truncate font-mono', letter === 'D' ? 'text-muted-foreground line-through' : 'text-foreground')}>{name}</span>
                  {dir && <span className="min-w-0 flex-1 truncate font-mono text-[10px] text-muted-foreground">{dir}</span>}
                  {!dir && <span className="flex-1" />}
                  <span className="hidden items-center gap-0.5 group-hover:inline-flex">
                    {onDiscard && <IconButton label={`Discard ${c.path}`} onClick={() => discard([c.path])} disabled={busy}><Undo2 className="size-3.5" aria-hidden /></IconButton>}
                    {onStage && <IconButton label={`Stage ${c.path}`} onClick={() => onStage([c.path])} disabled={busy}><Plus className="size-3.5" aria-hidden /></IconButton>}
                    {onUnstage && <IconButton label={`Unstage ${c.path}`} onClick={() => onUnstage([c.path])} disabled={busy}><Minus className="size-3.5" aria-hidden /></IconButton>}
                  </span>
                  <span className={cn('w-3 shrink-0 text-center font-mono text-[11px] font-semibold', LETTER_CLASS[letter] ?? 'text-muted-foreground')}>{letter}</span>
                </div>
              </li>
            )
          })}
        </ul>
      )}
    </section>
  )
}
