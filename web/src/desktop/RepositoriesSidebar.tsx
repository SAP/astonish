import { useMemo, useState } from 'react'
import { AlertTriangle, Cloud, Code2, FolderGit2, FolderOpen, Loader2, Monitor, MoreHorizontal, Plus, Search, Settings, Trash2 } from 'lucide-react'
import type { ReactNode } from 'react'

import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { cn } from '@/lib/utils'
import type { ConfigSummary, LocalSession, Repository } from './localEngine'
import SidebarSessionRow, { UNTITLED_SESSION } from './SidebarSessionRow'
import { revealLabel } from './localWorkbench'

/** Where the repository menu opens a folder. */
export type RepositoryOpenTarget = 'editor' | 'finder'

export interface RepositoriesSidebarProps {
  repositories: Repository[]
  loading: boolean
  /** Sessions per repository (nested under each repository row). */
  sessions?: Record<string, LocalSession[]>
  /** Repository ids whose sessions were listed at least once. */
  sessionsLoaded?: Set<string>
  selectedId: string | null
  activeSessionId?: string | null
  /** Repository whose New session request is in flight. */
  creatingRepoId?: string | null
  notice: string | null
  error: string | null
  config: ConfigSummary | null
  /** Set when the shared configuration exists but could not be read. */
  configError?: string | null
  /** Sessions with a running turn in this window (spinner before the list refresh). */
  streamingSessionId?: string | null
  onSelect: (id: string) => void
  onOpenSession?: (repoId: string, sessionId: string) => void
  onNewSession?: (repoId: string) => void
  /** Renames a session; rejects to show the error inline in the row. */
  onRenameSession?: (repoId: string, sessionId: string, title: string) => Promise<void>
  /** Deletes a session; rejects to show the error inline in the row. */
  onDeleteSession?: (repoId: string, sessionId: string) => Promise<void>
  onAdd: () => void
  onRemove: (id: string) => void
  /** Opens a repository folder in the editor or Finder. */
  onOpenRepository?: (id: string, target: RepositoryOpenTarget) => void
  /** Opens Settings (optionally at a section). */
  onOpenSettings?: (section?: string) => void
  /** Opens the guided setup (no model configured). */
  onSetup?: () => void
}

// Row styles shared with the Code Cloud sidebar (web/src/code/CodeSidebar.tsx).
const ROW_ACTIVE = 'border-[color:var(--border-soft)] bg-[color:var(--item-active)] text-foreground'
const ROW_IDLE = 'border-transparent text-foreground/90 hover:bg-[color:var(--item-hover)]'
const ICON_BUTTON = 'inline-flex size-6 shrink-0 items-center justify-center rounded-md text-muted-foreground hover:bg-[color:var(--item-hover)] hover:text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring/50 disabled:pointer-events-none disabled:opacity-40'

/** Sessions whose title (or the untitled label) contains query, case-insensitively. */
export function filterSessions(list: LocalSession[], query: string): LocalSession[] {
  const q = query.trim().toLowerCase()
  if (!q) return list
  return list.filter(s => (s.title || UNTITLED_SESSION).toLowerCase().includes(q))
}

function SectionHeader({ label, count, action }: { label: string; count: number; action?: ReactNode }) {
  return (
    <div className="flex items-center justify-between gap-1 px-2 pt-4 pb-1.5">
      <span className="flex-1 text-[11px] font-semibold uppercase tracking-wide text-muted-foreground">{label}</span>
      {count > 0 && <span className="text-[11px] tabular-nums text-muted-foreground">{count}</span>}
      {action}
    </div>
  )
}

