import { Cloud, FolderGit2, FolderInput, Loader2, MessageSquarePlus, Plus, RotateCcw, Workflow } from 'lucide-react'

import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'
import { ProjectStatusIcon, SessionRow, SkeletonRows } from '@/code/codeSidebarParts'
import { ICON_BUTTON, isPendingSession, ROW_ACTIVE, ROW_IDLE } from '@/code/codeSidebarStatus'
import type { CodeCloudData } from '@/code/useCodeCloud'
import SidebarGroupHeader from './SidebarGroupHeader'
import { CloudAccess, CloudView, filterCloud, type CloudAccessId, type CloudSelection } from './cloudSelection'
import { CODE_SIGN_IN_TEXT } from './studioRouter'

export interface CloudGroupProps {
  access: CloudAccessId
  /** The platform host, for the messages. */
  host: string
  /** The sidebar search (filters project names and session titles). */
  query: string
  data: CodeCloudData
  /** The open Cloud page; null when the main area shows a Local item. */
  selection: CloudSelection | null
  collapsed: boolean
  onToggle: () => void
  onSelect: (sel: CloudSelection) => void
  onNewProjectSession: (projectId: string) => void
  /** Sign in again (expired or missing scope). */
  onSignIn: () => void
  /** Sign in for the first time (signed out). */
  onConnect: () => void
}

const NOTE = 'mx-1 px-2 py-1.5 text-xs leading-relaxed text-muted-foreground'

