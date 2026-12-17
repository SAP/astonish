import { useCallback, useEffect, useRef, useState } from 'react'
import { ExternalLink, FolderGit2, GitBranch, GitPullRequest, Loader2, Lock, Plus, RefreshCw, RotateCcw, Square, Trash2, X } from 'lucide-react'

import {
  CodeApiError, cancelCodeProject, checkCodeProject, createProjectSession, deleteCodeProject, getCodeProject,
  rebuildCodeProject, retryCodeProject,
  type CodeProject, type CodeSession,
} from '@/api/code'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { buildPath } from '@/hooks/useHashRouter'
import EnvVersionsCard from './EnvVersionsCard'
import PublishPipeline from './PublishPipeline'

export interface ProjectViewProps {
  projectId: string
  onNavigate: (path: string) => void
  /** Known Code sessions, used to show titles for the project's sessions. */
  sessions?: CodeSession[]
  /** Called after the project changes (retry, new session) so lists refresh. */
  onChanged?: () => void
}

const POLL_MS = 3000

type Load =
  | { kind: 'loading' }
  | { kind: 'missing' }
  | { kind: 'error'; message: string }
  | { kind: 'ready'; project: CodeProject }

function isNotFound(err: unknown): boolean {
  if (err instanceof CodeApiError) return err.status === 404
  return err instanceof Error && /not found/i.test(err.message)
}

