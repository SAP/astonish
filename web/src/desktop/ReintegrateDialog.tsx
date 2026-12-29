import { useCallback, useEffect, useRef, useState } from 'react'
import { AlertCircle, CheckCircle2, GitMerge, Loader2 } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import {
  reintegrate, ReintegratePhase, ReintegrateSourceMovedError, ReintegrateStep, type Reintegration, type ReintegrateStepId,
} from './localEngine'

/** States of the Reintegrate dialog. */
export const ReintegrateState = {
  Preparing: 'preparing',
  Ready: 'ready',
  Finishing: 'finishing',
  StashPrompt: 'stashPrompt',
  WorkspaceConflicts: 'workspaceConflicts',
  PopConflicts: 'popConflicts',
  NoChanges: 'noChanges',
  Done: 'done',
  Error: 'error',
} as const
export type ReintegrateStateId = typeof ReintegrateState[keyof typeof ReintegrateState]

/** The turn sent when the user asks the agent to resolve workspace conflicts. */
export function resolveConflictsPrompt(files: string[]): string {
  return `Resolve the merge conflicts in: ${files.join(', ')}. Keep both sides' intent, then tell me when you are done.`
}

export interface ReintegrateDialogProps {
  open: boolean
  repoId: string
  sessionId: string
  /** Shown before the first answer arrives. */
  workspaceBranch?: string
  sourceBranch?: string
  onClose: () => void
  /** Sends a turn to the session (Ask the agent to resolve). */
  onAskAgent: (text: string) => void
  /** Called after a successful reintegration (refresh Git). */
  onDone?: () => void
}

interface Last { step: ReintegrateStepId; allowStash: boolean; tip: string }

/**
 * Brings a workspace session's changes back into its source branch as one
 * squash commit, step by step like the TUI's /reintegrate: prepare (merge
 * the source into the workspace), finish (squash into the source, stashing
 * the original checkout's changes if the user agrees), then restore the
 * stash.
 */
