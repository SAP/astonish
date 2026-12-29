import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { AlertCircle, Camera, Check, FolderGit2, Layers, Loader2, PanelRight, Pause, Play, Trash2, Workflow, X } from 'lucide-react'

import { deleteCodeSession, downloadCodeFile, getCodeSession, pauseCodeSession, resumeCodeSession, retryCodeSessionStartup, startCodeProcess, getCodeProcess, pendingGates, processActive, type CodeProcessView, type CodeSession, type CodeSessionStatus } from '@/api/code'
import { Button } from '@/components/ui/button'
import { buildPath } from '@/hooks/useHashRouter'
import { cn } from '@/lib/utils'
import CodeComposer from './CodeComposer'
import CodeTranscript from './CodeTranscript'
import PinnedTargets from './PinnedTargets'
import EscalateFactory from './EscalateFactory'
import ProcessGateCard from './ProcessGateCard'
import RoleSelector, { ORCHESTRATOR_TAB } from './RoleSelector'
import PublishDialog from './PublishDialog'
import SaveEnvironmentDialog from './SaveEnvironmentDialog'
import GitSyncControls from './GitSyncControls'
import type { PlanMessage } from '@/components/chat/chatTypes'
import { planKey } from './planProgress'
import SandboxPanel from './SandboxPanel'
import { SandboxTab, isBrowserTool, type SandboxTabId } from './sandboxTabs'
import SessionStartupOverlay from './SessionStartupOverlay'
import { startupVisible } from './sessionStartup'
import { CodeMode, loadCodeMode, saveCodeMode, type CodeModeId } from './codeModes'
import useCodeChat from './useCodeChat'
import useSetupStep from './useSetupStep'
import { takePendingProcess, type PendingProcess } from './pendingTurn'

export interface CodeSessionViewProps {
  session: CodeSession
  theme: 'dark' | 'light'
  onChanged: () => void
  onNavigate: (path: string) => void
}

const PANEL_KEY = 'astonish-code-panel-width'
const PANEL_DEFAULT = 420
const PANEL_MIN = 320

function loadPanelWidth(): number {
  try {
    const n = Number(window.localStorage.getItem(PANEL_KEY))
    return Number.isFinite(n) && n >= PANEL_MIN ? n : PANEL_DEFAULT
  } catch {
    return PANEL_DEFAULT
  }
}

const STATUS_PILL: Record<CodeSessionStatus, { label: string; className: string }> = {
  starting: { label: 'Starting', className: 'bg-primary/15 text-primary animate-pulse' },
  running: { label: 'Running', className: 'bg-[color:var(--success-soft,var(--item-hover))] text-[color:var(--success)]' },
  paused: { label: 'Paused', className: 'bg-muted text-muted-foreground' },
  error: { label: 'Error', className: 'bg-destructive/15 text-destructive' },
  gone: { label: 'Gone', className: 'bg-muted text-muted-foreground' },
}

const STARTUP_POLL_MS = 1500
/** Process poll interval while a run is active (board, role sessions). */
export const SESSION_PROCESS_POLL_MS = 3000
const ROLE_KEY = 'astonish-code-role:'

function loadRole(sessionId: string): string {
  try { return window.sessionStorage.getItem(ROLE_KEY + sessionId) ?? ORCHESTRATOR_TAB } catch { return ORCHESTRATOR_TAB }
}

function startupInProgress(s: CodeSession): boolean {
  return s.status === 'starting' || (!!s.startup && !s.startup.done && !s.startup.error)
}

