import { useCallback, useEffect, useRef, useState } from 'react'
import { ExternalLink, FolderGit2, GitBranch, Loader2, Lock, Plus, RotateCcw, Square, Trash2, X } from 'lucide-react'

import {
  CodeApiError, cancelCodeProject, createProjectSession, deleteCodeProject, getCodeProject,
  missingSecretsReason, retryCodeProject, startSetupStep,
  type CodeProject, type CodeProjectSecrets, type CodeSession, type CodeSetupStepId,
} from '@/api/code'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { buildPath } from '@/hooks/useHashRouter'
import EnvVersionsCard from './EnvVersionsCard'
import ProjectProcessSettings from './ProjectProcessSettings'
import ProjectResources from './ProjectResources'
import ProjectSecrets, { PROJECT_SECRETS_ANCHOR } from './ProjectSecrets'
import PublishPipeline from './PublishPipeline'
import SetupSteps from './SetupSteps'
import { safeHttpUrl } from './safeUrl'
import { setPendingTurn } from './pendingTurn'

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

/** Project page: repo header, setup steps, environment pipeline, env versions and sessions. */
export default function ProjectView({ projectId, onNavigate, sessions = [], onChanged }: ProjectViewProps) {
  const [load, setLoad] = useState<Load>({ kind: 'loading' })
  const [retrying, setRetrying] = useState(false)
  const [creating, setCreating] = useState(false)
  const [busy, setBusy] = useState<null | 'cancel' | 'delete'>(null)
  const [startingStep, setStartingStep] = useState<CodeSetupStepId | null>(null)
  const [confirmDelete, setConfirmDelete] = useState(false)
  const [actionError, setActionError] = useState<string | null>(null)
  // Required secrets the caller is missing (from the Secrets card or a 412).
  const [missingSecrets, setMissingSecrets] = useState<string[]>([])
  const alive = useRef(true)
  const onSecrets = useCallback((s: CodeProjectSecrets) => { if (alive.current) setMissingSecrets(s.missing) }, [])
  const errorText = (err: unknown): string => {
    if (err instanceof CodeApiError && err.missingSecrets?.length) {
      setMissingSecrets(err.missingSecrets)
      return missingSecretsReason(err.missingSecrets)
    }
    return err instanceof Error ? err.message : String(err)
  }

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

  const polling = load.kind === 'ready' && load.project.status === 'publishing'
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

  const startStep = async (step: CodeSetupStepId) => {
    setStartingStep(step)
    setActionError(null)
    try {
      const { session, kickoff } = await startSetupStep(projectId, step)
      setPendingTurn({ sessionId: session.id, text: kickoff, mode: 'normal', autoApprove: false })
      onChanged?.()
      onNavigate(buildPath('code', { sessionId: session.id }))
    } catch (err) {
      if (alive.current) setActionError(errorText(err))
    } finally {
      if (alive.current) setStartingStep(null)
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
      if (alive.current) setActionError(errorText(err))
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
  const canCreate = hasEnv || !!project.cloneUrl
  const secretsBlocked = missingSecrets.length > 0 ? missingSecretsReason(missingSecrets) : undefined
  const createBlocked = !canCreate ? 'Available once the repository is created' : secretsBlocked
  const hasPipeline = (project.steps ?? []).length > 0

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
              {hasEnv ? `Env v${project.currentEnv}` : project.status === 'publishing' ? 'building…' : 'no environment yet'}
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
          {project.repoUrl && (safeHttpUrl(project.repoUrl) ? (
            <a href={safeHttpUrl(project.repoUrl)} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1.5 text-sm text-muted-foreground hover:text-foreground hover:underline">
              <GitBranch className="size-3.5" aria-hidden />
              {project.repoOwner}/{project.repoName}
              <ExternalLink className="size-3" aria-hidden />
            </a>
          ) : (
            <span className="inline-flex items-center gap-1.5 text-sm text-muted-foreground">
              <GitBranch className="size-3.5" aria-hidden />
              {project.repoOwner}/{project.repoName}
            </span>
          ))}
        </header>

        <SetupSteps
          project={project}
          onStart={step => { void startStep(step) }}
          onOpenSession={id => onNavigate(buildPath('code', { sessionId: id }))}
          starting={startingStep}
          blockedReason={secretsBlocked}
          blockedTarget={PROJECT_SECRETS_ANCHOR}
        />
        {!hasPipeline && actionError && <p role="alert" className="text-sm text-destructive">{actionError}</p>}

        {hasPipeline && (
          <section className="space-y-3">
            <h2 className="text-[11px] font-semibold uppercase tracking-wide text-muted-foreground">Environment pipeline</h2>
            {project.reason && project.status === 'publishing' && (
              <p className="text-xs text-muted-foreground" data-testid="project-run-reason">Reason: {project.reason}</p>
            )}
            {project.pushError && project.status !== 'publishing' && project.pipeline !== 'environment' && (
              <p className="text-xs text-muted-foreground" data-testid="project-push-error">
                Not pushed to GitHub: {project.pushError}. The environment was built from the session's own commit.
              </p>
            )}
            <PublishPipeline project={project} onRetry={() => { void retry() }} retrying={retrying} />
            {actionError && <p role="alert" className="text-sm text-destructive">{actionError}</p>}
          </section>
        )}

        {project.behind && hasEnv && (
          <p className="rounded-lg border border-border bg-muted/40 px-3 py-2 text-xs text-muted-foreground" data-testid="project-behind" role="status">
            Default branch has moved since Env v{project.currentEnv}. New sessions use the latest code; save a new environment if dependencies changed.
          </p>
        )}

        <EnvVersionsCard project={project} />

        <ProjectResources
          project={project}
          onSaved={updated => { if (alive.current) setLoad({ kind: 'ready', project: updated }) }}
        />

        <ProjectProcessSettings
          project={project}
          onSaved={updated => { if (alive.current) setLoad({ kind: 'ready', project: updated }) }}
          onNavigate={onNavigate}
        />

        <ProjectSecrets projectId={project.id} onChange={onSecrets} />

        <section className="space-y-3">
          <div className="flex items-center justify-between">
            <h2 className="text-[11px] font-semibold uppercase tracking-wide text-muted-foreground">Sessions</h2>
            <Button size="sm" onClick={() => { void newSession() }} disabled={!!createBlocked || creating} title={createBlocked}>
              {creating ? <Loader2 className="animate-spin" aria-hidden /> : <Plus aria-hidden />}
              New session
            </Button>
          </div>
          {createBlocked && (
            <p className="text-xs text-muted-foreground" data-testid="project-create-blocked">
              {createBlocked}
              {secretsBlocked && canCreate && <> — <button type="button" className="font-medium text-primary hover:underline" onClick={() => document.getElementById(PROJECT_SECRETS_ANCHOR)?.scrollIntoView({ behavior: 'smooth' })}>Required secrets</button></>}
            </p>
          )}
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