export default function ReintegrateDialog({
  open, repoId, sessionId, workspaceBranch = 'the workspace', sourceBranch = 'its branch', onClose, onAskAgent, onDone,
}: ReintegrateDialogProps) {
  const [state, setState] = useState<ReintegrateStateId>(ReintegrateState.Preparing)
  const [status, setStatus] = useState<Reintegration | null>(null)
  const [error, setError] = useState<string | null>(null)
  const last = useRef<Last>({ step: ReintegrateStep.Prepare, allowStash: false, tip: '' })
  const movedRetries = useRef(0)
  const runId = useRef(0)

  const source = status?.sourceBranch || sourceBranch
  const wsBranch = status?.workspaceBranch || workspaceBranch

  const run = useCallback(async (step: ReintegrateStepId, allowStash = false, tip = '') => {
    const id = ++runId.current
    last.current = { step, allowStash, tip }
    setError(null)
    setState(step === ReintegrateStep.Prepare ? ReintegrateState.Preparing : ReintegrateState.Finishing)
    try {
      const st = await reintegrate(repoId, sessionId, step, { allowStash, expectedSourceTip: tip })
      if (id !== runId.current) return
      setStatus(st)
      if (step === ReintegrateStep.Finish && st.needsStash) { setState(ReintegrateState.StashPrompt); return }
      switch (st.phase) {
        case ReintegratePhase.Ready: setState(ReintegrateState.Ready); break
        case ReintegratePhase.WorkspaceConflicts: setState(ReintegrateState.WorkspaceConflicts); break
        case ReintegratePhase.PopConflicts: setState(ReintegrateState.PopConflicts); break
        case ReintegratePhase.NoChanges: setState(ReintegrateState.NoChanges); break
        case ReintegratePhase.Done:
          setState(ReintegrateState.Done)
          onDone?.()
          break
        default:
          setError(`Unexpected reintegration state “${String(st.phase)}”.`)
          setState(ReintegrateState.Error)
      }
    } catch (err) {
      if (id !== runId.current) return
      if (err instanceof ReintegrateSourceMovedError) {
        if (movedRetries.current < 1) {
          movedRetries.current++
          void run(ReintegrateStep.Prepare)
          return
        }
        setError(`${source} keeps moving; try again.`)
      } else {
        setError(err instanceof Error ? err.message : String(err))
      }
      setState(ReintegrateState.Error)
    }
  }, [repoId, sessionId, onDone, source])

  useEffect(() => {
    if (!open) return
    movedRetries.current = 0
    setStatus(null)
    void run(ReintegrateStep.Prepare)
    return () => { runId.current++ }
  }, [open]) // eslint-disable-line react-hooks/exhaustive-deps

  const working = state === ReintegrateState.Preparing || state === ReintegrateState.Finishing
  const close = () => { if (!working) onClose() }
  const files = (list?: string[]) => (
    <ul className="max-h-40 overflow-auto rounded-md border border-border bg-muted/40 px-3 py-2 font-mono text-[11px] text-foreground" aria-label="Files">
      {(list ?? []).map(f => <li key={f} className="truncate">{f}</li>)}
    </ul>
  )

  let body: React.ReactNode = null
  let actions: React.ReactNode = null
  switch (state) {
    case ReintegrateState.Preparing:
    case ReintegrateState.Finishing:
      body = (
        <p role="status" className="flex items-center gap-2 text-sm text-muted-foreground">
          <Loader2 className="size-4 animate-spin text-primary" aria-hidden />
          {state === ReintegrateState.Preparing ? 'Preparing…' : 'Reintegrating…'}
        </p>
      )
      actions = <Button variant="outline" disabled>Cancel</Button>
      break
    case ReintegrateState.Ready:
      body = <p className="text-sm text-foreground">Squash the workspace changes from <code>{wsBranch}</code> into <code>{source}</code> as one commit.</p>
      actions = (
        <>
          <Button variant="outline" onClick={close}>Cancel</Button>
          <Button onClick={() => { void run(ReintegrateStep.Finish, false, status?.sourceTip ?? '') }}>Reintegrate</Button>
        </>
      )
      break
    case ReintegrateState.StashPrompt:
      body = (
        <div className="space-y-2 text-sm text-foreground">
          <p>Your original checkout has uncommitted changes:</p>
          {files(status?.targetDirty)}
          <p>Stash them, reintegrate, then restore them?</p>
        </div>
      )
      actions = (
        <>
          <Button variant="outline" onClick={close}>Cancel</Button>
          <Button onClick={() => { void run(ReintegrateStep.Finish, true, status?.sourceTip ?? last.current.tip) }}>Stash and continue</Button>
        </>
      )
      break
    case ReintegrateState.WorkspaceConflicts:
      body = (
        <div className="space-y-2 text-sm text-foreground">
          <p>Bringing <code>{source}</code> into the workspace conflicted in:</p>
          {files(status?.conflicts)}
        </div>
      )
      actions = (
        <>
          <Button variant="outline" onClick={() => { void run(ReintegrateStep.Prepare) }}>Check again</Button>
          <Button onClick={() => { onClose(); onAskAgent(resolveConflictsPrompt(status?.conflicts ?? [])) }}>Ask the agent to resolve</Button>
        </>
      )
      break
    case ReintegrateState.PopConflicts:
      body = (
        <div className="space-y-2 text-sm text-foreground">
          <p>Reintegrated, but restoring your stashed changes conflicted in:</p>
          {files(status?.conflicts)}
          <p>Resolve them in your original checkout, then press Finish.</p>
        </div>
      )
      actions = <Button onClick={() => { void run(ReintegrateStep.StashPop) }}>Finish</Button>
      break
    case ReintegrateState.NoChanges:
      body = <p className="text-sm text-foreground">Nothing to reintegrate — the workspace matches <code>{source}</code>.</p>
      actions = <Button onClick={close}>Close</Button>
      break
    case ReintegrateState.Done:
      body = (
        <p className="flex items-start gap-2 text-sm text-foreground">
          <CheckCircle2 className="mt-0.5 size-4 shrink-0 text-[color:var(--success)]" aria-hidden />
          <span>Reintegrated as <code>{(status?.commitSha ?? '').slice(0, 7)}</code> “{status?.subject ?? ''}” on <code>{source}</code>.</span>
        </p>
      )
      actions = <Button onClick={close}>Close</Button>
      break
    case ReintegrateState.Error:
      body = (
        <p role="alert" className="flex items-start gap-2 text-sm text-destructive">
          <AlertCircle className="mt-0.5 size-4 shrink-0" aria-hidden /> <span className="break-words">{error}</span>
        </p>
      )
      actions = (
        <>
          <Button variant="outline" onClick={close}>Close</Button>
          <Button onClick={() => { movedRetries.current = 0; void run(last.current.step, last.current.allowStash, last.current.tip) }}>Retry</Button>
        </>
      )
      break
  }

  return (
    <Dialog open={open} onOpenChange={o => { if (!o) close() }}>
      <DialogContent showCloseButton={!working} onEscapeKeyDown={e => { if (working) e.preventDefault() }} onInteractOutside={e => { if (working) e.preventDefault() }}>
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2"><GitMerge className="size-4" aria-hidden /> Reintegrate workspace</DialogTitle>
          <DialogDescription>Bring this session's changes back into <code>{source}</code>.</DialogDescription>
        </DialogHeader>
        <div data-testid="reintegrate-state" data-state={state}>{body}</div>
        <DialogFooter>{actions}</DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