/** Project page: repo header, environment pipeline, env versions and sessions. */
export default function ProjectView({ projectId, onNavigate, sessions = [], onChanged }: ProjectViewProps) {
  const [load, setLoad] = useState<Load>({ kind: 'loading' })
  const [retrying, setRetrying] = useState(false)
  const [creating, setCreating] = useState(false)
  const [busy, setBusy] = useState<null | 'cancel' | 'delete' | 'check'>(null)
  const [confirmDelete, setConfirmDelete] = useState(false)
  const [actionError, setActionError] = useState<string | null>(null)
  const alive = useRef(true)

  useEffect(() => {
    alive.current = true
    return () => { alive.current = false }
  }, [])

  const fetchProject = useCallback(async () => {
    try {
      const project = await getCodeProject(projectId)
      if (alive.current) setLoad({ kind: 'ready', project })
    } catch (err) {
      if (!alive.current) return
      const message = err instanceof Error ? err.message : String(err)
      setLoad(isNotFound(err) ? { kind: 'missing' } : { kind: 'error', message })
    }
  }, [projectId])

  useEffect(() => {
    setLoad({ kind: 'loading' })
    void fetchProject()
  }, [fetchProject])

  const polling = load.kind === 'ready' && (load.project.status === 'publishing' || load.project.status === 'awaiting_merge')
  useEffect(() => {
    if (!polling) return
    const timer = window.setInterval(() => { void fetchProject() }, POLL_MS)
    return () => window.clearInterval(timer)
  }, [polling, fetchProject])

  const retry = async () => {
    setRetrying(true)
    setActionError(null)
    try {
      const project = await retryCodeProject(projectId)
      if (alive.current) setLoad({ kind: 'ready', project })
      onChanged?.()
    } catch (err) {
      if (alive.current) setActionError(err instanceof Error ? err.message : String(err))
    } finally {
      if (alive.current) setRetrying(false)
    }
  }

  const cancel = async () => {
    setBusy('cancel')
    setActionError(null)
    try {
      const project = await cancelCodeProject(projectId)
      if (alive.current) setLoad({ kind: 'ready', project })
      onChanged?.()
    } catch (err) {
      if (alive.current) setActionError(err instanceof Error ? err.message : String(err))
    } finally {
      if (alive.current) setBusy(null)
    }
  }

  const rebuild = async () => {
    // Errors propagate to EnvVersionsCard, which shows them inline.
    const project = await rebuildCodeProject(projectId)
    if (alive.current) setLoad({ kind: 'ready', project })
    onChanged?.()
  }

  const check = async () => {
    setBusy('check')
    setActionError(null)
    try {
      const project = await checkCodeProject(projectId)
      if (alive.current) setLoad({ kind: 'ready', project })
      onChanged?.()
    } catch (err) {
      if (alive.current) setActionError(err instanceof Error ? err.message : String(err))
    } finally {
      if (alive.current) setBusy(null)
    }
  }

  const remove = async () => {
    setBusy('delete')
    setActionError(null)
    try {
      await deleteCodeProject(projectId)
      onChanged?.()
      onNavigate(buildPath('code'))
    } catch (err) {
      if (alive.current) {
        setActionError(err instanceof Error ? err.message : String(err))
        setBusy(null)
        setConfirmDelete(false)
      }
    }
  }

  const newSession = async () => {
    setCreating(true)
    setActionError(null)
    try {
      const created = await createProjectSession(projectId)
      onChanged?.()
      onNavigate(buildPath('code', { sessionId: created.id }))
    } catch (err) {
      if (alive.current) setActionError(err instanceof Error ? err.message : String(err))
    } finally {
      if (alive.current) setCreating(false)
    }
  }

  if (load.kind === 'loading') {
    return (
      <div className="mx-auto w-full max-w-3xl space-y-3 px-6 py-8" data-testid="project-loading" aria-busy="true">
        <Skeleton className="h-6 w-60" />
        <Skeleton className="h-4 w-40" />
        <Skeleton className="h-64 w-full" />
      </div>
    )
  }
  if (load.kind === 'missing') {
    return (
      <div className="flex h-full flex-col items-center justify-center gap-2 px-6 text-center">
        <p className="text-sm font-medium text-foreground">Project not found</p>
        <p className="text-xs text-muted-foreground">It may have been deleted.</p>
      </div>
    )
  }
  if (load.kind === 'error') {
    return (
      <div className="flex h-full flex-col items-center justify-center gap-3 px-6 text-center" role="alert">
        <p className="text-sm font-medium text-foreground">Couldn't load the project</p>
        <p className="text-xs text-muted-foreground">{load.message}</p>
        <Button size="sm" variant="outline" onClick={() => { setLoad({ kind: 'loading' }); void fetchProject() }}>
          <RotateCcw aria-hidden /> Retry
        </Button>
      </div>
    )
  }

  const { project } = load
  const titles = new Map(sessions.map(s => [s.id, s.title]))
  const hasEnv = project.currentEnv > 0
  const awaitingMerge = project.status === 'awaiting_merge'
  const canCreate = hasEnv && !awaitingMerge
  const createBlocked = awaitingMerge
    ? 'Available after the onboarding PR is merged'
    : hasEnv ? undefined : 'Available after the first environment is proven'

  return (
    <div className="h-full min-h-0 overflow-y-auto">
      <div className="mx-auto w-full max-w-3xl space-y-6 px-6 py-8">
        <header className="space-y-2">
          <div className="flex flex-wrap items-center gap-2">
            <FolderGit2 className="size-5 text-primary" aria-hidden />
            <h1 className="text-xl font-semibold tracking-tight text-foreground">{project.name}</h1>
            <Badge variant="outline" className="text-muted-foreground">
              {project.private && <Lock aria-hidden />}
              {project.private ? 'Private' : 'Public'}
            </Badge>
            <Badge variant={hasEnv ? 'secondary' : 'outline'} data-testid="project-env-badge">
              {hasEnv ? `Env v${project.currentEnv}` : project.status === 'failed' ? 'no env' : awaitingMerge ? 'awaiting merge' : 'building…'}
            </Badge>
            <span className="text-xs text-muted-foreground" data-testid="project-source">
              {project.source === 'import' ? 'imported' : 'published from a session'}
            </span>
            <span className="ml-auto inline-flex items-center gap-1">
              {project.status === 'publishing' && (
                <Button size="sm" variant="outline" onClick={() => { void cancel() }} disabled={busy !== null}>
                  {busy === 'cancel' ? <Loader2 className="animate-spin" aria-hidden /> : <Square aria-hidden />}
                  Cancel pipeline
                </Button>
              )}
              {confirmDelete ? (
                <>
                  <Button size="sm" variant="destructive" onClick={() => { void remove() }} disabled={busy !== null}>
                    {busy === 'delete' ? <Loader2 className="animate-spin" aria-hidden /> : <Trash2 aria-hidden />}
                    Delete project
                  </Button>
                  <Button size="sm" variant="ghost" aria-label="Cancel delete" onClick={() => setConfirmDelete(false)} disabled={busy !== null}>
                    <X aria-hidden />
                  </Button>
                </>
              ) : (
                <Button size="sm" variant="ghost" aria-label="Delete project" title="Delete project" onClick={() => setConfirmDelete(true)} disabled={busy !== null}>
                  <Trash2 aria-hidden />
                </Button>
              )}
            </span>
          </div>
          {confirmDelete && (
            <p className="text-xs text-muted-foreground" data-testid="project-delete-note">
              {project.status === 'publishing' ? 'The running pipeline is stopped first. ' : ''}
              Removes the project and its environment versions from Astonish. The GitHub repository is not deleted, and the origin session becomes a standalone session.
            </p>
          )}
          {project.repoUrl && (
            <a href={project.repoUrl} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1.5 text-sm text-muted-foreground hover:text-foreground hover:underline">
              <GitBranch className="size-3.5" aria-hidden />
              {project.repoOwner}/{project.repoName}
              <ExternalLink className="size-3" aria-hidden />
            </a>
          )}
        </header>

        <section className="space-y-3">
          <h2 className="text-[11px] font-semibold uppercase tracking-wide text-muted-foreground">Environment pipeline</h2>
          {awaitingMerge && (
            <div
              className="flex flex-wrap items-center gap-3 rounded-xl border border-[color:var(--warning)]/40 bg-[color:var(--warning)]/10 px-4 py-3 text-sm"
              data-testid="project-merge-gate"
              role="status"
            >
              <GitPullRequest className="size-4 shrink-0 text-[color:var(--warning)]" aria-hidden />
              <span className="min-w-0 flex-1 text-foreground">
                Merge the onboarding PR to finish setting up this project
                {project.pr && (
                  <>
                    {' '}
                    <a href={project.pr.url} target="_blank" rel="noopener noreferrer" className="font-medium text-primary hover:underline">
                      #{project.pr.number}
                    </a>
                  </>
                )}
              </span>
              <Button size="sm" variant="outline" onClick={() => { void check() }} disabled={busy !== null}>
                {busy === 'check' ? <Loader2 className="animate-spin" aria-hidden /> : <RefreshCw aria-hidden />}
                Check now
              </Button>
            </div>
          )}
          {project.reason && project.status === 'publishing' && (
            <p className="text-xs text-muted-foreground" data-testid="project-run-reason">Reason: {project.reason}</p>
          )}
          <PublishPipeline project={project} onRetry={() => { void retry() }} retrying={retrying} />
          {actionError && <p role="alert" className="text-sm text-destructive">{actionError}</p>}
        </section>

        <EnvVersionsCard project={project} onRebuild={rebuild} />

        <section className="space-y-3">
          <div className="flex items-center justify-between">
            <h2 className="text-[11px] font-semibold uppercase tracking-wide text-muted-foreground">Sessions</h2>
            <Button size="sm" onClick={() => { void newSession() }} disabled={!canCreate || creating} title={createBlocked}>
              {creating ? <Loader2 className="animate-spin" aria-hidden /> : <Plus aria-hidden />}
              New session
            </Button>
          </div>
          {createBlocked && <p className="text-xs text-muted-foreground">{createBlocked}</p>}
          {(project.sessions ?? []).length === 0 ? (
            <p className="text-xs text-muted-foreground">No sessions yet.</p>
          ) : (
            <ul className="space-y-1">
              {project.sessions.map(id => (
                <li key={id}>
                  <button
                    type="button"
                    onClick={() => onNavigate(buildPath('code', { sessionId: id }))}
                    className="flex w-full items-center gap-2 rounded-lg px-3 py-2 text-left text-sm text-foreground hover:bg-[color:var(--item-hover)]"
                  >
                    <span className="min-w-0 flex-1 truncate">{titles.get(id) || id}</span>
                    {id === project.originSessionId && <Badge variant="outline" className="text-muted-foreground">origin</Badge>}
                  </button>
                </li>
              ))}
            </ul>
          )}
        </section>
      </div>
    </div>
  )
}
