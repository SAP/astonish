import { useCallback, useEffect, useState } from 'react'

import { codeStepLabel, completeSetupStep, getCodeProject, type CodeProject, type CodeSetupStep } from '@/api/code'

const POLL_MS = 3000

export interface SetupStepState {
  project: CodeProject | null
  /** The setup step this session works on (undefined for ordinary sessions). */
  step?: CodeSetupStep
  /** An environment save of this project is running. */
  saving: boolean
  /** Label of the running save ("Building Env v2 — Prove in a fresh container"). */
  savingLabel: string
  /** The failed step of the last environment save, with its error. */
  failure?: { label: string; error: string }
  /** Why the step is not done yet (Mark step done) or the step's note. */
  note: string | null
  error: string | null
  busy: boolean
  markDone: () => Promise<void>
  /** Call with the project returned by Save as environment. */
  onSaved: (next: CodeProject) => void
}

/**
 * The project's setup-step and environment-save state for a session: which
 * step it works on, a running save (polled until it ends) and its failure.
 */
export default function useSetupStep(projectId: string | undefined, sessionId: string, refreshSignal: number): SetupStepState {
  const [project, setProject] = useState<CodeProject | null>(null)
  const [busy, setBusy] = useState(false)
  const [message, setMessage] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [savedEnv, setSavedEnv] = useState<number | null>(null)

  useEffect(() => {
    if (!projectId) return
    let alive = true
    getCodeProject(projectId).then(p => { if (alive) setProject(p) }).catch(() => { /* optional */ })
    return () => { alive = false }
  }, [projectId, refreshSignal])

  const envRun = project?.pipeline === 'environment' && (project?.steps.length ?? 0) > 0
  const saving = !!envRun && project?.status === 'publishing'
  useEffect(() => {
    if (!saving || !projectId) return
    const timer = window.setInterval(() => {
      getCodeProject(projectId).then(setProject).catch(() => { /* keep last state */ })
    }, POLL_MS)
    return () => window.clearInterval(timer)
  }, [saving, projectId])

  const step = project?.setup?.steps.find(s => s.sessionId === sessionId)

  const markDone = useCallback(async () => {
    if (!projectId || !step) return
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
  }, [projectId, step, sessionId])

  const onSaved = useCallback((next: CodeProject) => {
    const env = Math.max(next.currentEnv, ...(next.envs ?? []).filter(v => v.status !== 'building').map(v => v.version)) + 1
    setProject(next)
    setSavedEnv(env)
    setError(null)
    setMessage(null)
  }, [])

  const runningStep = saving ? project?.steps.find(s => s.status === 'running') : undefined
  const savingLabel = (savedEnv ? `Saving snapshot · building Env v${savedEnv}` : 'Saving environment') +
    (runningStep ? ` — ${codeStepLabel(runningStep.id)}` : '…')
  const failedStep = envRun && project?.status === 'failed' ? project.steps.find(s => s.status === 'failed') : undefined
  const failure = failedStep ? { label: codeStepLabel(failedStep.id), error: failedStep.error || 'see the project page' } : undefined
  const done = step?.status === 'done'
  const note = !done && !failure ? (message || step?.note || null) : null

  return { project, step, saving, savingLabel, failure, note, error, busy, markDone, onSaved }
}
