import { useCallback, useEffect, useRef, useState } from 'react'
import { AlertCircle, ChevronDown, ChevronRight, ExternalLink, Loader2, Pause, Play, RotateCcw, Workflow, X } from 'lucide-react'

import {
  cancelCodeProcess, continueCodeProcess, getCodeProcess, pauseCodeProcess, pendingGates, startCodeProcess,
  type CodeProcessGate, type CodeProcessHandoff, type CodeProcessItem, type CodeProcessItemStatus, type CodeProcessRun, type CodeProcessTrack, type CodeProcessView,
} from '@/api/code'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'
import { TrackSelect } from './CodeComposer'
import ProcessGateCard from './ProcessGateCard'
import ProcessItemRow from './ProcessItemRow'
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

/** Board groups, in display order. */
const GROUPS: { label: string; statuses: CodeProcessItemStatus[] }[] = [
  { label: 'In progress', statuses: ['active', 'assigned'] },
  { label: 'Blocked', statuses: ['blocked'] },
  { label: 'Open', statuses: ['open'] },
  { label: 'Done', statuses: ['done'] },
]

/** How long after a recovery the "recovered" row stays. */
export const PROCESS_RECOVERED_SHOW_MS = 10 * 60 * 1000

/** Items whose open handoff a server restart cut off → the attempt it is on. */
function restartedAttempts(run: CodeProcessRun): Record<string, number> {
  const out: Record<string, number> = {}
  for (const h of run.handoffs) {
    if ((h.status !== 'pending' && h.status !== 'running') || !h.recoveries) continue
    const attempt = h.status === 'pending' ? h.attempt + 1 : h.attempt
    for (const id of h.items) out[id] = attempt
  }
  return out
}

/** Items whose open handoff the Orchestrator redirected or is stopping. */
function interruptStates(run: CodeProcessRun): Record<string, { kind: 'redirected' | 'stopping'; reason?: string }> {
  const out: Record<string, { kind: 'redirected' | 'stopping'; reason?: string }> = {}
  for (const h of run.handoffs) {
    if (h.status === 'running' && h.stopRequested) {
      for (const id of h.items) out[id] = { kind: 'stopping', reason: h.stopReason }
    } else if (h.status === 'pending' && h.redirect) {
      for (const id of h.items) out[id] = { kind: 'redirected', reason: h.redirect }
    }
  }
  return out
}

/** Elapsed time of a running turn: "<1 min", "N min", "Hh Mm". */
export function fmtElapsed(seconds: number): string {
  if (seconds < 60) return '<1 min'
  const min = Math.floor(seconds / 60)
  if (min < 60) return `${min} min`
  return `${Math.floor(min / 60)}h ${min % 60}m`
}

/** The "N files changed" count of a `git diff --stat` summary, if any. */
function filesChanged(changes?: string): number | undefined {
  const m = changes?.trim().split('\n').pop()?.match(/(\d+) files? changed/)
  return m ? Number(m[1]) : undefined
}

/** The status line of a working role: elapsed time, last action, files changed. */
function workingLine(h?: CodeProcessHandoff): { text: string; title?: string } {
  const parts = ['working']
  if (h?.elapsedSeconds !== undefined) parts.push(fmtElapsed(h.elapsedSeconds))
  const actions = h?.progress?.actions ?? []
  if (actions.length > 0) parts.push(actions[actions.length - 1])
  const n = filesChanged(h?.progress?.changes)
  if (n !== undefined) parts.push(`${n} file${n === 1 ? '' : 's'} changed`)
  if (h?.stopRequested) parts.push('stopping…')
  const title = h?.progress ? [...actions, h.progress.changes ?? ''].filter(Boolean).join('\n') : undefined
  return { text: parts.join(' · '), title }
}

function CancelledGroup({ items, run }: { items: CodeProcessItem[]; run: CodeProcessRun }) {
  const [open, setOpen] = useState(false)
  return (
    <section aria-label="Cancelled" data-testid="process-cancelled">
      <button type="button" onClick={() => setOpen(o => !o)} aria-expanded={open} className="mb-0.5 inline-flex items-center gap-1 text-[10px] font-medium tracking-wide text-muted-foreground uppercase hover:text-foreground">
        {open ? <ChevronDown className="size-3" aria-hidden /> : <ChevronRight className="size-3" aria-hidden />}
        Cancelled ({items.length})
      </button>
      {open && (
        <ol className="divide-y divide-border rounded-lg border border-border px-3">
          {items.map(it => <ProcessItemRow key={it.id} item={it} pack={run.pack} />)}
        </ol>
      )}
    </section>
  )
}

