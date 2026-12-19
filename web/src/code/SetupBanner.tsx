import { useEffect, useState } from 'react'
import { AlertCircle, Check, ExternalLink, GitBranch, Loader2, Rocket } from 'lucide-react'

import {
  codeStepLabel, completeSetupStep, getCodeProject,
  type CodeProject, type CodeSetupStep,
} from '@/api/code'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { buildPath } from '@/hooks/useHashRouter'
import SaveEnvironmentDialog from './SaveEnvironmentDialog'

export interface SetupBannerProps {
  sessionId: string
  projectId: string
  /** Changes after each agent turn so the step status is reloaded. */
  refreshSignal: number
  /** The agent is working: saving would race its edits. */
  streaming: boolean
}

const STATUS_LABEL: Record<CodeSetupStep['status'], string> = {
  pending: 'Not started',
  in_progress: 'In progress',
  done: 'Done',
}

const POLL_MS = 3000

/** Shows which setup step a session works on, with its completion action. */
export default function SetupBanner({ sessionId, projectId, refreshSignal, streaming }: SetupBannerProps) {
  const [project, setProject] = useState<CodeProject | null>(null)
  const [busy, setBusy] = useState(false)
  const [message, setMessage] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)
  // Env version the last Save in this banner is building.
  const [savedEnv, setSavedEnv] = useState<number | null>(null)
  const [dialogOpen, setDialogOpen] = useState(false)

  useEffect(() => {
    let alive = true
    getCodeProject(projectId).then(p => { if (alive) setProject(p) }).catch(() => { /* banner is optional */ })
    return () => { alive = false }
  }, [projectId, refreshSignal])

  // Follow a running save until the pipeline finishes.
  const building = project?.status === 'publishing'
  useEffect(() => {
    if (!building) return
    const timer = window.setInterval(() => {
      getCodeProject(projectId).then(setProject).catch(() => { /* keep last state */ })
    }, POLL_MS)
    return () => window.clearInterval(timer)
  }, [building, projectId])

  const step = project?.setup?.steps.find(s => s.sessionId === sessionId)
  if (!project || !step) return null
  const savesEnv = step.id === 'environment'
  const done = step.status === 'done'
  // Pipeline state only concerns this banner when it is an environment run.
  const envRun = project.pipeline === 'environment' && project.steps.length > 0
  const running = envRun && project.status === 'publishing'
  const failedStep = envRun && project.status === 'failed' ? project.steps.find(s => s.status === 'failed') : undefined
  const runningStep = running ? project.steps.find(s => s.status === 'running') : undefined
  // Only the understand step works on a branch with a pull request; older
  // environment rows may still carry theirs.
  const prUrl = step.prUrl
  const prNumber = step.prNumber

  const onSaved = (next: CodeProject) => {
    const env = Math.max(next.currentEnv, ...(next.envs ?? []).filter(v => v.status !== 'building').map(v => v.version)) + 1
    setProject(next)
    setSavedEnv(env)
    setError(null)
    setMessage(null)
  }

  const markDone = async () => {
    setBusy(true)
    setError(null)
    setMessage(null)
    try {
      const res = await completeSetupStep(projectId, step.id, sessionId)
      setProject(res.project)
      if (!res.done) setMessage(res.message)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="space-y-1 border-b border-border bg-primary/5 px-4 py-2 text-xs" data-testid="setup-banner" role="status">
      <div className="flex flex-wrap items-center gap-3">
        <span className="font-medium text-foreground">Setup step: {step.title}</span>
        <Badge variant={done ? 'secondary' : 'outline'}>{STATUS_LABEL[step.status]}</Badge>
        {step.branch && (
          <span className="inline-flex items-center gap-1 font-mono text-muted-foreground" data-testid="setup-banner-branch">
            <GitBranch className="size-3" aria-hidden /> {step.branch}
          </span>
        )}
        {prUrl && (
          <a href={prUrl} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1 font-medium text-primary hover:underline" data-testid="setup-banner-pr">
            Pull request{prNumber ? ` #${prNumber}` : ''} <ExternalLink className="size-3" aria-hidden />
          </a>
        )}
        <span className="ml-auto inline-flex items-center gap-1">
          {running ? (
            <span className="inline-flex items-center gap-1 text-muted-foreground" data-testid="setup-banner-building">
              <Loader2 className="size-3.5 animate-spin" aria-hidden />
              {savedEnv ? `Saving snapshot · building Env v${savedEnv}` : 'Saving environment'}
              {runningStep ? ` — ${codeStepLabel(runningStep.id)}` : '…'}
            </span>
          ) : savesEnv ? (
            <Button size="sm" variant={done ? 'ghost' : 'outline'} onClick={() => setDialogOpen(true)} disabled={busy || streaming} title={streaming ? 'Wait for the agent to finish' : 'Save a snapshot of this session as the project environment'}>
              <Rocket className="size-3.5" aria-hidden />
              {done ? 'Save again' : 'Save as environment'}
            </Button>
          ) : done ? (
            <span className="inline-flex items-center gap-1 text-[color:var(--success)]"><Check className="size-3.5" aria-hidden /> Done</span>
          ) : (
            <Button size="sm" variant="outline" onClick={() => { void markDone() }} disabled={busy || streaming} title={streaming ? 'Wait for the agent to finish' : undefined}>
              {busy ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Check className="size-3.5" aria-hidden />}
              Mark step done
            </Button>
          )}
        </span>
      </div>
      {failedStep && (
        <p className="flex items-start gap-1.5 text-destructive" role="alert" data-testid="setup-banner-failed">
          <AlertCircle className="mt-0.5 size-3.5 shrink-0" aria-hidden />
          <span>
            {codeStepLabel(failedStep.id)} failed: {failedStep.error || 'see the project page'}.{' '}
            <a href={`#${buildPath('code', { projectId })}`} className="font-medium underline">Details</a>
          </span>
        </p>
      )}
      {(message || step.note) && !done && !failedStep && (
        <p className="text-muted-foreground" data-testid="setup-banner-note">{message || step.note}</p>
      )}
      {error && <p className="text-destructive" role="alert">{error}</p>}
      {dialogOpen && (
        <SaveEnvironmentDialog projectId={projectId} sessionId={sessionId} open={dialogOpen} onOpenChange={setDialogOpen} onSaved={onSaved} />
      )}
    </div>
  )
}
