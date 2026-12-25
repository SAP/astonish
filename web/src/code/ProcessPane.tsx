import { useCallback, useEffect, useRef, useState } from 'react'
import { AlertCircle, ChevronDown, ChevronRight, ExternalLink, Loader2, Pause, Play, RotateCcw, Workflow, X } from 'lucide-react'

import {
  cancelCodeProcess, continueCodeProcess, getCodeProcess, pauseCodeProcess, pendingGates, startCodeProcess,
  type CodeProcessGate, type CodeProcessTrack, type CodeProcessView,
} from '@/api/code'
import ActivityBoard, { AGENT_RECOVERED_SHOW_MS } from '@/agents/ActivityBoard'
import RunStatusBar from '@/agents/RunStatusBar'
import TeamStrip from '@/agents/TeamStrip'
import { fmtElapsed, fmtTokens } from '@/agents/format'
import { Button } from '@/components/ui/button'
import { TrackSelect } from './CodeComposer'
import { CODE_LEAD_LABEL, fromCodeRun } from './agentView'
import ProcessGateCard from './ProcessGateCard'
import { safeHttpUrl } from './safeUrl'

export const PROCESS_POLL_ACTIVE_MS = 3000
export const PROCESS_POLL_IDLE_MS = 15000

export interface ProcessPaneProps {
  sessionId: string
  visible: boolean
  /** The session container runs (Continue and file chips need it). */
  running: boolean
  /** The agent is working on a turn (a new run cannot start). */
  streaming?: boolean
  /** Bumped by the session view after it starts a run or changes state. */
  refreshSignal?: number
  onOpenFile?: (path: string) => void
  /** Reports the latest view (tab badge, composer). */
  onView?: (view: CodeProcessView) => void
  /** Opens a role's session in the transcript. */
  onOpenRole?: (roleId: string) => void
}

/** How long after a recovery the "recovered" row stays. */
export const PROCESS_RECOVERED_SHOW_MS = AGENT_RECOVERED_SHOW_MS

export { fmtElapsed }