function RolesStrip({ run, onOpenRole }: { run: CodeProcessRun; onOpenRole?: (roleId: string) => void }) {
  return (
    <ul className="divide-y divide-border rounded-lg border border-border px-3" aria-label="Agents" data-testid="process-roles">
      {run.pack.roles.map(r => {
        const st = run.roles[r.id]
        const working = st?.status === 'running' ? workingLine(run.handoffs.find(h => h.role === r.id && h.status === 'running')) : null
        return (
          <li key={r.id} className="flex items-center gap-2 py-1.5" data-testid={`process-role-${r.id}`}>
            <span className={cn('size-1.5 rounded-full', st?.status === 'running' ? 'animate-pulse bg-primary' : st?.status === 'failed' ? 'bg-destructive' : st?.sessionId ? 'bg-[color:var(--success)]' : 'bg-muted-foreground/30')} aria-hidden />
            <span className="min-w-0 flex-1 truncate text-foreground">{r.name}</span>
            <span className="min-w-0 truncate text-[11px] text-muted-foreground" title={working?.title} data-testid={`process-role-status-${r.id}`}>
              {working ? working.text : st?.sessionId ? `${st.turns} turn${st.turns === 1 ? '' : 's'} · ${fmtTokens(st.usage.inputTokens + st.usage.outputTokens)} tok` : 'not involved yet'}
            </span>
            {onOpenRole && st?.sessionId && (
              <Button size="sm" variant="ghost" className="h-6 px-2 text-[11px]" onClick={() => onOpenRole(r.id)} aria-label={`Open ${r.name}`}>Open</Button>
            )}
          </li>
        )
      })}
    </ul>
  )
}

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

function Board({ run, onOpenFile }: { run: CodeProcessRun; onOpenFile?: (path: string) => void }) {
  const restarted = restartedAttempts(run)
  const awaiting: Record<string, string> = {}
  for (const g of pendingGates(run)) if (g.item) awaiting[g.item] = g.id
  const interrupts = interruptStates(run)
  const cancelled = run.items.filter(it => it.status === 'cancelled')
  if (run.items.length === 0) {
    return <p className="rounded-lg border border-dashed border-border px-3 py-4 text-center text-muted-foreground" data-testid="process-board-empty">The Orchestrator has not created work items yet.</p>
  }
  return (
    <div className="space-y-2" data-testid="process-board">
      {GROUPS.map(g => {
        const items: CodeProcessItem[] = run.items.filter(it => g.statuses.includes(it.status))
        if (items.length === 0) return null
        return (
          <section key={g.label} aria-label={g.label}>
            <h3 className="mb-0.5 text-[10px] font-medium tracking-wide text-muted-foreground uppercase">{g.label} · {items.length}</h3>
            <ol className="divide-y divide-border rounded-lg border border-border px-3">
              {items.map(it => <ProcessItemRow key={it.id} item={it} pack={run.pack} restartedAttempt={restarted[it.id]} interrupt={interrupts[it.id]} awaitingApproval={awaiting[it.id]} onOpenFile={onOpenFile} />)}
            </ol>
          </section>
        )
      })}
      {cancelled.length > 0 && <CancelledGroup items={cancelled} run={run} />}
    </div>
  )
}

function fmtTokens(n: number): string {
  return n >= 1000 ? `${(n / 1000).toFixed(n >= 10000 ? 0 : 1)}k` : String(n)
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
  // When the view was last loaded (the recovered row's 10-minute window).
  const [loadedAt, setLoadedAt] = useState(0)
  const onViewRef = useRef(onView)
  useEffect(() => { onViewRef.current = onView }, [onView])

  const load = useCallback(async () => {
    try {
      const next = await getCodeProcess(sessionId)
      setView(next)
      setLoadedAt(Date.now())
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
  const gatesPending = pendingGates(run)
  const gatesDecided = (run?.gates ?? []).filter(g => g.status !== 'pending')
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

          {run.recoveredAt && loadedAt - new Date(run.recoveredAt).getTime() < PROCESS_RECOVERED_SHOW_MS && (() => {
            const n = run.handoffs.filter(h => (h.status === 'pending' || h.status === 'running') && h.recoveries).length
            return (
              <p className="rounded-lg bg-muted px-3 py-2 text-muted-foreground" role="status" data-testid="process-recovered">
                Recovered after a server restart{n > 0 ? ` · ${n} handoff${n === 1 ? '' : 's'} restarted` : ''}
              </p>
            )
          })()}
          {gatesPending.length > 0 && (run.status === 'running' || run.status === 'waiting_user') && (
            <section aria-label="Needs your approval" className="space-y-2" data-testid="process-gates">
              {gatesPending.map(g => (
                <ProcessGateCard key={g.id} sessionId={sessionId} gate={g} onDecided={onGateDecided} onOpenFile={running ? onOpenFile : undefined} />
              ))}
            </section>
          )}
          {run.waitingUser && gatesPending.length === 0 && (
            <p className="rounded-lg bg-primary/10 px-3 py-2 text-primary" role="status" data-testid="process-waiting-user">Waiting for your reply to the Orchestrator</p>
          )}
          {run.lastRefusal && (
            <p className="text-[11px] text-muted-foreground" data-testid="process-last-refusal" title={run.lastRefusal.rule}>Last refused: {run.lastRefusal.reason}</p>
          )}

          <RolesStrip run={run} onOpenRole={onOpenRole} />
          <Board run={run} onOpenFile={running ? onOpenFile : undefined} />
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
