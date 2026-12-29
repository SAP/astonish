import { useCallback, useEffect, useRef, useState } from 'react'
import { Loader2 } from 'lucide-react'

import {
  CODE_CLOUD_APP, createCodeSession, createProjectSession, getCodeSession, listCodeProjects, listCodeSessions,
  type CodeProject, type CodeSession,
} from '@/api/code'
import { buildPath } from '@/hooks/useHashRouter'
import CodeHome, { type StartRequest } from './CodeHome'
import CodeSessionView from './CodeSessionView'
import CodeSidebar from './CodeSidebar'
import ImportProjectView from './ImportProjectView'
import ProjectView from './ProjectView'
import ProcessStudio from './ProcessStudio'
import { setPendingProcess, setPendingTurn } from './pendingTurn'
import { CodeMode, titleFrom } from './codeModes'

export interface CodeAppProps {
  theme: 'dark' | 'light'
  sessionId: string
  /** Project page route (#/code/p/:projectId); empty when not on a project. */
  projectId?: string
  /** Code sub-page ('import' for #/code/import, 'processes' for Process Studio); empty otherwise. */
  subView?: string
  /** Process Studio: the selected process id (#/code/processes/:id). */
  subKey?: string
  onNavigate: (path: string) => void
}

const POLL_MS = 5000
const PROJECT_POLL_MS = 3000

function needsPolling(sessions: CodeSession[]): boolean {
  return sessions.some(s => s.status === 'starting' || s.isRunning)
}

/** Shown while a deep-linked session loads, or when it no longer exists. */
export function CodeSessionPlaceholder({ session, missing }: { session?: CodeSession; missing?: boolean }) {
  if (missing) {
    return (
      <div className="flex h-full min-h-0 flex-col items-center justify-center gap-2 px-6 text-center">
        <p className="text-sm font-medium text-foreground">Session not found</p>
        <p className="text-xs text-muted-foreground">It may have been deleted. Start a new one from the sidebar.</p>
      </div>
    )
  }
  return (
    <div className="flex h-full min-h-0 flex-col items-center justify-center gap-3 px-6 text-center">
      <Loader2 className="size-5 animate-spin text-primary" aria-hidden />
      <div>
        <p className="text-sm font-medium text-foreground">{session?.title || 'Code session'}</p>
        <p className="mt-1 text-xs text-muted-foreground">Loading session…</p>
      </div>
    </div>
  )
}