/** The Cloud group of the desktop Code tab: the user's Code Cloud projects and sessions. */
export default function CloudGroup({
  access, host, query, data, selection, collapsed, onToggle, onSelect, onNewProjectSession, onSignIn, onConnect,
}: CloudGroupProps) {
  const available = access === CloudAccess.Available
  const searching = query.trim() !== ''
  const filtered = filterCloud(data.projects, data.sessions, query)
  const activeSession = selection?.view === CloudView.Session ? selection.id : undefined
  const activeProject = selection?.view === CloudView.Project ? selection.id : undefined
  const open = (id: string) => onSelect({ view: CloudView.Session, id })

  const menu = available && (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <button type="button" aria-label="New in Cloud" title="New in Cloud" className={ICON_BUTTON}>
          <Plus className="size-3.5" aria-hidden />
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-48">
        <DropdownMenuItem onSelect={() => onSelect({ view: CloudView.Home })}><MessageSquarePlus /> New session</DropdownMenuItem>
        <DropdownMenuItem onSelect={() => onSelect({ view: CloudView.Import })}><FolderInput /> Import repository</DropdownMenuItem>
        <DropdownMenuItem onSelect={() => onSelect({ view: CloudView.Processes })}><Workflow /> Process Studio</DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  )

  const body = () => {
    switch (access) {
      case CloudAccess.SignedOut:
        return (
          <button type="button" onClick={onConnect} className={cn('flex w-full items-center gap-2.5 rounded-lg border px-2.5 py-2 text-left text-[13px] leading-5 outline-none focus-visible:ring-2 focus-visible:ring-ring/50', ROW_IDLE)}>
            <Cloud className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
            <span className="min-w-0 flex-1 truncate">Sign in to use Code Cloud</span>
          </button>
        )
      case CloudAccess.Expired:
        return (
          <div className={NOTE}>
            <Button size="sm" variant="outline" onClick={onSignIn}>Sign in again to {host}</Button>
          </div>
        )
      case CloudAccess.SignInAgain:
        return (
          <div className={NOTE}>
            <p>{CODE_SIGN_IN_TEXT}</p>
            <Button size="sm" variant="outline" className="mt-1.5" onClick={onSignIn}>Sign in again</Button>
          </div>
        )
      case CloudAccess.NotOffered:
        return <p className={NOTE}>{host} does not offer Code Cloud to the desktop app yet</p>
    }
    const showProjectSkeleton = data.projectsLoading && data.projects.length === 0
    const showSkeleton = data.loading && data.sessions.length === 0
    return (
      <>
        {!searching && showProjectSkeleton && <SkeletonRows testId="cloud-projects-loading" />}
        {!searching && !showProjectSkeleton && data.projects.length === 0 && (
          <p className={NOTE}>No projects yet — publish a session or import a repository.</p>
        )}
        {filtered.projects.length > 0 && (
          <div className="space-y-0.5" role="list" aria-label="Cloud projects">
            {filtered.projects.map(({ project: p, sessions: nested }) => {
              const creating = data.sessions.some(s => s.projectId === p.id && isPendingSession(s))
              const canCreate = (p.currentEnv > 0 || !!p.cloneUrl) && !creating
              const active = p.id === activeProject
              return (
                <div role="listitem" key={p.id}>
                  <div className={cn('flex items-center rounded-lg border', active ? ROW_ACTIVE : ROW_IDLE)}>
                    <button
                      type="button"
                      onClick={() => onSelect({ view: CloudView.Project, id: p.id })}
                      aria-label={`project ${p.name} ${p.status}`}
                      aria-current={active ? 'page' : undefined}
                      className="flex min-w-0 flex-1 items-center gap-2.5 px-2.5 py-2 text-left outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
                    >
                      <span className="flex size-4 shrink-0 items-center justify-center"><ProjectStatusIcon project={p} /></span>
                      <FolderGit2 className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                      <span className="min-w-0 flex-1 truncate text-[13px] leading-5">{p.name}</span>
                    </button>
                    <button
                      type="button"
                      aria-label={`New session in ${p.name}`}
                      title={creating ? 'Starting a session…' : canCreate ? `New session in ${p.name}` : 'Available once the repository is created'}
                      disabled={!canCreate}
                      onClick={() => onNewProjectSession(p.id)}
                      className={cn(ICON_BUTTON, 'mr-1.5')}
                    >
                      {creating ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Plus className="size-3.5" aria-hidden />}
                    </button>
                  </div>
                  {nested.length > 0 && (
                    <div className="ml-4 space-y-0.5 border-l border-[color:var(--border-soft)] pl-1.5" role="list" aria-label={`${p.name} sessions`}>
                      {nested.map(s => (
                        <div role="listitem" key={s.id}>
                          <SessionRow session={s} active={s.id === activeSession} nested onClick={() => open(s.id)} />
                        </div>
                      ))}
                    </div>
                  )}
                </div>
              )
            })}
          </div>
        )}

        {(!searching || filtered.other.length > 0) && (
          <p className="px-2 pt-3 pb-1 text-[11px] font-medium text-muted-foreground">Other sessions</p>
        )}
        {!searching && showSkeleton && <SkeletonRows testId="cloud-sessions-loading" />}
        {!showSkeleton && data.listError && (
          <div className="mx-1 rounded-lg px-2 py-2 text-xs text-muted-foreground">
            <p>Couldn't load sessions.</p>
            <button type="button" onClick={data.retryList} className="mt-1 inline-flex items-center gap-1 font-medium text-foreground hover:underline">
              <RotateCcw className="size-3" aria-hidden />
              Retry
            </button>
          </div>
        )}
        {!searching && !showSkeleton && !data.listError && filtered.other.length === 0 && (
          <div className={NOTE}>
            <p className="font-medium text-foreground">No sessions yet</p>
            <p>Describe something to build and Astonish spins up a container for it.</p>
          </div>
        )}
        {filtered.other.length > 0 && (
          <div className="space-y-0.5" role="list" aria-label="Other cloud sessions">
            {filtered.other.map(s => (
              <div role="listitem" key={s.id}>
                <SessionRow session={s} active={s.id === activeSession} onClick={() => open(s.id)} />
              </div>
            ))}
          </div>
        )}
      </>
    )
  }

  return (
    <section aria-label="Cloud">
      <SidebarGroupHeader
        label="Cloud"
        icon={<Cloud className="size-3.5" />}
        collapsed={collapsed}
        onToggle={onToggle}
        action={menu}
      />
      {!collapsed && body()}
    </section>
  )
}
