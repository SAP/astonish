import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Cloud, Code2, FolderOpen, GitBranch, GitMerge, Lock, PanelRight } from 'lucide-react'

import type { AgentChatTransport } from '@/agents/useAgentChat'
import type { CodeProject } from '@/api/code'
import type { AttachmentPayload } from '@/api/studioChat'
import { Button } from '@/components/ui/button'
import type { PlanMessage } from '@/components/chat/chatTypes'
import CodeComposer from '@/code/CodeComposer'
import CodeTranscript from '@/code/CodeTranscript'
import { loadCodeMode, saveCodeMode, type CodeModeId } from '@/code/codeModes'
import { planKey } from '@/code/planProgress'
import useCodeChat from '@/code/useCodeChat'
import useResizablePanel from '@/code/useResizablePanel'
import ContinueInCloudDialog from './ContinueInCloudDialog'
import { loadAutoApproveDefault } from './desktopPrefs'
import LocalModelChip from './LocalModelChip'
import LocalSidePanel, { LocalPanelTab, type LocalPanelFocus } from './LocalSidePanel'
import { getSessionModel, setSessionModel, type LocalSession, type Repository, type SessionModel } from './localEngine'
import { listProviderModels, listProviders } from './localSettings'
import { makeLocalTransport, READ_ONLY_TEXT } from './localTransport'
import ReintegrateDialog from './ReintegrateDialog'
import SessionPermissionsButton from './SessionPermissionsButton'
import { localGitSource, openInEngine, OpenTarget, revealLabel } from './localWorkbench'

/** How long "Opened in …" stays in the header. */
const OPENED_MS = 2500
import { notify } from './useDesktopLifecycle'

/** Session app name of local Code sessions (same as `astonish code`). */
export const LOCAL_CODE_APP = 'astonish_code'
export const LOCAL_EMPTY_TEXT = 'Describe what you want to change in this folder.'
export const LOCAL_AUTO_APPROVE_HINT = 'Tools run on this computer with your permissions'
const PANEL_KEY = 'astonish-desktop-panel-width'
const PANEL_OPEN_KEY = 'astonish-desktop-panel-open'

export interface LocalSessionViewProps {
  repository: Repository
  session: LocalSession
  /** Called after each turn ends (the sessions list refreshes). */
  onChanged?: () => void
  /** Overrides the engine transport (tests). */
  transport?: AgentChatTransport
  /** Reports whether a turn is streaming (sidebar spinner). */
  onStreamingChange?: (streaming: boolean) => void
  /** Opens Settings at Models & providers. */
  onManageProviders?: () => void
  /** Called after the session's model changed (this session only). */
  onModelChanged?: () => void
  /** The Code Cloud project matching this repository's origin (shows Continue in Cloud). */
  cloudProject?: CodeProject | null
  /** A Cloud session was started from this session (open it in the Cloud area). */
  onContinueInCloud?: (sessionId: string) => void
}

type OnEvent = (type: string, data: Record<string, unknown>) => void

/** The background notification for a finished turn. */
export function notifyTurnDone(title: string): void {
  void notify(`${title}: finished`)
}

/** Wraps a transport so approval and done events raise background notifications. */
export function withNotifications(base: AgentChatTransport, title: () => string): AgentChatTransport {
  const tap = (onEvent: OnEvent): OnEvent => (type, data) => {
    if (type === 'approval') void notify(`${title()}: needs your approval`)
    else if (type === 'done') notifyTurnDone(title())
    onEvent(type, data)
  }
  return {
    ...base,
    connect: p => base.connect({ ...p, onEvent: tap(p.onEvent) }),
    attach: p => base.attach({ ...p, onEvent: tap(p.onEvent) }),
  }
}

function loadPanelOpen(): boolean {
  try { return window.localStorage.getItem(PANEL_OPEN_KEY) !== '0' } catch { return true }
}

export const AFTER_TURN_TEXT = 'Available after this turn'

