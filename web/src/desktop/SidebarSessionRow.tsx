import { useEffect, useRef, useState } from 'react'
import { GitBranch, Loader2, Lock, MoreHorizontal, Pencil, Trash2 } from 'lucide-react'

import { Button } from '@/components/ui/button'
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { formatTimeAgo } from '@/components/fleet/fleetUtils'
import { cn } from '@/lib/utils'
import type { LocalSession } from './localEngine'
import { READ_ONLY_TEXT } from './localTransport'

/** Title shown for a session that has none yet. */
export const UNTITLED_SESSION = 'New session'

/** Items whose title (or the untitled label) contains query, case-insensitively. */
export function filterSessions<T extends { title: string }>(list: T[], query: string): T[] {
  const q = query.trim().toLowerCase()
  if (!q) return list
  return list.filter(s => (s.title || UNTITLED_SESSION).toLowerCase().includes(q))
}

/** Tooltip of Delete while a turn is running. */
export const STOP_FIRST_TEXT = 'Stop the session first'

/** States of one sidebar session row. */
export const RowState = {
  Idle: 'idle',
  Renaming: 'renaming',
  ConfirmDelete: 'confirmDelete',
  Busy: 'busy',
  Error: 'error',
} as const
export type RowStateId = (typeof RowState)[keyof typeof RowState]

export interface SidebarSessionRowProps {
  session: LocalSession
  repoName: string
  active: boolean
  working: boolean
  onOpen: () => void
  /** Saves a new title; rejects with an Error whose message is shown inline. Without it, no Rename item. */
  onRename?: (title: string) => Promise<void>
  /** Deletes the session; rejects with an Error whose message is shown inline. Without it, no Delete item. */
  onDelete?: () => Promise<void>
}

// Row styles shared with the Code Cloud sidebar (web/src/code/CodeSidebar.tsx).
const ROW = 'group flex w-full items-center gap-2.5 rounded-lg border px-2.5 py-1.5 text-left transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring/50'
const ROW_ACTIVE = 'border-[color:var(--border-soft)] bg-[color:var(--item-active)] text-foreground'
const ROW_IDLE = 'border-transparent text-foreground/90 hover:bg-[color:var(--item-hover)]'
const SUCCESS_DOT = 'size-2 rounded-full bg-[color:var(--success)] shadow-[0_0_0_3px_color-mix(in_srgb,var(--success)_18%,transparent)]'
const ICON_BUTTON = 'inline-flex size-6 shrink-0 items-center justify-center rounded-md text-muted-foreground hover:bg-[color:var(--item-hover)] hover:text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring/50 disabled:pointer-events-none disabled:opacity-40'

/** How long an inline row error stays before the row returns to idle. */
const ERROR_MS = 4000

function StatusIcon({ session, working }: { session: LocalSession; working: boolean }) {
  if (working) return <Loader2 className="size-3.5 animate-spin text-primary" aria-label="Working" />
  if (session.readOnly) return <Lock className="size-3 text-muted-foreground" aria-label="Read-only" />
  return <span className={SUCCESS_DOT} aria-hidden />
}

function errorText(err: unknown): string {
  return err instanceof Error && err.message ? err.message : 'Something went wrong'
}

/**
 * One session under a repository in the sidebar: opens the session, and its
 * ⋯ menu renames it inline or deletes it after an inline confirmation.
 */
