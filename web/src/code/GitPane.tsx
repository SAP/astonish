import { useCallback, useEffect, useMemo, useState } from 'react'
import { ArrowDown, ArrowUp, Check, ChevronLeft, GitBranch, GitBranchPlus, History, Loader2, RefreshCw, Upload } from 'lucide-react'

import type { CodeGitBranch } from '@/api/code'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuSeparator, DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import GitChangeList, { type GitChangeGroup } from './GitChangeList'
import GitDiffView from './GitDiffView'
import GitHistory from './GitHistory'
import { codeGitSource, type GitDataSource, type GitSyncChanges, type GitSyncResult } from './gitSource'

export interface GitPaneProps {
  sessionId: string
  visible: boolean
  /** Bumped after agent turns and header push/pull. */
  refreshSignal: number
  /** Called after this pane changes the repository (commit, stage, branch…). */
  onChanged?: () => void
  /**
   * Where git data comes from (defaults to the Code Cloud API). A source
   * with push/pull adds Pull and Push to the toolbar.
   */
  source?: GitDataSource
}

type View = 'changes' | 'history'

/**
 * Source control for the session checkout: changed files (staged and
 * unstaged), diffs, stage/unstage/discard, commit (with amend), branches and
 * history. It runs plain git in the session checkout, so it always matches
 * the terminal and the agent. In Code Cloud Push/Pull live in the session
 * header; a source with push/pull (the desktop app) adds them here.
 */