export default function CodeSessionView({ session: initial, theme, onChanged, onNavigate }: CodeSessionViewProps) {
  // The server's startup block drives the overlay and the sidebar status;
  // poll the session while it is starting.
  const [live, setLive] = useState<CodeSession>(initial)
  useEffect(() => { setLive(initial) }, [initial])
  const session = live
  const polling = startupInProgress(session)
  const onChangedRef = useRef(onChanged)
  useEffect(() => { onChangedRef.current = onChanged }, [onChanged])
  useEffect(() => {
    if (!polling) return
    let cancelled = false
    const timer = window.setInterval(() => {
      getCodeSession(session.id)
        .then(next => {
          if (cancelled) return
          setLive(prev => {
            if (prev.status !== next.status) onChangedRef.current()
            return next
          })
        })
        .catch(() => { /* keep the last state */ })
    }, STARTUP_POLL_MS)
    return () => { cancelled = true; window.clearInterval(timer) }
  }, [polling, session.id])
  const retryStartup = useCallback(async () => {
    const next = await retryCodeSessionStartup(session.id)
    setLive(next)
    onChangedRef.current()
  }, [session.id])

  const [refreshSignal, setRefreshSignal] = useState(0)
  const projectId = session.projectId
  // Setup step and environment-save state of the bound project (header).
  const setup = useSetupStep(projectId, session.id, refreshSignal)
  // Pinned Makefile targets of the bound project (header Run control).
  const [pinned, setPinned] = useState<string[]>([])
  useEffect(() => { if (setup.project) setPinned(setup.project.pinnedTargets ?? []) }, [setup.project])
  // Git state changed in the Git tab or by header push/pull: refresh the other.
  const [gitSignal, setGitSignal] = useState(0)
  const bumpGit = useCallback(() => setGitSignal(n => n + 1), [])
  // The session's process run (Process tab, role selector, composer).
  const [processView, setProcessView] = useState<CodeProcessView | null>(null)
  const [processSignal, setProcessSignal] = useState(0)
  const run = processView?.run ?? null
  const runActive = !!run && processActive(run.status)
  const v2 = !!run && run.version >= 2
  const chat = useCodeChat(session.id, useCallback(() => setRefreshSignal(n => n + 1), []), { ready: session.status === 'running', watch: runActive, reloadKey: run?.dossier ? `${run.id}:${run.dossier.delivery}` : undefined })
  // The role whose session the transcript shows ('' = the Orchestrator).
  const [role, setRoleState] = useState<string>(() => loadRole(initial.id))
  useEffect(() => { setRoleState(loadRole(session.id)) }, [session.id])
  const setRole = useCallback((id: string) => {
    setRoleState(id)
    try { window.sessionStorage.setItem(ROLE_KEY + session.id, id) } catch { /* storage unavailable */ }
  }, [session.id])
  const roleSessionId = v2 && role !== ORCHESTRATOR_TAB ? run?.roles[role]?.sessionId ?? '' : ''
  const viewingRole = !!roleSessionId
  const roleChat = useCodeChat(roleSessionId, undefined, { watch: true, readOnly: true })
  useEffect(() => {
    // The selection resets when the run (or the role's session) is gone.
    if (processView && role !== ORCHESTRATOR_TAB && !roleSessionId) setRole(ORCHESTRATOR_TAB)
  }, [processView, role, roleSessionId, setRole])
  const [input, setInput] = useState('')
  const [mode, setMode] = useState<CodeModeId>(loadCodeMode)
  const [autoApprove, setAutoApprove] = useState(true)
  const [busy, setBusy] = useState<null | 'pause' | 'resume' | 'delete'>(null)
  const [actionError, setActionError] = useState<string | null>(null)
  const [confirmDelete, setConfirmDelete] = useState(false)
  const [publishOpen, setPublishOpen] = useState(false)
  const [saveEnvOpen, setSaveEnvOpen] = useState(false)
  const [panelOpen, setPanelOpen] = useState(true)
  const [panelWidth, setPanelWidth] = useState(loadPanelWidth)
  const bodyRef = useRef<HTMLDivElement>(null)
  // The latest plan (or setup checklist) lives in the panel's Plan tab, with
  // its own scroll, instead of scrolling away in the transcript.
  const plan = useMemo(() => {
    for (let i = chat.messages.length - 1; i >= 0; i--) {
      if (chat.messages[i].type === 'plan') return chat.messages[i] as PlanMessage
    }
    return null
  }, [chat.messages])
  const [panelFocus, setPanelFocus] = useState<{ tab: SandboxTabId; seq: number; path?: string } | undefined>(() => (plan ? { tab: SandboxTab.Plan, seq: 0 } : undefined))
  const downloadFile = useCallback((path: string) => downloadCodeFile(session.id, path), [session.id])
  const showPlan = useCallback(() => {
    setPanelOpen(true)
    setPanelFocus(f => ({ tab: SandboxTab.Plan, seq: (f?.seq ?? 0) + 1 }))
  }, [])
  // Opens the Process tab at the full Delivery Dossier (the chat summary's link).
  const [dossierSignal, setDossierSignal] = useState(0)
  const showDossier = useCallback(() => {
    setPanelOpen(true)
    setPanelFocus(f => ({ tab: SandboxTab.Process, seq: (f?.seq ?? 0) + 1 }))
    setDossierSignal(n => n + 1)
  }, [])
  // Opens a workspace file (chat links, approval cards) in the Files tab.
  const openFile = useCallback((path: string) => {
    setPanelOpen(true)
    setPanelFocus(f => ({ tab: SandboxTab.Files, seq: (f?.seq ?? 0) + 1, path }))
  }, [])
  // A newly proposed plan opens the Plan tab once (not on every progress update).
  const shownPlan = useRef<string | null>(null)
  const currentKey = plan ? planKey(plan) : null
  useEffect(() => {
    if (!currentKey) return
    if (shownPlan.current === null && chat.loading) return
    if (shownPlan.current !== currentKey) {
      shownPlan.current = currentKey
      showPlan()
    }
  }, [currentKey, chat.loading, showPlan])

  // The agent's browser tools drive the container browser: a new browser
  // tool call opens the Computer tab and shows that browser live.
  const browserCalls = useMemo(() => chat.messages.filter(m => m.type === 'tool_call' && isBrowserTool(m.toolName)).length, [chat.messages])
  const seenBrowserCalls = useRef<number | null>(null)
  const [browserSignal, setBrowserSignal] = useState(0)
  useEffect(() => {
    if (seenBrowserCalls.current === null) {
      if (chat.loading) return
      seenBrowserCalls.current = browserCalls
      return
    }
    if (browserCalls > seenBrowserCalls.current) {
      setBrowserSignal(n => n + 1)
      setPanelOpen(true)
      setPanelFocus(f => ({ tab: SandboxTab.Compute, seq: (f?.seq ?? 0) + 1 }))
    }
    seenBrowserCalls.current = browserCalls
  }, [browserCalls, chat.loading])

  useEffect(() => { saveCodeMode(mode) }, [mode])

  // A Factory run handed off by the home starts once the session runs.
  const [processStartError, setProcessStartError] = useState<{ pending: PendingProcess; message: string } | null>(null)
  const [processStarting, setProcessStarting] = useState(false)
  // After a run starts: show it in the Process tab and reload the views.
  const onProcessStarted = useCallback(() => {
    setPanelOpen(true)
    setPanelFocus(f => ({ tab: SandboxTab.Process, seq: (f?.seq ?? 0) + 1 }))
    setRefreshSignal(n => n + 1)
    setProcessSignal(n => n + 1)
    onChangedRef.current()
  }, [])
  const startProcess = useCallback(async (pending: PendingProcess) => {
    setProcessStarting(true)
    setProcessStartError(null)
    try {
      await startCodeProcess(pending.sessionId, { request: pending.request, ...(pending.track ? { track: pending.track } : {}), ...(pending.packId ? { packId: pending.packId } : {}) })
      onProcessStarted()
    } catch (err) {
      setProcessStartError({ pending, message: err instanceof Error ? err.message : String(err) })
    } finally {
      setProcessStarting(false)
    }
  }, [onProcessStarted])
  // The pane reports every view it loads; the session view loads on
  // refresh and polls while a run is active.
  useEffect(() => {
    let cancelled = false
    getCodeProcess(session.id).then(v => { if (!cancelled) setProcessView(v) }).catch(() => { /* no process API */ })
    return () => { cancelled = true }
  }, [session.id, refreshSignal, processSignal, session.process?.status])
  useEffect(() => {
    if (!runActive) return
    const timer = window.setInterval(() => {
      getCodeProcess(session.id).then(setProcessView).catch(() => { /* keep the last view */ })
    }, SESSION_PROCESS_POLL_MS)
    return () => window.clearInterval(timer)
  }, [runActive, session.id])
  const hasConversation = useMemo(() => chat.messages.some(m => m.type === 'user'), [chat.messages])
  const openItems = run ? run.items.filter(it => it.status !== 'done' && it.status !== 'cancelled').length : 0
  const sessionRunning = session.status === 'running'
  useEffect(() => {
    if (!sessionRunning) return
    const pending = takePendingProcess(session.id)
    if (pending) void startProcess(pending)
  }, [session.id, sessionRunning, startProcess])
  useEffect(() => {
    try { window.localStorage.setItem(PANEL_KEY, String(Math.round(panelWidth))) } catch { /* storage unavailable */ }
  }, [panelWidth])

  const paused = session.status === 'paused' || session.status === 'gone'
  const starting = startupVisible(session)
  const running = session.status === 'running'
  const pill = STATUS_PILL[session.status] ?? STATUS_PILL.running
  const bound = !!session.projectId
  // Project sessions bound to Env vN boot from that env's layer chain;
  // everything else (standalone, origin, no env yet) boots from @base.
  const containerSource = session.envVersion ? `Env v${session.envVersion}` : '@base'
  const envLabel = session.envVersion ? `project · Env v${session.envVersion}` : session.role === 'origin' ? 'project · origin' : 'project · no environment'
  const publishBlocked = paused ? 'Resume the session to publish' : chat.isStreaming ? 'Wait for the agent to finish' : !running ? 'Wait for the session to start' : ''

  const lifecycle = async (kind: 'pause' | 'resume' | 'delete') => {
    setBusy(kind)
    setActionError(null)
    try {
      if (kind === 'pause') await pauseCodeSession(session.id)
      if (kind === 'resume') await resumeCodeSession(session.id)
      if (kind === 'delete') {
        await deleteCodeSession(session.id)
        onNavigate('/code')
      }
      onChanged()
      setRefreshSignal(n => n + 1)
    } catch (err) {
      setActionError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(null)
      setConfirmDelete(false)
    }
  }

  const submit = () => {
    const text = input.trim()
    if (!text) return
    if (viewingRole) return
    // During a run the mode controls are hidden: the Orchestrator always
    // gets a Normal turn, whatever mode was last picked.
    chat.send(input, runActive ? { mode: CodeMode.Normal, autoApprove: true } : { mode, autoApprove })
    setInput('')
  }

  const startResize = (e: React.PointerEvent) => {
    e.preventDefault()
    const body = bodyRef.current
    if (!body) return
    const move = (ev: PointerEvent) => {
      const rect = body.getBoundingClientRect()
      const width = Math.min(rect.width * 0.7, Math.max(PANEL_MIN, rect.right - ev.clientX))
      setPanelWidth(width)
    }
    const up = () => {
      window.removeEventListener('pointermove', move)
      window.removeEventListener('pointerup', up)
    }
    window.addEventListener('pointermove', move)
    window.addEventListener('pointerup', up)
  }
  const toggleWide = () => {
    const width = bodyRef.current?.getBoundingClientRect().width ?? 1200
    setPanelWidth(w => (w > width * 0.5 ? PANEL_DEFAULT : width * 0.55))
  }

  return (
    <div className="flex h-full min-h-0 flex-col">
      <header className="flex h-12 shrink-0 items-center gap-3 border-b border-border px-4">
        <h1 className="min-w-0 truncate text-sm font-semibold text-foreground" title={session.title}>{session.title}</h1>
        <span className="inline-flex items-center gap-1 rounded-full border border-[color:var(--border-soft)] px-2 py-0.5 text-[10px] font-medium text-muted-foreground">
          <Layers className="size-3" aria-hidden /> {bound ? envLabel : 'standalone'}
        </span>
        <span className={cn('rounded-full px-2 py-0.5 text-[10px] font-medium', pill.className)} data-testid="code-status">{pill.label}</span>
        <div className="flex-1" />
        {actionError && <span className="max-w-xs truncate text-xs text-destructive" role="alert">{actionError}</span>}
        {!bound && (
          <span title={publishBlocked || undefined}>
            <Button size="sm" variant="outline" onClick={() => setPublishOpen(true)} disabled={!!publishBlocked || busy !== null}>
              <FolderGit2 className="size-3.5" aria-hidden /> Publish to GitHub
            </Button>
          </span>
        )}
        {bound && !paused && (
          <PinnedTargets sessionId={session.id} projectId={projectId} pinned={pinned} disabled={!running} onRan={() => setRefreshSignal(n => n + 1)} />
        )}
        {bound && !paused && setup.step && setup.step.id !== 'environment' && (
          setup.step.status === 'done' ? (
            <span className="inline-flex items-center gap-1 text-xs text-[color:var(--success)]" data-testid="header-step-done"><Check className="size-3.5" aria-hidden /> Step done</span>
          ) : (
            <Button size="sm" variant="outline" onClick={() => { void setup.markDone() }} disabled={setup.busy || chat.isStreaming} title={chat.isStreaming ? 'Wait for the agent to finish' : `Mark "${setup.step.title}" done`}>
              {setup.busy ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Check className="size-3.5" aria-hidden />} Mark step done
            </Button>
          )
        )}
        {bound && !paused && (setup.saving ? (
          <span className="inline-flex max-w-xs items-center gap-1 truncate text-xs text-muted-foreground" data-testid="header-env-saving" title={setup.savingLabel}>
            <Loader2 className="size-3.5 shrink-0 animate-spin" aria-hidden /> <span className="truncate">{setup.savingLabel}</span>
          </span>
        ) : (
          <span title={chat.isStreaming ? 'Wait for the agent to finish' : !running ? 'Wait for the session to start' : 'Save a snapshot of this session as the project environment'}>
            <Button size="sm" variant={setup.step?.id === 'environment' && setup.step.status !== 'done' ? 'outline' : 'ghost'} onClick={() => setSaveEnvOpen(true)} disabled={chat.isStreaming || !running || busy !== null} data-testid="header-save-env">
              <Camera className="size-3.5" aria-hidden /> {setup.step?.id === 'environment' && setup.step.status === 'done' ? 'Save again' : 'Save as environment'}
            </Button>
          </span>
        ))}
        {bound && !paused && (
          <GitSyncControls sessionId={session.id} refreshSignal={refreshSignal + gitSignal} disabled={chat.isStreaming} onSynced={bumpGit} />
        )}
        {paused ? (
          <Button size="sm" variant="outline" onClick={() => { void lifecycle('resume') }} disabled={busy !== null}>
            {busy === 'resume' ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Play className="size-3.5" aria-hidden />} Resume
          </Button>
        ) : (
          <Button size="sm" variant="ghost" title="Pause session (stop container, keep files)" onClick={() => { void lifecycle('pause') }} disabled={busy !== null || chat.isStreaming || !running}>
            {busy === 'pause' ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Pause className="size-3.5" aria-hidden />} Pause
          </Button>
        )}
        {confirmDelete ? (
          <span className="inline-flex items-center gap-1">
            <Button size="sm" variant="destructive" onClick={() => { void lifecycle('delete') }} disabled={busy !== null}>
              {busy === 'delete' ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Trash2 className="size-3.5" aria-hidden />} Delete session and container
            </Button>
            <Button size="sm" variant="ghost" aria-label="Cancel delete" onClick={() => setConfirmDelete(false)}><X className="size-3.5" aria-hidden /></Button>
          </span>
        ) : (
          <Button size="sm" variant="ghost" aria-label="Delete session" title="Delete session" onClick={() => setConfirmDelete(true)} disabled={busy !== null}>
            <Trash2 className="size-3.5" aria-hidden />
          </Button>
        )}
        <Button size="sm" variant="ghost" aria-label="Toggle sandbox panel" aria-pressed={panelOpen} onClick={() => setPanelOpen(o => !o)}>
          <PanelRight className="size-3.5" aria-hidden />
        </Button>
      </header>
      {!bound && publishOpen && (
        <PublishDialog
          session={session}
          open={publishOpen}
          onOpenChange={setPublishOpen}
          onPublished={project => {
            onChanged()
            onNavigate(buildPath('code', { projectId: project.id }))
          }}
        />
      )}
      {bound && session.projectId && saveEnvOpen && (
        <SaveEnvironmentDialog
          projectId={session.projectId}
          sessionId={session.id}
          open={saveEnvOpen}
          onOpenChange={setSaveEnvOpen}
          onSaved={next => { setup.onSaved(next); onChanged(); setRefreshSignal(n => n + 1) }}
        />
      )}
      {bound && (setup.failure || setup.note || setup.error) && (
        <div className="flex items-start gap-1.5 border-b border-border px-4 py-1.5 text-xs" data-testid="session-notice" role={setup.failure || setup.error ? 'alert' : 'status'}>
          {setup.failure ? (
            <span className="text-destructive" data-testid="env-save-failed">
              <AlertCircle className="mr-1 inline size-3.5 align-[-2px]" aria-hidden />
              Save as environment — {setup.failure.label} failed: {setup.failure.error}.{' '}
              <a href={`#${buildPath('code', { projectId: session.projectId })}`} className="font-medium underline">Details</a>
            </span>
          ) : setup.error ? (
            <span className="text-destructive">{setup.error}</span>
          ) : (
            <span className="text-muted-foreground" data-testid="setup-step-note">{setup.note}</span>
          )}
        </div>
      )}
      {paused && (
        <div className="flex items-center gap-3 border-b border-border bg-muted/50 px-4 py-2 text-xs text-muted-foreground" role="status">
          <Pause className="size-3.5" aria-hidden />
          {session.pausedReason === 'idle' ? (
            <span className="flex-1" data-testid="idle-paused">
              Paused after {session.idleLimitMinutes ?? 60} min of inactivity. The container was stopped to free resources; files, history and git state are kept.
            </span>
          ) : (
            <span className="flex-1">Session paused. The container is stopped; files and history are kept.</span>
          )}
          <Button size="sm" variant="outline" onClick={() => { void lifecycle('resume') }} disabled={busy !== null}>Resume</Button>
        </div>
      )}
      <div ref={bodyRef} className="flex min-h-0 flex-1">
        <section className="relative flex min-w-0 flex-1 flex-col">
          {starting && <SessionStartupOverlay session={session} onRetry={retryStartup} />}
          {processStarting && (
            <div role="status" className="mx-auto mt-3 flex w-full max-w-3xl items-center gap-2 px-6 text-xs text-muted-foreground" data-testid="process-starting">
              <Loader2 className="size-3.5 animate-spin text-primary" aria-hidden /> Starting the Factory run…
            </div>
          )}
          {processStartError && (
            <div role="alert" className="mx-auto mt-3 flex w-full max-w-3xl items-start gap-2 px-6 text-xs" data-testid="process-start-error">
              <AlertCircle className="mt-0.5 size-3.5 shrink-0 text-destructive" aria-hidden />
              <span className="min-w-0 flex-1 text-destructive">Couldn&apos;t start the Factory run: {processStartError.message}</span>
              <Button size="sm" variant="outline" onClick={() => { void startProcess(processStartError.pending) }} disabled={processStarting}>Retry</Button>
            </div>
          )}
          {v2 && run && <RoleSelector run={run} selected={viewingRole ? role : ORCHESTRATOR_TAB} onSelect={setRole} />}
          {viewingRole ? (
            <CodeTranscript
              key={roleSessionId}
              messages={roleChat.messages}
              isStreaming={roleChat.isStreaming}
              loading={roleChat.loading}
              container={session.container}
              source={containerSource}
              onDownloadFile={downloadFile}
              workspace={session.workspace}
              onOpenFile={session.status === 'running' ? openFile : undefined}
            />
          ) : (
            <CodeTranscript
              messages={chat.messages}
              isStreaming={chat.isStreaming}
              loading={chat.loading}
              starting={session.status === 'starting'}
              container={session.container}
              source={containerSource}
              onDownloadFile={downloadFile}
              workspace={session.workspace}
              onApprovePlan={() => chat.approvePlan(autoApprove)}
              onShowPlan={showPlan}
              onApproval={opt => chat.respondApproval(opt, autoApprove)}
              onAnswerQuestion={(id, answer) => chat.answerQuestion(id, answer, mode, autoApprove)}
              onRetry={chat.lastUserText ? () => chat.send(chat.lastUserText!, { mode, autoApprove }) : undefined}
              onOpenFile={session.status === 'running' ? openFile : undefined}
              onOpenDossier={run?.dossier ? showDossier : undefined}
            />
          )}
          {!viewingRole && runActive && pendingGates(run).length > 0 && (
            <div className="mx-auto w-full max-w-3xl space-y-2 px-6 pb-2" data-testid="session-gates">
              {pendingGates(run).map(g => (
                <ProcessGateCard
                  key={g.id}
                  compact
                  sessionId={session.id}
                  gate={g}
                  onDecided={v => { setProcessView(v); setProcessSignal(n => n + 1) }}
                  onOpenFile={session.status === 'running' ? openFile : undefined}
                />
              ))}
            </div>
          )}
          {!viewingRole && !runActive && hasConversation && !processStarting && run?.status !== 'delivered' && (
            <div className="mx-auto w-full max-w-3xl px-6 pb-2">
              <EscalateFactory
                sessionId={session.id}
                disabledReason={!running ? 'Resume the session first' : chat.isStreaming ? 'Wait for the agent to finish' : undefined}
                onStarted={onProcessStarted}
              />
            </div>
          )}
          <div className="mx-auto w-full max-w-3xl px-6 pb-5">
            <CodeComposer
              variant="docked"
              value={input}
              onChange={setInput}
              onSubmit={submit}
              mode={mode}
              onModeChange={setMode}
              autoApprove={autoApprove}
              onAutoApproveChange={setAutoApprove}
              disabled={paused || starting || viewingRole}
              disabledReason={viewingRole ? 'Talk to the Orchestrator to give this agent instructions' : starting ? 'Starting session…' : 'Session paused — resume to continue'}
              busy={!viewingRole && chat.isStreaming}
              onStop={viewingRole ? undefined : chat.stop}
              autoFocus
              placeholder={runActive ? 'Message the Orchestrator…' : undefined}
              modeSlot={runActive ? (
                <span className="inline-flex h-7 items-center gap-1.5 rounded-lg bg-primary/10 px-2.5 text-xs font-medium text-primary" data-testid="factory-run-pill">
                  <Workflow className="size-3.5" aria-hidden /> Factory run · {openItems} open item{openItems === 1 ? '' : 's'}
                </span>
              ) : undefined}
            />
          </div>
        </section>
        {panelOpen && (
          <div className="relative flex shrink-0" style={{ width: panelWidth }}>
            <div
              role="separator"
              aria-orientation="vertical"
              aria-label="Resize sandbox panel"
              onPointerDown={startResize}
              onDoubleClick={toggleWide}
              className="absolute inset-y-0 -left-1 z-10 w-2 cursor-col-resize hover:bg-primary/20"
            />
            <div className="min-w-0 flex-1">
              <SandboxPanel
                sessionId={session.id}
                container={session.container}
                source={containerSource}
                theme={theme}
                running={!paused && !starting}
                starting={starting}
                refreshSignal={refreshSignal}
                onResume={() => { void lifecycle('resume') }}
                resuming={busy === 'resume'}
                gitSignal={gitSignal}
                onGitChanged={bumpGit}
                plan={plan}
                onApprovePlan={() => chat.approvePlan(autoApprove)}
                streaming={chat.isStreaming}
                focus={panelFocus}
                browserSignal={browserSignal}
                projectId={projectId}
                onPinsChanged={setPinned}
                process={processView}
                processSignal={processSignal + refreshSignal}
                onProcessView={setProcessView}
                dossierSignal={dossierSignal}
                onOpenRole={setRole}
              />
            </div>
          </div>
        )}
      </div>
    </div>
  )
}