export default function RepositoriesSidebar({
  repositories, loading, sessions = {}, sessionsLoaded, selectedId, activeSessionId = null, creatingRepoId = null,
  notice, error, config, configError, streamingSessionId = null,
  onSelect, onOpenSession, onNewSession, onRenameSession, onDeleteSession, onAdd, onRemove, onOpenRepository,
  onOpenSettings, onSetup,
}: RepositoriesSidebarProps) {
  const [confirmId, setConfirmId] = useState<string | null>(null)
  const [query, setQuery] = useState('')
  const searching = query.trim() !== ''
  const hasSessions = repositories.some(r => (sessions[r.id] ?? []).length > 0)
  const filtered = useMemo(() => {
    const out: Record<string, LocalSession[]> = {}
    for (const r of repositories) out[r.id] = filterSessions(sessions[r.id] ?? [], query)
    return out
  }, [repositories, sessions, query])
  const visibleRepos = searching ? repositories.filter(r => filtered[r.id].length > 0) : repositories

  return (
    <aside
      aria-label="Local sessions"
      className="flex h-full w-64 shrink-0 flex-col min-h-0 border-r border-border bg-[color:var(--sidebar-background)]"
    >
      <div className="flex items-center gap-2.5 px-3 pt-3.5 pb-1">
        <span className="flex size-7 items-center justify-center rounded-lg bg-primary/15 text-primary">
          <Monitor className="size-4" aria-hidden />
        </span>
        <span className="min-w-0 flex-1 truncate text-sm font-semibold tracking-tight text-foreground">Astonish</span>
        <Badge variant="outline" className="border-[color:var(--border-soft)] text-[10px] font-medium text-muted-foreground">This Mac</Badge>
      </div>

      <nav className="min-h-0 flex-1 overflow-y-auto px-2 pb-3" aria-label="Repositories">
        <SectionHeader
          label="Repositories"
          count={repositories.length}
          action={(
            <button type="button" aria-label="Add folder" title="Add folder" onClick={onAdd} className={ICON_BUTTON}>
              <Plus className="size-3.5" aria-hidden />
            </button>
          )}
        />
        {(hasSessions || searching) && (
          <div className="relative px-1 pb-1.5">
            <Search className="pointer-events-none absolute left-3 top-1/2 size-3.5 -translate-y-[calc(50%+3px)] text-muted-foreground" aria-hidden />
            <input
              type="search"
              aria-label="Search sessions"
              placeholder="Search sessions"
              value={query}
              onChange={e => setQuery(e.target.value)}
              onKeyDown={e => { if (e.key === 'Escape') { e.preventDefault(); setQuery('') } }}
              className="h-7 w-full rounded-md border border-[color:var(--border-soft)] bg-transparent pl-7 pr-2 text-xs text-foreground outline-none placeholder:text-muted-foreground focus-visible:ring-2 focus-visible:ring-ring/50"
            />
          </div>
        )}
        {searching && visibleRepos.length === 0 && (
          <p role="status" className="mx-1 px-2 py-1.5 text-xs text-muted-foreground">No sessions match “{query.trim()}”</p>
        )}
        {notice && <p role="status" className="px-2 pb-1.5 text-xs text-muted-foreground">{notice}</p>}
        {error && <p role="alert" className="px-2 pb-1.5 text-xs text-destructive">{error}</p>}
        {loading && repositories.length === 0 && (
          <div className="space-y-1.5 px-1" aria-label="Loading repositories">
            {[0, 1].map(i => (
              <div key={i} className="flex items-center gap-2.5 px-1.5 py-2">
                <Skeleton className="size-3.5 rounded-full" />
                <Skeleton className="h-3.5 flex-1" />
              </div>
            ))}
          </div>
        )}
        {!loading && repositories.length === 0 && (
          <p className="mx-1 px-2 py-1.5 text-xs leading-relaxed text-muted-foreground">
            No folders yet — add one to start a session.
          </p>
        )}
        <ul className="space-y-0.5">
          {visibleRepos.map(repo => {
            const all = sessions[repo.id] ?? []
            const nested = filtered[repo.id] ?? []
            const creating = creatingRepoId === repo.id
            const active = selectedId === repo.id && !activeSessionId
            if (confirmId === repo.id) {
              return (
                <li key={repo.id} className="rounded-lg bg-[color:var(--item-hover)] px-2.5 py-2 text-xs">
                  <p className="text-foreground">Remove from list? Files are not deleted.</p>
                  <div className="mt-2 flex gap-2">
                    <Button size="sm" variant="destructive" onClick={() => { setConfirmId(null); onRemove(repo.id) }}>Yes</Button>
                    <Button size="sm" variant="outline" onClick={() => setConfirmId(null)}>No</Button>
                  </div>
                </li>
              )
            }
            const working = all.some(s => s.working || s.id === streamingSessionId)
            return (
              <li key={repo.id}>
                <div className={cn('group flex items-center rounded-lg border', active ? ROW_ACTIVE : ROW_IDLE, repo.missing && 'opacity-60')}>
                  <button
                    type="button"
                    title={repo.path}
                    aria-current={active ? 'page' : undefined}
                    onClick={() => onSelect(repo.id)}
                    className="flex min-w-0 flex-1 items-center gap-2.5 px-2.5 py-2 text-left outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
                  >
                    <FolderGit2 className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                    <span className="min-w-0 flex-1">
                      <span className="block truncate text-[13px] leading-5 text-foreground">{repo.name}</span>
                      <span className="block truncate text-[11px] text-muted-foreground">
                        {repo.missing ? 'Folder not found' : repo.isGit ? (repo.branch || 'detached HEAD') : 'not a git repository'}
                      </span>
                    </span>
                    {working && <Loader2 className="size-3.5 shrink-0 animate-spin text-primary" aria-label={`${repo.name} working`} />}
                    {repo.missing && (
                      <span className="rounded border border-border px-1.5 text-[10px] uppercase text-muted-foreground">Missing</span>
                    )}
                  </button>
                  <DropdownMenu>
                    <DropdownMenuTrigger asChild>
                      <button
                        type="button"
                        aria-label={`Repository actions for ${repo.name}`}
                        className={cn(ICON_BUTTON, 'opacity-0 focus:opacity-100 group-hover:opacity-100 data-[state=open]:opacity-100')}
                      >
                        <MoreHorizontal className="size-3.5" aria-hidden />
                      </button>
                    </DropdownMenuTrigger>
                    <DropdownMenuContent align="end" className="w-48">
                      {!repo.missing && onOpenRepository && (
                        <>
                          <DropdownMenuItem onSelect={() => onOpenRepository(repo.id, 'editor')}>
                            <Code2 /> Open in editor
                          </DropdownMenuItem>
                          <DropdownMenuItem onSelect={() => onOpenRepository(repo.id, 'finder')}>
                            <FolderOpen /> {revealLabel()}
                          </DropdownMenuItem>
                          <DropdownMenuSeparator />
                        </>
                      )}
                      <DropdownMenuItem variant="destructive" onSelect={() => setConfirmId(repo.id)}>
                        <Trash2 /> Remove from list
                      </DropdownMenuItem>
                    </DropdownMenuContent>
                  </DropdownMenu>
                  {!repo.missing && onNewSession && (
                    <button
                      type="button"
                      aria-label={`New session in ${repo.name}`}
                      title={`New session in ${repo.name}`}
                      disabled={creating}
                      onClick={() => onNewSession(repo.id)}
                      className={cn(ICON_BUTTON, 'mr-1.5')}
                    >
                      {creating ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Plus className="size-3.5" aria-hidden />}
                    </button>
                  )}
                </div>
                {!searching && !repo.missing && sessionsLoaded && !sessionsLoaded.has(repo.id) && nested.length === 0 && (
                  <div className="ml-4 space-y-1 border-l border-[color:var(--border-soft)] py-1 pl-3" aria-label={`Loading ${repo.name} sessions`}>
                    <Skeleton className="h-3 w-3/4" />
                  </div>
                )}
                {nested.length > 0 && (
                  <ul className="ml-4 space-y-0.5 border-l border-[color:var(--border-soft)] pl-1.5" aria-label={`${repo.name} sessions`}>
                    {nested.map(s => (
                      <li key={s.id}>
                        <SidebarSessionRow
                          session={s}
                          repoName={repo.name}
                          active={s.id === activeSessionId}
                          working={s.working || s.id === streamingSessionId}
                          onOpen={() => onOpenSession?.(repo.id, s.id)}
                          onRename={title => onRenameSession?.(repo.id, s.id, title) ?? Promise.resolve()}
                          onDelete={() => onDeleteSession?.(repo.id, s.id) ?? Promise.resolve()}
                        />
                      </li>
                    ))}
                  </ul>
                )}
              </li>
            )
          })}
        </ul>
      </nav>

      <div className="space-y-2 border-t border-border px-3 py-3 text-xs">
        {configError ? (
          <p className="flex items-center gap-1.5 text-destructive" role="note" title={configError}>
            <AlertTriangle className="size-3.5 shrink-0" />
            <span>The Astonish configuration could not be read</span>
          </p>
        ) : !config ? (
          <p className="text-muted-foreground">Reading configuration…</p>
        ) : config.configured ? (
          <button type="button" className="block w-full truncate text-left text-muted-foreground hover:text-foreground" title={config.configFile}
            onClick={() => onOpenSettings?.('models')}>
            Model: <span className="text-foreground">{config.defaultProvider} · {config.defaultModel || 'default'}</span>
          </button>
        ) : (
          <div className="flex items-center gap-1.5 text-muted-foreground" role="note">
            <AlertTriangle className="size-3.5 shrink-0" />
            <span className="flex-1">No model configured</span>
            {onSetup && <Button size="sm" variant="outline" className="h-6 px-2 text-[11px]" onClick={onSetup}>Set up</Button>}
          </div>
        )}
        <Button variant="ghost" size="sm" className="w-full justify-start" aria-label="Settings" title="Settings (⌘,)" onClick={() => onOpenSettings?.()}>
          <Settings /> Settings
        </Button>
        <Button variant="outline" size="sm" className="w-full" disabled title="Available in a later version">
          <Cloud /> Connect to a platform…
        </Button>
      </div>
    </aside>
  )
}
