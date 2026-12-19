import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Camera, FolderGit2, Layers, Loader2, PanelRight, Pause, Play, Trash2, X } from 'lucide-react'

import { deleteCodeSession, getCodeProject, getCodeSession, pauseCodeSession, resumeCodeSession, retryCodeSessionStartup, type CodeSession, type CodeSessionStatus } from '@/api/code'
import { Button } from '@/components/ui/button'
import { buildPath } from '@/hooks/useHashRouter'
import { cn } from '@/lib/utils'
import CodeComposer from './CodeComposer'
import CodeTranscript from './CodeTranscript'
import PinnedTargets from './PinnedTargets'
import PublishDialog from './PublishDialog'
import SaveEnvironmentDialog from './SaveEnvironmentDialog'
import GitSyncControls from './GitSyncControls'
import type { PlanMessage } from '@/components/chat/chatTypes'
import { planKey } from './planProgress'
import SandboxPanel from './SandboxPanel'
import { SandboxTab, isBrowserTool, type SandboxTabId } from './sandboxTabs'
import SessionStartupOverlay, { startupVisible } from './SessionStartupOverlay'
import SetupBanner from './SetupBanner'
import { loadCodeMode, saveCodeMode, type CodeModeId } from './codeModes'
import useCodeChat from './useCodeChat'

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
  // Pinned Makefile targets of the bound project (header Run buttons).
  const [pinned, setPinned] = useState<string[]>([])
  const projectId = session.projectId
  const reloadPins = useCallback(() => {
    if (!projectId) return
    getCodeProject(projectId)
      .then(p => setPinned(p.pinnedTargets ?? []))
      .catch(() => { /* keep the last pins */ })
  }, [projectId])
  useEffect(() => { reloadPins() }, [reloadPins])
  // Git state changed in the Git tab or by header push/pull: refresh the other.
  const [gitSignal, setGitSignal] = useState(0)
  const bumpGit = useCallback(() => setGitSignal(n => n + 1), [])
  const chat = useCodeChat(session.id, useCallback(() => setRefreshSignal(n => n + 1), []), { ready: session.status === 'running' })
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
  const [panelFocus, setPanelFocus] = useState<{ tab: SandboxTabId; seq: number } | undefined>(() => (plan ? { tab: SandboxTab.Plan, seq: 0 } : undefined))
  const showPlan = useCallback(() => {
    setPanelOpen(true)
    setPanelFocus(f => ({ tab: SandboxTab.Plan, seq: (f?.seq ?? 0) + 1 }))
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
  // tool call opens the Compute tab and shows that browser live.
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
    if (!input.trim()) return
    chat.send(input, { mode, autoApprove })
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
          <PinnedTargets sessionId={session.id} pinned={pinned} disabled={!running} onRan={() => setRefreshSignal(n => n + 1)} />
        )}
        {bound && !paused && (
          <span title={chat.isStreaming ? 'Wait for the agent to finish' : !running ? 'Wait for the session to start' : 'Save a snapshot of this session as the project environment'}>
            <Button size="sm" variant="ghost" onClick={() => setSaveEnvOpen(true)} disabled={chat.isStreaming || !running || busy !== null} data-testid="header-save-env">
              <Camera className="size-3.5" aria-hidden /> Save as environment
            </Button>
          </span>
        )}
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
          onSaved={() => { onChanged(); setRefreshSignal(n => n + 1) }}
        />
      )}
      {bound && session.projectId && (
        <SetupBanner sessionId={session.id} projectId={session.projectId} refreshSignal={refreshSignal} streaming={chat.isStreaming} />
      )}
      {paused && (
        <div className="flex items-center gap-3 border-b border-border bg-muted/50 px-4 py-2 text-xs text-muted-foreground" role="status">
          <Pause className="size-3.5" aria-hidden />
          <span className="flex-1">Session paused. The container is stopped; files and history are kept.</span>
          <Button size="sm" variant="outline" onClick={() => { void lifecycle('resume') }} disabled={busy !== null}>Resume</Button>
        </div>
      )}
      <div ref={bodyRef} className="flex min-h-0 flex-1">
        <section className="relative flex min-w-0 flex-1 flex-col">
          {starting && <SessionStartupOverlay session={session} onRetry={retryStartup} />}
          <CodeTranscript
            messages={chat.messages}
            isStreaming={chat.isStreaming}
            loading={chat.loading}
            starting={session.status === 'starting'}
            container={session.container}
            source={containerSource}
            onApprovePlan={() => chat.approvePlan(autoApprove)}
            onShowPlan={showPlan}
            onApproval={opt => chat.respondApproval(opt, autoApprove)}
            onAnswerQuestion={(id, answer) => chat.answerQuestion(id, answer, mode, autoApprove)}
            onRetry={chat.lastUserText ? () => chat.send(chat.lastUserText!, { mode, autoApprove }) : undefined}
          />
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
              disabled={paused || starting}
              disabledReason={starting ? 'Starting session…' : 'Session paused — resume to continue'}
              busy={chat.isStreaming}
              onStop={chat.stop}
              autoFocus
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
              />
            </div>
          </div>
        )}
      </div>
    </div>
  )
}