export default function CodeApp({ theme, sessionId, projectId = '', subView = '', subKey = '', onNavigate }: CodeAppProps) {
  const [sessions, setSessions] = useState<CodeSession[]>([])
  const [projects, setProjects] = useState<CodeProject[]>([])
  const [projectsLoading, setProjectsLoading] = useState(true)
  const [loading, setLoading] = useState(true)
  const [listError, setListError] = useState<string | null>(null)
  const [starting, setStarting] = useState(false)
  const [startError, setStartError] = useState<string | null>(null)
  const [lastStart, setLastStart] = useState<StartRequest | null>(null)
  const mounted = useRef(true)

  useEffect(() => {
    mounted.current = true
    return () => { mounted.current = false }
  }, [])

  const refresh = useCallback(async () => {
    try {
      const next = await listCodeSessions()
      if (!mounted.current) return
      setSessions(prev => {
        // Keep optimistic rows that the server does not know about yet.
        const optimistic = prev.filter(p => p.id.startsWith('pending-') && !next.some(n => n.id === p.id))
        return [...optimistic, ...next]
      })
      setListError(null)
    } catch (err) {
      if (mounted.current) setListError(err instanceof Error ? err.message : String(err))
    } finally {
      if (mounted.current) setLoading(false)
    }
  }, [])

  const refreshProjects = useCallback(async () => {
    try {
      const next = await listCodeProjects()
      if (mounted.current) setProjects(next)
    } catch {
      // Projects are optional (personal installs without a team store); keep the last list.
    } finally {
      if (mounted.current) setProjectsLoading(false)
    }
  }, [])

  const refreshAll = useCallback(() => {
    void refresh()
    void refreshProjects()
  }, [refresh, refreshProjects])

  useEffect(() => { void refresh() }, [refresh])
  useEffect(() => { void refreshProjects() }, [refreshProjects])
  useEffect(() => {
    if (projectId) void refreshProjects()
  }, [projectId, refreshProjects])

  const projectsPublishing = projects.some(p => p.status === 'publishing')
  useEffect(() => {
    if (!projectsPublishing) return
    const timer = window.setInterval(() => { void refreshProjects() }, PROJECT_POLL_MS)
    return () => window.clearInterval(timer)
  }, [projectsPublishing, refreshProjects])

  // Refresh when the active session changes (new session, deep link).
  useEffect(() => {
    if (sessionId) void refresh()
  }, [sessionId, refresh])

  const polling = needsPolling(sessions)
  useEffect(() => {
    if (!polling) return
    const timer = window.setInterval(() => { void refresh() }, POLL_MS)
    return () => window.clearInterval(timer)
  }, [polling, refresh])

  const start = useCallback(async (request: StartRequest) => {
    setLastStart(request)
    setStarting(true)
    setStartError(null)
    const title = titleFrom(request.text)
    const now = new Date().toISOString()
    const optimisticId = `pending-${Date.now()}`
    setSessions(prev => [{ id: optimisticId, title, status: 'starting', createdAt: now, updatedAt: now, ...(request.projectId ? { projectId: request.projectId } : {}) }, ...prev])
    try {
      const created = request.projectId
        ? await createProjectSession(request.projectId, title)
        : await createCodeSession(title)
      if (!mounted.current) return
      if (request.projectId) void refreshProjects()
      if (request.mode === CodeMode.Factory) {
        setPendingProcess({ sessionId: created.id, request: request.text, ...(request.track ? { track: request.track } : {}), ...(request.packId ? { packId: request.packId } : {}) })
      } else {
        setPendingTurn({ sessionId: created.id, text: request.text, mode: request.mode, autoApprove: request.autoApprove })
      }
      setSessions(prev => [created, ...prev.filter(s => s.id !== optimisticId && s.id !== created.id)])
      onNavigate(buildPath('code', { sessionId: created.id }))
    } catch (err) {
      if (!mounted.current) return
      setSessions(prev => prev.filter(s => s.id !== optimisticId))
      setStartError(err instanceof Error ? err.message : String(err))
    } finally {
      if (mounted.current) setStarting(false)
    }
  }, [onNavigate, refreshProjects])

  const newProjectSession = useCallback(async (id: string) => {
    // Show the session in the sidebar right away; the server returns a
    // "starting" session and the session view shows its startup steps.
    const now = new Date().toISOString()
    const optimisticId = `pending-${Date.now()}`
    const name = projects.find(p => p.id === id)?.name ?? 'New session'
    setSessions(prev => [{ id: optimisticId, title: name, status: 'starting', projectId: id, createdAt: now, updatedAt: now }, ...prev])
    try {
      const created = await createProjectSession(id)
      if (!mounted.current) return
      setSessions(prev => [created, ...prev.filter(s => s.id !== created.id && s.id !== optimisticId)])
      refreshAll()
      onNavigate(buildPath('code', { sessionId: created.id }))
    } catch (err) {
      if (!mounted.current) return
      setSessions(prev => prev.filter(s => s.id !== optimisticId))
      setListError(err instanceof Error ? err.message : String(err))
    }
  }, [onNavigate, refreshAll, projects])

  const listed = sessions.find(s => s.id === sessionId)
  const [direct, setDirect] = useState<{ id: string; session?: CodeSession; missing?: boolean } | null>(null)
  useEffect(() => {
    if (!sessionId || listed || loading) return
    let cancelled = false
    getCodeSession(sessionId)
      .then(s => { if (!cancelled) setDirect({ id: sessionId, session: s }) })
      .catch(() => { if (!cancelled) setDirect({ id: sessionId, missing: true }) })
    return () => { cancelled = true }
  }, [sessionId, listed, loading])
  const activeSession = listed ?? (direct?.id === sessionId ? direct.session : undefined)
  const missing = !listed && direct?.id === sessionId && !!direct.missing

  return (
    <div className="flex h-full min-h-0 flex-1 bg-background" data-app={CODE_CLOUD_APP} data-mode={theme}>
      <CodeSidebar
        sessions={sessions}
        loading={loading}
        error={listError}
        activeId={sessionId}
        onNavigate={onNavigate}
        onRetry={() => { setLoading(true); void refresh() }}
        projects={projects}
        projectsLoading={projectsLoading}
        activeProjectId={projectId}
        activeView={!sessionId && !projectId && subView === 'processes' ? 'processes' : undefined}
        onNewProjectSession={id => { void newProjectSession(id) }}
      />
      <main className="flex min-w-0 flex-1 flex-col min-h-0">
        {sessionId ? (
          activeSession ? (
            <CodeSessionView
              key={sessionId}
              session={activeSession}
              theme={theme}
              onChanged={refreshAll}
              onNavigate={onNavigate}
            />
          ) : (
            <CodeSessionPlaceholder key={sessionId} missing={missing} />
          )
        ) : projectId ? (
          <ProjectView
            key={projectId}
            projectId={projectId}
            sessions={sessions}
            onNavigate={onNavigate}
            onChanged={refreshAll}
          />
        ) : subView === 'import' ? (
          <ImportProjectView onNavigate={onNavigate} onChanged={() => { void refreshProjects() }} />
        ) : subView === 'processes' ? (
          <ProcessStudio packId={subKey} onNavigate={onNavigate} />
        ) : (
          <CodeHome
            onStart={req => { void start(req) }}
            starting={starting}
            error={startError}
            onRetry={lastStart ? () => { void start(lastStart) } : undefined}
            onDismissError={() => setStartError(null)}
            projects={projects}
            onImport={() => onNavigate(buildPath('code', { subView: 'import' }))}
          />
        )}
      </main>
    </div>
  )
}
