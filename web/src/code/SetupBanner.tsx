import { useEffect, useState } from 'react'
import { Check, Loader2, Rocket } from 'lucide-react'

import {
  completeSetupStep, getCodeProject, saveEnvironment,
  type CodeProject, type CodeSetupStep,
} from '@/api/code'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { buildPath } from '@/hooks/useHashRouter'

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

/** Shows which setup step a session works on, with its completion action. */
export default function SetupBanner({ sessionId, projectId, refreshSignal, streaming }: SetupBannerProps) {
  const [project, setProject] = useState<CodeProject | null>(null)
  const [busy, setBusy] = useState(false)
  const [message, setMessage] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [saved, setSaved] = useState(false)

  useEffect(() => {
    let alive = true
    getCodeProject(projectId).then(p => { if (alive) setProject(p) }).catch(() => { /* banner is optional */ })
    return () => { alive = false }
  }, [projectId, refreshSignal])

  const step = project?.setup?.steps.find(s => s.sessionId === sessionId)
  if (!project || !step) return null
  const savesEnv = step.id === 'environment' || step.id === 'checks'
  const done = step.status === 'done'

  const save = async () => {
    setBusy(true)
    setError(null)
    setMessage(null)
    try {
      setProject(await saveEnvironment(projectId, sessionId))
      setSaved(true)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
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
    <div className="flex flex-wrap items-center gap-3 border-b border-border bg-primary/5 px-4 py-2 text-xs" data-testid="setup-banner" role="status">
      <span className="font-medium text-foreground">Setup step: {step.title}</span>
      <Badge variant={done ? 'secondary' : 'outline'}>{STATUS_LABEL[step.status]}</Badge>
      {(message || step.note) && !done && <span className="min-w-0 flex-1 truncate text-muted-foreground" data-testid="setup-banner-note">{message || step.note}</span>}
      {saved && (
        <span className="text-muted-foreground">
          Building environment… see the{' '}
          <a href={`#${buildPath('code', { projectId })}`} className="font-medium text-primary hover:underline">project page</a>
        </span>
      )}
      {error && <span className="text-destructive" role="alert">{error}</span>}
      <span className="ml-auto inline-flex items-center gap-1">
        {done ? (
          <span className="inline-flex items-center gap-1 text-[color:var(--success)]"><Check className="size-3.5" aria-hidden /> Done</span>
        ) : savesEnv ? (
          <Button size="sm" variant="outline" onClick={() => { void save() }} disabled={busy || streaming} title={streaming ? 'Wait for the agent to finish' : undefined}>
            {busy ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Rocket className="size-3.5" aria-hidden />}
            Save as environment
          </Button>
        ) : (
          <Button size="sm" variant="outline" onClick={() => { void markDone() }} disabled={busy || streaming} title={streaming ? 'Wait for the agent to finish' : undefined}>
            {busy ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Check className="size-3.5" aria-hidden />}
            Mark step done
          </Button>
        )}
      </span>
    </div>
  )
}