export default function SidebarSessionRow({ session, repoName, active, working, onOpen, onRename, onDelete }: SidebarSessionRowProps) {
  const title = session.title || UNTITLED_SESSION
  const [state, setState] = useState<RowStateId>(RowState.Idle)
  const [draft, setDraft] = useState(title)
  const [error, setError] = useState<string | null>(null)
  // What a Busy row is doing: saving a rename or deleting.
  const [busyFor, setBusyFor] = useState<'rename' | 'delete'>('rename')
  const inputRef = useRef<HTMLInputElement>(null)
  // Enter and the blur that follows it must save once.
  const savingRef = useRef(false)
  // Escape cancels; the blur that follows must not save.
  const cancelledRef = useRef(false)
  // Focus returns to the ⋯ trigger when an inline rename or confirmation
  // closes, so keyboard users keep their place.
  const triggerRef = useRef<HTMLButtonElement>(null)
  const prevState = useRef<RowStateId>(RowState.Idle)
  useEffect(() => {
    const was = prevState.current
    prevState.current = state
    if (state === RowState.Idle && (was === RowState.Renaming || was === RowState.ConfirmDelete)) {
      triggerRef.current?.focus()
    }
  }, [state])

  useEffect(() => {
    if (state !== RowState.Renaming) return
    const el = inputRef.current
    if (el) { el.focus(); el.select() }
  }, [state])

  useEffect(() => {
    if (state !== RowState.Error) return
    const t = window.setTimeout(() => { setState(RowState.Idle); setError(null) }, ERROR_MS)
    return () => window.clearTimeout(t)
  }, [state])

  const startRename = () => { cancelledRef.current = false; setDraft(title); setError(null); setState(RowState.Renaming) }

  const save = async () => {
    if (savingRef.current) return
    const next = draft.trim()
    if (!next) return // an empty title is refused; the input stays open
    if (next === title) { setState(RowState.Idle); return }
    savingRef.current = true
    setBusyFor('rename')
    setState(RowState.Busy)
    try {
      await onRename?.(next)
      setState(RowState.Idle)
    } catch (err) {
      setError(errorText(err))
      setState(RowState.Error)
    } finally {
      savingRef.current = false
    }
  }

  const confirmDelete = async () => {
    setBusyFor('delete')
    setState(RowState.Busy)
    try {
      await onDelete?.()
      // The row is removed by the parent; reset in case it stays mounted.
      setState(RowState.Idle)
    } catch (err) {
      setError(errorText(err))
      setState(RowState.Error)
    }
  }

  if (state === RowState.Renaming || (state === RowState.Busy && busyFor === 'rename')) {
    return (
      <div className={cn(ROW, ROW_ACTIVE)}>
        <span className="flex size-4 shrink-0 items-center justify-center">
          {state === RowState.Busy ? <Loader2 className="size-3.5 animate-spin text-muted-foreground" aria-hidden /> : <Pencil className="size-3 text-muted-foreground" aria-hidden />}
        </span>
        <input
          ref={inputRef}
          aria-label="Session title"
          value={draft}
          maxLength={200}
          disabled={state === RowState.Busy}
          onChange={e => setDraft(e.target.value)}
          onKeyDown={e => {
            if (e.key === 'Enter') { e.preventDefault(); void save() }
            if (e.key === 'Escape') { e.preventDefault(); cancelledRef.current = true; setState(RowState.Idle) }
          }}
          onBlur={() => { if (state === RowState.Renaming && !cancelledRef.current) void save() }}
          className="min-w-0 flex-1 rounded bg-transparent text-[13px] leading-5 text-foreground outline-none"
        />
      </div>
    )
  }

  if (state === RowState.ConfirmDelete || (state === RowState.Busy && busyFor === 'delete')) {
    const deleting = state === RowState.Busy
    return (
      <div className="rounded-lg bg-[color:var(--item-hover)] px-2.5 py-2 text-xs" role="group" aria-label={`Delete ${title}`}>
        <p className="text-foreground">
          {session.workspace
            ? `Delete this session and its workspace? Its files, uncommitted changes and branch ${session.workspace.branch} are removed; your original checkout is kept.`
            : 'Delete this session?'}
        </p>
        <div className="mt-2 flex gap-2">
          <Button size="sm" variant="destructive" disabled={deleting} onClick={() => { void confirmDelete() }}>
            {deleting && <Loader2 className="animate-spin" aria-hidden />} Delete
          </Button>
          <Button size="sm" variant="outline" disabled={deleting} autoFocus onClick={() => setState(RowState.Idle)}
            onKeyDown={e => { if (e.key === 'Escape') setState(RowState.Idle) }}>Cancel</Button>
        </div>
      </div>
    )
  }

  const readOnly = session.readOnly && !working
  return (
    <div>
      <div className={cn('group/row relative flex items-center rounded-lg', active ? 'bg-[color:var(--item-active)]' : '')}>
        <button
          type="button"
          onClick={onOpen}
          aria-current={active ? 'page' : undefined}
          aria-label={`session ${title}`}
          title={`${title} — ${repoName}`}
          className={cn(ROW, 'pr-8', active ? ROW_ACTIVE : ROW_IDLE)}
        >
          <span className="flex size-4 shrink-0 items-center justify-center">
            <StatusIcon session={session} working={working} />
          </span>
          <span className="min-w-0 flex-1 truncate text-[13px] leading-5">{title}</span>
          {session.workspace && (
            <span title={session.workspace.branch} className="shrink-0 text-muted-foreground" data-testid="workspace-badge">
              <GitBranch className="size-3" aria-label={`Workspace ${session.workspace.branch}`} />
            </span>
          )}
          <span className="shrink-0 text-[11px] tabular-nums text-muted-foreground group-hover/row:invisible group-focus-within/row:invisible">
            {formatTimeAgo(session.updatedAt)}
          </span>
        </button>
        {(onRename || onDelete) && <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <button
              ref={triggerRef}
              type="button"
              aria-label={`Session actions for ${title}`}
              className={cn(ICON_BUTTON, 'absolute right-1 opacity-0 focus:opacity-100 group-hover/row:opacity-100 data-[state=open]:opacity-100')}
            >
              <MoreHorizontal className="size-3.5" aria-hidden />
            </button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end" className="w-40">
            {onRename && <DropdownMenuItem
              disabled={readOnly}
              title={readOnly ? READ_ONLY_TEXT : undefined}
              onSelect={() => { startRename() }}
            >
              <Pencil /> Rename
            </DropdownMenuItem>}
            {onDelete && <DropdownMenuItem
              variant="destructive"
              disabled={readOnly || working}
              title={readOnly ? READ_ONLY_TEXT : working ? STOP_FIRST_TEXT : undefined}
              onSelect={() => { setError(null); setState(RowState.ConfirmDelete) }}
            >
              <Trash2 /> Delete
            </DropdownMenuItem>}
          </DropdownMenuContent>
        </DropdownMenu>}
      </div>
      {state === RowState.Error && error && (
        <p role="alert" className="px-2.5 pb-1 text-[11px] leading-4 text-destructive">{error}</p>
      )}
    </div>
  )
}