export default function LocalSessionView({
  repository, session, onChanged, transport: override, onStreamingChange, onManageProviders, onModelChanged, cloudProject, onContinueInCloud,
}: LocalSessionViewProps) {
  const title = session.title || 'New session'
  const titleRef = useRef(title)
  useEffect(() => { titleRef.current = title }, [title])
  const transport = useMemo(
    () => withNotifications(override ?? makeLocalTransport(repository.id), () => titleRef.current),
    [override, repository.id],
  )
  const [lockedByOther, setLockedByOther] = useState(false)
  const readOnly = session.readOnly || lockedByOther
  // Files and Git reload after every turn (the agent may have changed them).
  const [refreshSignal, setRefreshSignal] = useState(0)
  const turnDoneRef = useRef<() => void>(() => {})
  const [sessionModel, setSessionModelState] = useState<SessionModel | null>(null)
  // The composer mode; each mode of a session can have its own model.
  const [mode, setModeState] = useState<CodeModeId>(() => loadCodeMode())
  // The latest request wins: a response for an earlier mode is dropped.
  const modelSeq = useRef(0)
  const loadSessionModel = useCallback(() => {
    const my = ++modelSeq.current
    getSessionModel(repository.id, session.id, mode)
      .then(m => { if (modelSeq.current === my) setSessionModelState(m) })
      .catch(() => { /* keep the last known model */ })
  }, [repository.id, session.id, mode])
  useEffect(() => { loadSessionModel() }, [loadSessionModel])
  const [providerNames, setProviderNames] = useState<string[]>([])
  const loadProviderNames = useCallback(() => {
    listProviders().then(list => setProviderNames(list.map(p => p.name))).catch(() => setProviderNames([]))
  }, [])
  const turnDone = useCallback(() => {
    setRefreshSignal(n => n + 1)
    loadSessionModel()
    turnDoneRef.current()
    onChanged?.()
  }, [onChanged, loadSessionModel])
  const chat = useCodeChat(session.id, turnDone, { transport, appName: LOCAL_CODE_APP, readOnly })
  useEffect(() => { if (chat.error === READ_ONLY_TEXT) setLockedByOther(true) }, [chat.error])
  useEffect(() => { onStreamingChange?.(chat.isStreaming) }, [chat.isStreaming, onStreamingChange])

  const [input, setInput] = useState('')
  const [autoApprove, setAutoApprove] = useState(loadAutoApproveDefault)
  const setMode = useCallback((m: CodeModeId) => { setModeState(m); saveCodeMode(m) }, [])

  const [panelOpen, setPanelOpenState] = useState(loadPanelOpen)
  const setPanelOpen = useCallback((open: boolean) => {
    setPanelOpenState(open)
    try { window.localStorage.setItem(PANEL_OPEN_KEY, open ? '1' : '0') } catch { /* storage unavailable */ }
  }, [])
  const { width: panelWidth, bodyRef, startResize, resetWidth } = useResizablePanel(PANEL_KEY)
  const [panelFocus, setPanelFocus] = useState<LocalPanelFocus | undefined>()
  // The folder the session works in: its workspace checkout, or the repository.
  const ws = session.workspace
  const root = ws?.path ?? repository.path
  const [reintegrating, setReintegrating] = useState(false)
  const [handingOff, setHandingOff] = useState(false)
  // The branch shown in the header and panel follows checkouts made in the Git
  // tab, the terminal or by the agent (read after each Git change and turn).
  const [liveBranch, setLiveBranch] = useState<string | null>(null)
  const refreshBranch = useCallback(() => {
    localGitSource(repository.id).changes(session.id)
      .then(c => { if (c.repo && c.branch) setLiveBranch(c.branch) })
      .catch(() => { /* keep the last known branch */ })
  }, [repository.id, session.id])
  const branch = liveBranch ?? ws?.branch ?? repository.branch
  useEffect(() => { turnDoneRef.current = refreshBranch }, [refreshBranch])
  const [openNote, setOpenNote] = useState<{ text: string; error: boolean } | null>(null)
  useEffect(() => {
    if (!openNote) return
    const t = window.setTimeout(() => setOpenNote(null), OPENED_MS)
    return () => window.clearTimeout(t)
  }, [openNote])
  const openOutside = useCallback(async (target: typeof OpenTarget.Editor | typeof OpenTarget.Finder) => {
    try {
      const res = await openInEngine(repository.id, session.id, { target })
      const app = target === OpenTarget.Finder ? revealLabel().replace(/^Reveal in |^Show in /, '') : res.opened === 'open' || res.opened === 'xdg-open' ? 'the default editor' : res.opened
      setOpenNote({ text: `Opened in ${app}`, error: false })
    } catch (err) {
      setOpenNote({ text: err instanceof Error ? err.message : String(err), error: true })
    }
  }, [repository.id, session.id])

  // The latest plan lives in the panel's Plan tab (its own scroll); the
  // transcript keeps a compact summary card with Approve / View plan.
  const plan = useMemo(() => {
    for (let i = chat.messages.length - 1; i >= 0; i--) {
      if (chat.messages[i].type === 'plan') return chat.messages[i] as PlanMessage
    }
    return null
  }, [chat.messages])
  const showPlan = useCallback(() => {
    setPanelOpen(true)
    setPanelFocus(f => ({ tab: LocalPanelTab.Plan, seq: (f?.seq ?? 0) + 1 }))
  }, [setPanelOpen])
  // A file the agent mentions (chat links, inline paths) opens in the Files tab.
  const openFile = useCallback((path: string) => {
    setPanelOpen(true)
    setPanelFocus(f => ({ tab: LocalPanelTab.Files, seq: (f?.seq ?? 0) + 1, path }))
  }, [setPanelOpen])
  // A newly proposed plan opens the panel once (not on every progress update).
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

  const [images, setImages] = useState<AttachmentPayload[]>([])
  const submit = useCallback(() => {
    if (!input.trim() && images.length === 0) return
    chat.send(input, { mode, autoApprove, attachments: images })
    setInput('')
    setImages([])
  }, [chat, input, images, mode, autoApprove])

  const actions = !readOnly
  // Stable callbacks so typing (which only changes `input`) does not
  // re-render the memoized transcript.
  const { approvePlan: chatApprovePlan, respondApproval, answerQuestion, send, lastUserText } = chat
  const approvePlan = useMemo(() => (actions ? () => chatApprovePlan(autoApprove) : undefined), [actions, chatApprovePlan, autoApprove])
  const onApproval = useMemo(() => (actions ? (opt: string) => respondApproval(opt, autoApprove) : undefined), [actions, respondApproval, autoApprove])
  const onAnswerQuestion = useMemo(() => (actions ? (id: string, answer: string) => answerQuestion(id, answer, mode, autoApprove) : undefined), [actions, answerQuestion, mode, autoApprove])
  const onRetry = useMemo(() => (actions && lastUserText ? () => send(lastUserText, { mode, autoApprove }) : undefined), [actions, lastUserText, send, mode, autoApprove])
  return (
    <div className="flex h-full min-h-0 flex-col">
      <header className="flex h-12 shrink-0 items-center gap-3 border-b border-border px-4">
        <h1 className="min-w-0 truncate text-sm font-semibold text-foreground" title={title}>{title}</h1>
        <span className="inline-flex shrink-0 items-center gap-1 rounded-full border border-[color:var(--border-soft)] px-2 py-0.5 text-[10px] font-medium text-muted-foreground" data-testid="session-context">
          {ws ? <><GitBranch className="size-3" aria-hidden /> {`Workspace · ${branch}`}</> : `This Mac · ${repository.name} · ${branch || 'no branch'}`}
        </span>
        {chat.isStreaming && (
          <span className="rounded-full bg-primary/15 px-2 py-0.5 text-[10px] font-medium text-primary">Working</span>
        )}
        <div className="flex-1" />
        {openNote && (
          <span role={openNote.error ? 'alert' : 'status'} className={openNote.error ? 'truncate text-[11px] text-destructive' : 'truncate text-[11px] text-muted-foreground'}>
            {openNote.text}
          </span>
        )}
        <SessionPermissionsButton repoId={repository.id} sessionId={session.id} readOnly={readOnly} />
        <Button size="sm" variant="ghost" aria-label="Open in editor" title="Open in editor" onClick={() => { void openOutside(OpenTarget.Editor) }}>
          <Code2 className="size-3.5" aria-hidden />
        </Button>
        <Button size="sm" variant="ghost" aria-label={revealLabel()} title={revealLabel()} onClick={() => { void openOutside(OpenTarget.Finder) }}>
          <FolderOpen className="size-3.5" aria-hidden />
        </Button>
        {cloudProject && (
          <Button size="sm" variant="ghost" disabled={chat.isStreaming || readOnly}
            title={chat.isStreaming ? AFTER_TURN_TEXT : readOnly ? READ_ONLY_TEXT : `Continue this session in Code Cloud (${cloudProject.name})`}
            onClick={() => setHandingOff(true)}>
            <Cloud className="size-3.5" aria-hidden /> Continue in Cloud
          </Button>
        )}
        {ws && (
          <Button size="sm" variant="outline" disabled={chat.isStreaming || readOnly}
            title={chat.isStreaming ? 'Wait for the agent to finish' : readOnly ? READ_ONLY_TEXT : `Bring the changes back into ${ws.sourceBranch}`}
            onClick={() => setReintegrating(true)}>
            <GitMerge className="size-3.5" aria-hidden /> Reintegrate
          </Button>
        )}
        <Button size="sm" variant="ghost" aria-label="Toggle side panel" aria-pressed={panelOpen} onClick={() => setPanelOpen(!panelOpen)}>
          <PanelRight className="size-3.5" aria-hidden />
        </Button>
      </header>
      {readOnly && (
        <div role="status" className="flex items-center gap-2 border-b border-border bg-muted/50 px-4 py-2 text-xs text-muted-foreground">
          <Lock className="size-3.5 shrink-0" aria-hidden /> {READ_ONLY_TEXT}
        </div>
      )}
      <div ref={bodyRef} className="flex min-h-0 flex-1">
        <section className="relative flex min-w-0 flex-1 flex-col">
          <CodeTranscript
            messages={chat.messages}
            isStreaming={chat.isStreaming}
            loading={chat.loading}
            emptyText={LOCAL_EMPTY_TEXT}
            workingText={ws ? `Astonish is working in the workspace checkout (${branch}) on this Mac…` : `Astonish is working in ${repository.name} on this Mac…`}
            onApprovePlan={approvePlan}
            onShowPlan={showPlan}
            onApproval={onApproval}
            onAnswerQuestion={onAnswerQuestion}
            onRetry={onRetry}
            workspace={root}
            onOpenFile={openFile}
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
              allowFactory={false}
              autoApproveHint={LOCAL_AUTO_APPROVE_HINT}
              disabled={readOnly}
              disabledReason={READ_ONLY_TEXT}
              busy={chat.isStreaming}
              images={images}
              onImagesChange={setImages}
              onStop={chat.stop}
              autoFocus
              toolbarSlot={(
                <LocalModelChip
                  provider={sessionModel?.provider ?? ''}
                  model={sessionModel?.model ?? ''}
                  configured={!!sessionModel?.configured}
                  providers={providerNames}
                  onOpen={loadProviderNames}
                  disabled={readOnly || chat.isStreaming}
                  disabledReason={readOnly ? READ_ONLY_TEXT : AFTER_TURN_TEXT}
                  loadModels={listProviderModels}
                  onSelect={async (p, m) => {
                    setSessionModelState(await setSessionModel(repository.id, session.id, p, m, mode))
                    onModelChanged?.()
                  }}
                  onManageProviders={onManageProviders}
                />
              )}
            />
          </div>
        </section>
        {panelOpen && (
          <div className="relative flex shrink-0" style={{ width: panelWidth }}>
            <div
              role="separator"
              aria-orientation="vertical"
              aria-label="Resize side panel"
              onPointerDown={startResize}
              onDoubleClick={resetWidth}
              className="absolute inset-y-0 -left-1 z-10 w-2 cursor-col-resize hover:bg-primary/20"
            />
            <div className="min-w-0 flex-1">
              <LocalSidePanel
                repoId={repository.id}
                sessionId={session.id}
                root={root}
                branch={branch}
                onGitChanged={refreshBranch}
                plan={plan}
                onApprovePlan={approvePlan}
                streaming={chat.isStreaming}
                refreshSignal={refreshSignal}
                focus={panelFocus}
              />
            </div>
          </div>
        )}
      </div>
      {cloudProject && (
        <ContinueInCloudDialog
          open={handingOff}
          repository={repository}
          session={session}
          project={cloudProject}
          onClose={() => setHandingOff(false)}
          onStarted={id => { setHandingOff(false); onContinueInCloud?.(id) }}
        />
      )}
      {ws && (
        <ReintegrateDialog
          open={reintegrating}
          repoId={repository.id}
          sessionId={session.id}
          workspaceBranch={ws.branch}
          sourceBranch={ws.sourceBranch}
          onClose={() => setReintegrating(false)}
          onAskAgent={text => chat.send(text, { mode, autoApprove })}
          onDone={() => setRefreshSignal(n => n + 1)}
        />
      )}
    </div>
  )
}
