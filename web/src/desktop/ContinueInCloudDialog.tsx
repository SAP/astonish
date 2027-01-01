import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { AlertCircle, Cloud, Loader2 } from 'lucide-react'

import { createProjectSession, type CodeProject } from '@/api/code'
import { setPendingDraft } from '@/code/pendingTurn'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { handoffBranchName } from './cloudMatch'
import { handoffPush, handoffSummary, type LocalSession, type Repository } from './localEngine'
import { localGitSource } from './localWorkbench'

/** Steps of the Continue in Cloud dialog. */
export const HandoffStep = {
  Confirm: 'confirm',
  Pushing: 'pushing',
  Summarizing: 'summarizing',
  Starting: 'starting',
  Failed: 'failed',
} as const
export type HandoffStepId = typeof HandoffStep[keyof typeof HandoffStep]

/** The step a failure happened at (what Retry repeats). */
export const FailedAt = {
  Push: 'push',
  Summary: 'summary',
  Start: 'start',
} as const
export type FailedAtId = typeof FailedAt[keyof typeof FailedAt]

const STEP_TEXT: Partial<Record<HandoffStepId, string>> = {
  [HandoffStep.Pushing]: 'Pushing your work…',
  [HandoffStep.Summarizing]: 'Writing a summary…',
  [HandoffStep.Starting]: 'Starting the Cloud session…',
}

export const UNCOMMITTED_TEXT = 'Uncommitted changes will be committed first'

/** The composer text of the new Cloud session (never sent automatically). */
export function handoffDraft(summary: string, branch: string): string {
  const s = summary.trim()
  return s ? `${s}\n\nContinue from branch \`${branch}\`.` : `Continue the work on branch \`${branch}\`.`
}

export interface ContinueInCloudDialogProps {
  open: boolean
  repository: Repository
  session: LocalSession
  project: CodeProject
  onClose: () => void
  /** The Cloud session started; its composer holds the draft. */
  onStarted: (sessionId: string) => void
}

/**
 * Carries a local session's work to Code Cloud: commits and pushes HEAD to an
 * astonish/… branch with the user's git, asks the local model for a handoff
 * summary (optional), then starts a Cloud session on that branch with the
 * summary waiting in its composer.
 */
export default function ContinueInCloudDialog({ open, repository, session, project, onClose, onStarted }: ContinueInCloudDialogProps) {
  const [step, setStep] = useState<HandoffStepId>(HandoffStep.Confirm)
  const [failedAt, setFailedAt] = useState<FailedAtId>(FailedAt.Push)
  const [error, setError] = useState('')
  const [withSummary, setWithSummary] = useState(true)
  const [dirty, setDirty] = useState(false)
  const branch = useMemo(() => handoffBranchName(session.title, session.id), [session.title, session.id])
  const summary = useRef('')
  const runId = useRef(0)

  useEffect(() => {
    if (!open) return
    setStep(HandoffStep.Confirm)
    setError('')
    summary.current = ''
    let cancelled = false
    localGitSource(repository.id).changes(session.id)
      .then(c => { if (!cancelled) setDirty(!!c.repo && c.changes.length > 0) })
      .catch(() => { if (!cancelled) setDirty(false) /* unknown: no note */ })
    return () => { cancelled = true; runId.current++ }
  }, [open, repository.id, session.id])

  const run = useCallback(async (from: FailedAtId, summarize: boolean) => {
    const id = ++runId.current
    const live = () => id === runId.current
    let at: FailedAtId = from
    setError('')
    try {
      if (at === FailedAt.Push) {
        setStep(HandoffStep.Pushing)
        await handoffPush(repository.id, session.id, branch)
        if (!live()) return
        at = FailedAt.Summary
      }
      if (at === FailedAt.Summary) {
        if (summarize) {
          setStep(HandoffStep.Summarizing)
          summary.current = await handoffSummary(repository.id, session.id, branch)
          if (!live()) return
        } else {
          summary.current = ''
        }
        at = FailedAt.Start
      }
      setStep(HandoffStep.Starting)
      const created = await createProjectSession(project.id, session.title || 'Continued session', { branch })
      if (!live()) return
      setPendingDraft(created.id, handoffDraft(summary.current, branch))
      onStarted(created.id)
    } catch (err) {
      if (!live()) return
      setFailedAt(at)
      setError(err instanceof Error ? err.message : String(err))
      setStep(HandoffStep.Failed)
    }
  }, [repository.id, session.id, session.title, project.id, branch, onStarted])

  const working = step === HandoffStep.Pushing || step === HandoffStep.Summarizing || step === HandoffStep.Starting
  const close = () => { if (!working) onClose() }
  const title = session.title || 'this session'

  let body: React.ReactNode
  let actions: React.ReactNode
  if (step === HandoffStep.Confirm) {
    body = (
      <div className="space-y-3 text-sm text-foreground">
        <dl className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1 text-xs">
          <dt className="text-muted-foreground">Project</dt>
          <dd className="min-w-0 truncate">{project.name} <span className="text-muted-foreground">({project.repoOwner}/{project.repoName})</span></dd>
          <dt className="text-muted-foreground">Branch</dt>
          <dd className="min-w-0 truncate"><code>{branch}</code></dd>
        </dl>
        {dirty && <p role="note" className="text-xs text-muted-foreground">{UNCOMMITTED_TEXT}</p>}
        <label className="flex items-center gap-2 text-sm">
          <input type="checkbox" checked={withSummary} onChange={e => setWithSummary(e.target.checked)} />
          Include a summary of this session
        </label>
      </div>
    )
    actions = (
      <>
        <Button variant="outline" onClick={close}>Cancel</Button>
        <Button onClick={() => { void run(FailedAt.Push, withSummary) }}>Continue</Button>
      </>
    )
  } else if (working) {
    body = (
      <p role="status" className="flex items-center gap-2 text-sm text-muted-foreground">
        <Loader2 className="size-4 animate-spin text-primary" aria-hidden /> {STEP_TEXT[step]}
      </p>
    )
    actions = <Button variant="outline" disabled>Cancel</Button>
  } else {
    body = (
      <p role="alert" className="flex items-start gap-2 text-sm text-destructive">
        <AlertCircle className="mt-0.5 size-4 shrink-0" aria-hidden /> <span className="whitespace-pre-wrap break-words">{error}</span>
      </p>
    )
    actions = (
      <>
        <Button variant="outline" onClick={close}>Cancel</Button>
        {failedAt === FailedAt.Summary && (
          <Button variant="outline" onClick={() => { void run(FailedAt.Summary, false) }}>Continue without summary</Button>
        )}
        <Button onClick={() => { void run(failedAt, failedAt === FailedAt.Summary ? true : withSummary) }}>Retry</Button>
      </>
    )
  }

  return (
    <Dialog open={open} onOpenChange={o => { if (!o) close() }}>
      <DialogContent showCloseButton={!working} onEscapeKeyDown={e => { if (working) e.preventDefault() }} onInteractOutside={e => { if (working) e.preventDefault() }}>
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2"><Cloud className="size-4" aria-hidden /> Continue {title} in Code Cloud</DialogTitle>
          <DialogDescription>Push this session's work and start a Cloud session on it. This session stays as it is.</DialogDescription>
        </DialogHeader>
        <div data-testid="handoff-step" data-step={step} data-failed-at={step === HandoffStep.Failed ? failedAt : undefined}>{body}</div>
        <DialogFooter>{actions}</DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
