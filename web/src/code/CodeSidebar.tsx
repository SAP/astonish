import { Code2, FolderGit2, Loader2, Plus, RotateCcw, Workflow } from 'lucide-react'
import type { ReactNode } from 'react'

import { Badge } from '@/components/ui/badge'
import { cn } from '@/lib/utils'
import type { CodeProject, CodeSession } from '@/api/code'
import { buildPath } from '@/hooks/useHashRouter'
import { ProjectStatusIcon, SessionRow, SkeletonRows } from './codeSidebarParts'
import { isPendingSession, ROW_ACTIVE, ROW_IDLE } from './codeSidebarStatus'

export interface CodeSidebarProps {
  sessions: CodeSession[]
  loading: boolean
  error?: string | null
  activeId: string
  onNavigate: (path: string) => void
  onRetry?: () => void
  projects?: CodeProject[]
  projectsLoading?: boolean
  activeProjectId?: string
  /** The Code page shown when it is not a session or project. */
  activeView?: 'processes'
  onNewProjectSession?: (projectId: string) => void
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

export default function CodeSidebar({
  sessions, loading, error, activeId, onNavigate, onRetry,
  projects = [], projectsLoading, activeProjectId, activeView, onNewProjectSession,
}: CodeSidebarProps) {
  const projectIds = new Set(projects.map(p => p.id))
  const standalone = sessions.filter(s => !s.projectId || !projectIds.has(s.projectId))
  const showSkeleton = loading && sessions.length === 0
  const showProjectSkeleton = !!projectsLoading && projects.length === 0
  const openSession = (id: string) => onNavigate(buildPath('code', { sessionId: id }))

  return (
    <aside
      aria-label="Code sessions"
      className="flex w-64 shrink-0 flex-col min-h-0 border-r border-border bg-[color:var(--sidebar-background)]"
    >
      <div className="flex items-center gap-2.5 px-3 pt-3.5 pb-3">
        <span className="flex size-7 items-center justify-center rounded-lg bg-primary/15 text-primary">
          <Code2 className="size-4" aria-hidden />
        </span>
        <span className="min-w-0 flex-1 truncate text-sm font-semibold tracking-tight text-foreground">Astonish Code</span>
        <Badge variant="outline" className="border-[color:var(--border-soft)] text-[10px] font-medium text-muted-foreground">Cloud</Badge>
      </div>

      <div className="min-h-0 flex-1 overflow-y-auto px-2 pb-3">
        <button
          type="button"
          aria-label="Process Studio"
          aria-current={activeView === 'processes' ? 'page' : undefined}
          title="Your team's Factory processes: roles, work, approvals and rules"
          onClick={() => onNavigate(buildPath('code', { subView: 'processes' }))}
          className={cn('mb-1 flex w-full items-center gap-2.5 rounded-lg border px-2.5 py-2 text-left text-[13px] leading-5 outline-none focus-visible:ring-2 focus-visible:ring-ring/50', activeView === 'processes' ? ROW_ACTIVE : ROW_IDLE)}
        >
          <Workflow className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
          <span className="min-w-0 flex-1 truncate">Process Studio</span>
        </button>
        <SectionHeader
          label="Projects"
          count={projects.length}
          action={(
            <button
              type="button"
              aria-label="Import repository"
              title="Import repository"
              onClick={() => onNavigate(buildPath('code', { subView: 'import' }))}
              className="inline-flex size-6 shrink-0 items-center justify-center rounded-md text-muted-foreground hover:bg-[color:var(--item-hover)] hover:text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
            >
              <Plus className="size-3.5" aria-hidden />
            </button>
          )}
        />
        {showProjectSkeleton && <SkeletonRows testId="code-projects-loading" />}
        {!showProjectSkeleton && projects.length === 0 && (
          <p className="mx-1 px-2 py-1.5 text-xs leading-relaxed text-muted-foreground">
            No projects yet — publish a session or import a repository.
          </p>
        )}
        {projects.length > 0 && (
          <div className="space-y-0.5" role="list" aria-label="Projects">
            {projects.map(p => {
              const nested = sessions.filter(s => s.projectId === p.id)
              const creating = nested.some(isPendingSession)
              const canCreate = (p.currentEnv > 0 || !!p.cloneUrl) && !creating
              const blockedTitle = 'Available once the repository is created'
              return (
                <div role="listitem" key={p.id}>
                  <div className={cn('flex items-center rounded-lg border', p.id === activeProjectId ? ROW_ACTIVE : ROW_IDLE)}>
                    <button
                      type="button"
                      onClick={() => onNavigate(buildPath('code', { projectId: p.id }))}
                      aria-label={`project ${p.name} ${p.status}`}
                      aria-current={p.id === activeProjectId ? 'page' : undefined}
                      className="flex min-w-0 flex-1 items-center gap-2.5 px-2.5 py-2 text-left outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
                    >
                      <span className="flex size-4 shrink-0 items-center justify-center"><ProjectStatusIcon project={p} /></span>
                      <FolderGit2 className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                      <span className="min-w-0 flex-1 truncate text-[13px] leading-5">{p.name}</span>
                    </button>
                    <button
                      type="button"
                      aria-label={`New session in ${p.name}`}
                      title={creating ? 'Starting a session…' : canCreate ? `New session in ${p.name}` : blockedTitle}
                      disabled={!canCreate}
                      onClick={() => onNewProjectSession?.(p.id)}
                      className="mr-1.5 inline-flex size-6 shrink-0 items-center justify-center rounded-md text-muted-foreground hover:bg-[color:var(--item-hover)] hover:text-foreground disabled:pointer-events-none disabled:opacity-40"
                    >
                      {creating ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Plus className="size-3.5" aria-hidden />}
                    </button>
                  </div>
                  {nested.length > 0 && (
                    <div className="ml-4 space-y-0.5 border-l border-[color:var(--border-soft)] pl-1.5" role="list" aria-label={`${p.name} sessions`}>
                      {nested.map(s => (
                        <div role="listitem" key={s.id}>
                          <SessionRow session={s} active={s.id === activeId} nested onClick={() => openSession(s.id)} />
                        </div>
                      ))}
                    </div>
                  )}
                </div>
              )
            })}
          </div>
        )}

        <SectionHeader
          label="Sessions"
          count={standalone.length}
          action={(
            <button
              type="button"
              aria-label="New session"
              title="New session"
              onClick={() => onNavigate(buildPath('code'))}
              className="inline-flex size-6 shrink-0 items-center justify-center rounded-md text-muted-foreground hover:bg-[color:var(--item-hover)] hover:text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
            >
              <Plus className="size-3.5" aria-hidden />
            </button>
          )}
        />
        {showSkeleton && <SkeletonRows testId="code-sessions-loading" />}

        {!showSkeleton && error && (
          <div className="mx-1 rounded-lg px-2 py-2 text-xs text-muted-foreground">
            <p>Couldn't load sessions.</p>
            {onRetry && (
              <button type="button" onClick={onRetry} className="mt-1 inline-flex items-center gap-1 font-medium text-foreground hover:underline">
                <RotateCcw className="size-3" aria-hidden />
                Retry
              </button>
            )}
          </div>
        )}

        {!showSkeleton && !error && standalone.length === 0 && (
          <div className="mx-1 rounded-xl border border-dashed border-border px-3 py-4 text-center">
            <p className="text-[13px] font-medium text-foreground">No sessions yet</p>
            <p className="mt-1 text-xs leading-relaxed text-muted-foreground">
              Describe something to build and Astonish spins up a container for it.
            </p>
          </div>
        )}

        {standalone.length > 0 && (
          <div className="space-y-0.5" role="list" aria-label="Sessions">
            {standalone.map(s => (
              <div role="listitem" key={s.id}>
                <SessionRow session={s} active={s.id === activeId} onClick={() => openSession(s.id)} />
              </div>
            ))}
          </div>
        )}
      </div>
    </aside>
  )
}