/** Decided gates, newest last: "G-1 Requirements · approved". */
function GateHistory({ gates }: { gates: CodeProcessGate[] }) {
  const [open, setOpen] = useState(false)
  const label = (g: CodeProcessGate) =>
    g.status === 'approved' ? 'approved'
      : g.status === 'changes_requested' ? `changes requested${g.feedback ? `: ${g.feedback}` : ''}`
        : 'replaced by a newer version'
  return (
    <section aria-label="Approvals">
      <button type="button" onClick={() => setOpen(o => !o)} aria-expanded={open} data-testid="process-gate-history" className="mb-0.5 inline-flex items-center gap-1 text-[10px] font-medium tracking-wide text-muted-foreground uppercase hover:text-foreground">
        {open ? <ChevronDown className="size-3" aria-hidden /> : <ChevronRight className="size-3" aria-hidden />}
        Approvals ({gates.length})
      </button>
      {open && (
        <ul className="space-y-0.5" data-testid="process-gate-history-list">
          {gates.map(g => (
            <li key={g.id} className="flex gap-2 text-muted-foreground">
              <span className="font-mono text-[10px]">{g.id}</span>
              <span className="min-w-0 flex-1 text-foreground">{g.kindLabel} · {label(g)}</span>
              {g.decidedAt && <span>{new Date(g.decidedAt).toLocaleDateString()}</span>}
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}


function StartForm({ sessionId, running, streaming, initial = '', onStarted }: { sessionId: string; running: boolean; streaming?: boolean; initial?: string; onStarted: () => void }) {
  const [request, setRequest] = useState(initial)
  const [track, setTrack] = useState<CodeProcessTrack | ''>('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const reason = !running ? 'Resume the session first' : streaming ? 'Wait for the agent to finish' : ''
  const start = async () => {
    setBusy(true)
    setError(null)
    try {
      await startCodeProcess(sessionId, { request: request.trim(), ...(track ? { track } : {}) })
      onStarted()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className="space-y-2 rounded-lg border border-border p-3" data-testid="process-start-form">
      <p className="text-xs font-medium text-foreground">Start a Factory run</p>
      <textarea
        aria-label="Factory request"
        value={request}
        onChange={e => setRequest(e.target.value)}
        rows={3}
        placeholder="Describe the feature or fix…"
        className="block w-full resize-y rounded-md border border-[color:var(--border-soft)] bg-background px-2 py-1.5 text-xs text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
      />
      <div className="flex items-center gap-2">
        <TrackSelect value={track} onChange={setTrack} disabled={busy} />
        <div className="flex-1" />
        {reason && <span className="text-[11px] text-muted-foreground">{reason}</span>}
        <Button size="sm" onClick={() => { void start() }} disabled={!!reason || busy || !request.trim()}>
          {busy ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Workflow className="size-3.5" aria-hidden />} Start
        </Button>
      </div>
      {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
    </div>
  )
}

/** The session's process run: agents, work items, usage and controls. */
export default function ProcessPane({ sessionId, visible, running, streaming, refreshSignal = 0, onOpenFile, onView, onOpenRole }: ProcessPaneProps) {
  const [view, setView] = useState<CodeProcessView | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState<null | 'pause' | 'continue' | 'cancel'>(null)
  const [actionError, setActionError] = useState<string | null>(null)
  const [confirmCancel, setConfirmCancel] = useState(false)
  const [restart, setRestart] = useState(false)
  const [expanded, setExpanded] = useState(false)
  const [historyOpen, setHistoryOpen] = useState(false)
  const onViewRef = useRef(onView)
  useEffect(() => { onViewRef.current = onView }, [onView])

  const load = useCallback(async () => {
    try {
      const next = await getCodeProcess(sessionId)
      setView(next)
      setError(null)
      onViewRef.current?.(next)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
  }, [sessionId])

  useEffect(() => { void load() }, [load, refreshSignal])
  const status = view?.run?.status
  useEffect(() => {
    if (!visible) return
    const ms = status === 'running' || status === 'waiting_user' ? PROCESS_POLL_ACTIVE_MS : PROCESS_POLL_IDLE_MS
    const timer = window.setInterval(() => { void load() }, ms)
    return () => window.clearInterval(timer)
  }, [visible, status, load])

  const act = async (kind: 'pause' | 'continue' | 'cancel') => {
    setBusy(kind)
    setActionError(null)
    try {
      const fn = kind === 'pause' ? pauseCodeProcess : kind === 'continue' ? continueCodeProcess : cancelCodeProcess
      const next = await fn(sessionId)
      setView(next)
      onViewRef.current?.(next)
    } catch (err) {
      setActionError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(null)
      setConfirmCancel(false)
    }
  }

  if (!view && error) {
    return (
      <div className="flex h-full flex-col items-center justify-center gap-2 px-6 text-center" role="alert">
        <AlertCircle className="size-5 text-destructive" aria-hidden />
        <p className="text-xs text-destructive">{error}</p>
        <Button size="sm" variant="outline" onClick={() => { void load() }}><RotateCcw className="size-3.5" aria-hidden /> Retry</Button>
      </div>
    )
  }
  if (!view) {
    return (
      <div className="flex h-full items-center justify-center" role="status" aria-label="Loading process">
        <Loader2 className="size-5 animate-spin text-muted-foreground" aria-hidden />
      </div>
    )
  }
  const run = view.run
  const agentRun = run ? fromCodeRun(run) : null
  const gatesPending = pendingGates(run)
  const gatesDecided = (run?.gates ?? []).filter(g => g.status !== 'pending')
  const awaiting: Record<string, string> = {}
  for (const g of gatesPending) if (g.item) awaiting[g.item] = g.id
  const onGateDecided = (next: CodeProcessView) => {
    setView(next)
    onViewRef.current?.(next)
  }
  const startForm = (initial?: string) => (
    <StartForm sessionId={sessionId} running={running} streaming={streaming} initial={initial} onStarted={() => { setRestart(false); void load() }} />
  )
  return (
    <div className="h-full overflow-y-auto px-3 py-3 text-xs" data-testid="process-pane">
      {!run ? (
        <div className="space-y-3">
          <div className="text-center">
            <p className="text-sm font-medium text-foreground">No process run in this session.</p>
            <p className="mt-1 text-muted-foreground">In a Factory run an Orchestrator agent leads a team of agents through the request and delivers it.</p>
          </div>
          {startForm()}
        </div>
      ) : (
        <div className="space-y-3">
          <div className="space-y-1.5">
            <button type="button" onClick={() => setExpanded(e => !e)} className={`block w-full text-left text-sm text-foreground ${expanded ? '' : 'line-clamp-2'}`} title="Request">
              {run.request}
            </button>
            <div className="flex flex-wrap gap-1">
              <span className="rounded-full bg-muted px-2 py-0.5 text-[10px] font-medium text-foreground">{run.track}</span>
              {run.flags.map(f => <span key={f} className="rounded-full bg-muted px-2 py-0.5 text-[10px] text-muted-foreground">{f}</span>)}
              <span className="rounded-full bg-muted px-2 py-0.5 font-mono text-[10px] text-muted-foreground" title={run.pack.name}>{`${run.pack.id}@${run.pack.version}`}</span>
              <span className="rounded-full bg-muted px-2 py-0.5 font-mono text-[10px] text-muted-foreground">#{run.pack.digest}</span>
            </div>
            <p className="text-muted-foreground">
              Documents in <span className="font-mono text-foreground">{run.featureDir}/</span>
              {run.branch && <> · branch <span className="font-mono text-foreground">{run.branch}</span></>}
            </p>
            <p className="text-muted-foreground" data-testid="process-usage">
              {fmtTokens(run.usage.inputTokens)} in · {fmtTokens(run.usage.outputTokens)} out tokens · {Math.max(0, Math.round(run.usage.seconds / 60))} min
            </p>
          </div>

          <ActivityBoard
            run={agentRun}
            leadLabel={CODE_LEAD_LABEL}
            onOpenFile={running ? onOpenFile : undefined}
            hideInterrupted
            awaitingApproval={awaiting}
            header={agentRun && (
              <>
                <RunStatusBar
                  run={agentRun}
                  leadLabel={CODE_LEAD_LABEL}
                  waitingSlot={gatesPending.length > 0 && (run.status === 'running' || run.status === 'waiting_user') ? (
                    <section aria-label="Needs your approval" className="space-y-2" data-testid="process-gates">
                      {gatesPending.map(g => (
                        <ProcessGateCard key={g.id} sessionId={sessionId} gate={g} onDecided={onGateDecided} onOpenFile={running ? onOpenFile : undefined} />
                      ))}
                    </section>
                  ) : undefined}
                />
                <TeamStrip run={agentRun} onOpenRole={onOpenRole} />
              </>
            )}
            emptyState={<p className="rounded-lg border border-dashed border-border px-3 py-4 text-center text-muted-foreground" data-testid="process-board-empty">The Orchestrator has not created work items yet.</p>}
          />
          {gatesDecided.length > 0 && <GateHistory gates={gatesDecided} />}

          <div className="space-y-2" data-testid="process-footer">
            {(run.status === 'running' || run.status === 'waiting_user') && (
              <div className="flex items-center gap-2">
                <Button size="sm" variant="outline" onClick={() => { void act('pause') }} disabled={busy !== null}>
                  {busy === 'pause' ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Pause className="size-3.5" aria-hidden />} Pause
                </Button>
                {confirmCancel ? (
                  <>
                    <Button size="sm" variant="destructive" onClick={() => { void act('cancel') }} disabled={busy !== null}>Cancel run</Button>
                    <Button size="sm" variant="ghost" aria-label="Keep running" onClick={() => setConfirmCancel(false)}><X className="size-3.5" aria-hidden /></Button>
                  </>
                ) : (
                  <Button size="sm" variant="ghost" onClick={() => setConfirmCancel(true)} disabled={busy !== null}>Cancel</Button>
                )}
              </div>
            )}
            {(run.status === 'paused' || run.status === 'interrupted') && (
              <div className="flex items-center gap-2">
                <span className="flex-1 text-muted-foreground">
                  {run.status === 'paused'
                    ? 'Paused'
                    : <span data-testid="process-interrupted">Interrupted: {run.interruptReason || 'the server restarted while agents worked'}</span>}
                </span>
                {!running && <span className="text-[11px] text-muted-foreground">Resume the session first</span>}
                <Button size="sm" onClick={() => { void act('continue') }} disabled={!running || busy !== null}>
                  {busy === 'continue' ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Play className="size-3.5" aria-hidden />} Continue
                </Button>
                <Button size="sm" variant="ghost" onClick={() => { void act('cancel') }} disabled={busy !== null}>Cancel</Button>
              </div>
            )}
            {run.status === 'failed' && <p role="alert" className="text-destructive">Failed: {run.error || 'the run could not continue'}</p>}
            {run.status === 'cancelled' && <p className="text-muted-foreground">Cancelled</p>}
            {run.status === 'delivered' && (
              <p className="flex items-center gap-1.5 text-foreground" data-testid="process-delivered">
                <span className="font-medium">Delivered</span>{' '}
                {run.prUrl ? (
                  <a href={safeHttpUrl(run.prUrl)} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1 text-primary hover:underline" data-testid="process-pr-link">
                    Pull request <ExternalLink className="size-3" aria-hidden />
                  </a>
                ) : run.standalone ? <span className="text-muted-foreground">in the sandbox</span> : null}
              </p>
            )}
            {(run.status === 'failed' || run.status === 'cancelled' || run.status === 'delivered') && (
              restart ? startForm(run.status === 'failed' ? run.request : '') : (
                <Button size="sm" variant="outline" onClick={() => setRestart(true)}>Start a new run</Button>
              )
            )}
            {actionError && <p role="alert" className="text-destructive">{actionError}</p>}
          </div>
        </div>
      )}
      {view.history.length > 0 && (
        <div className="mt-4">
          <button type="button" onClick={() => setHistoryOpen(o => !o)} className="inline-flex items-center gap-1 text-muted-foreground hover:text-foreground">
            {historyOpen ? <ChevronDown className="size-3.5" aria-hidden /> : <ChevronRight className="size-3.5" aria-hidden />}
            Earlier runs ({view.history.length})
          </button>
          {historyOpen && (
            <ul className="mt-1 space-y-1" aria-label="Earlier runs">
              {view.history.map(h => (
                <li key={h.id} className="flex gap-2 text-muted-foreground">
                  <span className="min-w-0 flex-1 truncate text-foreground">{h.request}</span>
                  <span>{h.status}</span>
                  {h.finishedAt && <span>{new Date(h.finishedAt).toLocaleDateString()}</span>}
                </li>
              ))}
            </ul>
          )}
        </div>
      )}
    </div>
  )
}