export default function GitPane({ sessionId, visible, refreshSignal, onChanged, source = codeGitSource }: GitPaneProps) {
  const [state, setState] = useState<GitSyncChanges | null>(null)
  const [loadError, setLoadError] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const [message, setMessage] = useState('')
  const [amend, setAmend] = useState(false)
  const [view, setView] = useState<View>('changes')
  const [selected, setSelected] = useState<{ path: string; group: GitChangeGroup } | null>(null)
  const [diff, setDiff] = useState<string | null>(null)
  const [branches, setBranches] = useState<CodeGitBranch[]>([])
  const [newBranch, setNewBranch] = useState<string | null>(null)
  const [syncing, setSyncing] = useState<'push' | 'pull' | null>(null)
  const [syncMessage, setSyncMessage] = useState<string | null>(null)

  const load = useCallback(async () => {
    try {
      setState(await source.changes(sessionId))
      setLoadError(null)
    } catch (err) {
      setLoadError(err instanceof Error ? err.message : String(err))
    }
  }, [sessionId, source])

  useEffect(() => { if (visible) void load() }, [visible, load, refreshSignal])
  useEffect(() => {
    if (!visible) return
    const timer = window.setInterval(() => { if (document.visibilityState === 'visible') void load() }, 10000)
    return () => window.clearInterval(timer)
  }, [visible, load])

  const { staged, unstaged } = useMemo(() => {
    const changes = state?.changes ?? []
    return {
      staged: changes.filter(c => c.index !== ' ' && c.index !== '?'),
      unstaged: changes.filter(c => c.worktree !== ' ' || c.index === '?'),
    }
  }, [state])

  // Keep the open diff current; close it when the file is no longer changed.
  useEffect(() => {
    if (!selected) return
    const list = selected.group === 'staged' ? staged : unstaged
    if (!list.some(c => c.path === selected.path)) {
      setSelected(null)
      return
    }
    let cancelled = false
    source.diff(sessionId, selected.path, selected.group === 'staged')
      .then(d => { if (!cancelled) setDiff(d) })
      .catch(err => { if (!cancelled) setDiff(err instanceof Error ? err.message : String(err)) })
    return () => { cancelled = true }
  }, [selected, staged, unstaged, sessionId, source])

  const act = async (fn: () => Promise<GitSyncChanges>, after?: () => void) => {
    setBusy(true)
    setError(null)
    setSyncMessage(null)
    try {
      setState(await fn())
      after?.()
      onChanged?.()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const sync = async (kind: 'push' | 'pull', fn: (id: string) => Promise<GitSyncResult>) => {
    setBusy(true)
    setSyncing(kind)
    setError(null)
    setSyncMessage(null)
    try {
      const res = await fn(sessionId)
      setState(res.changes)
      setSyncMessage(res.message)
      onChanged?.()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
      setSyncing(null)
    }
  }

  const commit = () => act(
    () => source.commit(sessionId, message, { amend }),
    () => { setMessage(''); setAmend(false) },
  )

  const loadBranches = async () => {
    try { setBranches(await source.branches(sessionId)) } catch { setBranches([]) }
  }

  if (loadError && !state) {
    return (
      <div className="flex flex-col items-center gap-2 py-10 text-center text-xs text-muted-foreground">
        <p>{loadError}</p>
        <button type="button" className="font-medium text-primary hover:underline" onClick={() => { void load() }}>Retry</button>
      </div>
    )
  }
  if (!state) return <div className="flex justify-center py-10"><Loader2 className="size-4 animate-spin text-primary" aria-label="Loading changes" /></div>
  if (!state.repo) {
    return (
      <div className="flex flex-col items-center gap-3 px-6 py-12 text-center">
        <GitBranch className="size-5 text-muted-foreground" aria-hidden />
        <p className="text-sm font-medium text-foreground">No git repository yet</p>
        <p className="text-xs text-muted-foreground">Initialize one to track changes. Publishing to GitHub also does this.</p>
        <Button size="sm" onClick={() => { void act(() => source.init(sessionId)) }} disabled={busy}>Initialize repository</Button>
        {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
      </div>
    )
  }

  if (selected) {
    return (
      <div className="flex h-full min-h-0 flex-col">
        <div className="flex items-center gap-2 border-b border-border px-3 py-2">
          <button type="button" onClick={() => setSelected(null)} aria-label="Back to changes"
            className="rounded-md p-1 text-muted-foreground transition hover:bg-[color:var(--item-hover)] hover:text-foreground">
            <ChevronLeft className="size-3.5" aria-hidden />
          </button>
          <span className="min-w-0 flex-1 truncate font-mono text-[11px] text-foreground">{selected.path}</span>
          <span className="text-[10px] text-muted-foreground">{selected.group === 'staged' ? 'Staged' : 'Working tree'}</span>
          {selected.group === 'unstaged'
            ? <Button size="sm" variant="ghost" disabled={busy} onClick={() => { void act(() => source.stage(sessionId, [selected.path])) }}>Stage</Button>
            : <Button size="sm" variant="ghost" disabled={busy} onClick={() => { void act(() => source.unstage(sessionId, [selected.path])) }}>Unstage</Button>}
        </div>
        <div className="min-h-0 flex-1 overflow-auto">
          {diff === null ? <div className="flex justify-center py-10"><Loader2 className="size-4 animate-spin text-primary" aria-hidden /></div> : <GitDiffView diff={diff} />}
        </div>
      </div>
    )
  }

  const total = staged.length + unstaged.length
  const canCommit = !busy && (amend || (message.trim() !== '' && total > 0))
  return (
    <div className="flex h-full min-h-0 flex-col">
      <div className="flex items-center gap-1 border-b border-border px-2 py-1.5">
        <DropdownMenu onOpenChange={o => { if (o) void loadBranches() }}>
          <DropdownMenuTrigger asChild>
            <Button size="sm" variant="ghost" className="max-w-[60%] font-mono text-[11px]" aria-label="Branches">
              <GitBranch className="size-3.5" aria-hidden /><span className="truncate">{state.branch || 'HEAD'}</span>
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="start" className="max-h-72 w-56 overflow-auto">
            <DropdownMenuLabel>Switch branch</DropdownMenuLabel>
            {branches.map(b => (
              <DropdownMenuItem key={b.name} disabled={b.current || busy} onSelect={() => { void act(() => source.checkout(sessionId, b.name)) }}>
                {b.current ? <Check className="size-3.5" aria-hidden /> : <span className="size-3.5" />}
                <span className="truncate font-mono text-xs">{b.name}</span>
              </DropdownMenuItem>
            ))}
            <DropdownMenuSeparator />
            <DropdownMenuItem onSelect={() => setNewBranch('')}>
              <GitBranchPlus className="size-3.5" aria-hidden /> New branch…
            </DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
        <span className="flex-1" />
        {(state.ahead !== undefined || state.behind !== undefined) && state.upstream && (
          <span className="font-mono text-[10px] tabular-nums text-muted-foreground" title={`Compared with ${state.upstream}`} data-testid="git-ahead-behind">
            ↑{state.ahead ?? 0} ↓{state.behind ?? 0}
          </span>
        )}
        {source.pull && (
          <Button size="sm" variant="ghost" disabled={busy || !state.upstream} title={state.upstream ? `Pull from ${state.upstream}` : 'This branch has no upstream yet'}
            onClick={() => { if (source.pull) void sync('pull', source.pull) }}>
            {syncing === 'pull' ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <ArrowDown className="size-3.5" aria-hidden />} Pull
          </Button>
        )}
        {source.push && (
          <Button size="sm" variant="ghost" disabled={busy} title={state.upstream ? `Push to ${state.upstream}` : 'Publish this branch to origin'}
            onClick={() => { if (source.push) void sync('push', source.push) }}>
            {syncing === 'push'
              ? <Loader2 className="size-3.5 animate-spin" aria-hidden />
              : state.upstream ? <ArrowUp className="size-3.5" aria-hidden /> : <Upload className="size-3.5" aria-hidden />}
            {state.upstream ? 'Push' : 'Publish branch'}
          </Button>
        )}
        <Button size="sm" variant={view === 'history' ? 'secondary' : 'ghost'} aria-pressed={view === 'history'} onClick={() => setView(v => (v === 'history' ? 'changes' : 'history'))} title="History">
          <History className="size-3.5" aria-hidden /> History
        </Button>
        <button type="button" onClick={() => { void load() }} aria-label="Refresh changes" title="Refresh"
          className="rounded-md p-1.5 text-muted-foreground transition hover:bg-[color:var(--item-hover)] hover:text-foreground">
          <RefreshCw className="size-3.5" aria-hidden />
        </button>
      </div>

      {newBranch !== null && (
        <form className="flex items-center gap-1 border-b border-border px-2 py-1.5"
          onSubmit={e => { e.preventDefault(); void act(() => source.checkout(sessionId, newBranch.trim(), true), () => setNewBranch(null)) }}>
          <Input autoFocus value={newBranch} onChange={e => setNewBranch(e.target.value)} placeholder="new-branch-name" aria-label="New branch name" className="h-7 font-mono text-xs" />
          <Button size="sm" type="submit" disabled={busy || !newBranch.trim()}>Create</Button>
          <Button size="sm" type="button" variant="ghost" onClick={() => setNewBranch(null)}>Cancel</Button>
        </form>
      )}

      {syncMessage && (
        <p role="status" className="border-b border-border px-3 py-1 text-[11px] text-muted-foreground">{syncMessage}</p>
      )}
      {view === 'history' && error && (
        <p role="alert" className="border-b border-border px-3 py-1 text-xs text-destructive">{error}</p>
      )}

      {view === 'history' ? (
        <div className="min-h-0 flex-1 overflow-auto"><GitHistory sessionId={sessionId} refreshSignal={refreshSignal} source={source} /></div>
      ) : (
        <>
          <form className="space-y-1.5 border-b border-border p-2" onSubmit={e => { e.preventDefault(); if (canCommit) void commit() }}>
            <Textarea value={message} onChange={e => setMessage(e.target.value)} placeholder={staged.length > 0 ? `Message (commits ${staged.length} staged)` : 'Message (commits all changes)'}
              aria-label="Commit message" rows={2} className="min-h-0 resize-none text-xs"
              onKeyDown={e => { if (e.key === 'Enter' && (e.metaKey || e.ctrlKey) && canCommit) { e.preventDefault(); void commit() } }} />
            <div className="flex items-center gap-2">
              <Button size="sm" type="submit" className="flex-1" disabled={!canCommit}>
                {busy ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Check className="size-3.5" aria-hidden />}
                {amend ? 'Amend last commit' : staged.length > 0 ? 'Commit staged' : 'Commit all'}
              </Button>
              <label className="flex items-center gap-1 text-[11px] text-muted-foreground">
                <Checkbox checked={amend} onCheckedChange={v => setAmend(v === true)} aria-label="Amend" /> Amend
              </label>
            </div>
            {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
          </form>
          <div className="min-h-0 flex-1 overflow-auto">
            {total === 0 ? (
              <p className="px-3 py-8 text-center text-xs text-muted-foreground">No changes — the working tree is clean.</p>
            ) : (
              <>
                <GitChangeList title="Staged changes" group="staged" changes={staged} selected={selected} busy={busy}
                  onSelect={(path, group) => { setDiff(null); setSelected({ path, group }) }}
                  onUnstage={paths => { void act(() => source.unstage(sessionId, paths.length === staged.length ? 'all' : paths)) }} />
                <GitChangeList title="Changes" group="unstaged" changes={unstaged} selected={selected} busy={busy}
                  onSelect={(path, group) => { setDiff(null); setSelected({ path, group }) }}
                  onStage={paths => { void act(() => source.stage(sessionId, paths.length === unstaged.length ? 'all' : paths)) }}
                  onDiscard={paths => { void act(() => source.discard(sessionId, paths)) }} />
                {state.truncated && <p className="px-3 py-2 text-[10px] text-muted-foreground">Showing the first {state.changes.length} changes.</p>}
              </>
            )}
          </div>
        </>
      )}
    </div>
  )
}
