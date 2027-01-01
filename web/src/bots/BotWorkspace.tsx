import { useCallback, useMemo, useRef, useState } from 'react'
import { Loader2, PanelRight, Pause, Play, Trash2, X } from 'lucide-react'

import { BOT_APP, botAttachmentMessage, fetchBotBrowserStatus, startBotBrowser, deleteBot, downloadBotFile, listBotFiles, pauseBot, readBotFileContent, resumeBot, type BotView } from '@/api/bots'
import { roleSessionId as roleSessionIdOf } from '@/api/code'
import AgentTabs, { LEAD_TAB } from '@/agents/AgentTabs'
import AgentWorkspaceLayout, { type AgentPanelTab } from '@/agents/AgentWorkspaceLayout'
import { tabRolesFromRun } from '@/agents/types'
import useAgentChat from '@/agents/useAgentChat'
import { Button } from '@/components/ui/button'
import BrowserPane from '@/code/BrowserPane'
import CodeTranscript from '@/code/CodeTranscript'
import FilesPane from '@/code/FilesPane'
import SessionStartupOverlay from '@/code/SessionStartupOverlay'
import { startupVisible } from '@/code/sessionStartup'
import { cn } from '@/lib/utils'
import BotActivityPanel from './BotActivityPanel'
import BotComposer from './BotComposer'
import BotIdentityPanel from './BotIdentityPanel'
import BotRoutinesPanel from './BotRoutinesPanel'
import BotTeamPanel from './BotTeamPanel'
import RoleBrief from './RoleBrief'
import { BOT_LEAD_LABEL, BotPanelTab, fromBotTeam, openItemCount } from './agentView'
import useBotAttachments from './useBotAttachments'
import useBotCompute from './useBotCompute'
import useBotLive from './useBotLive'

export interface BotWorkspaceProps {
  bot: BotView
  theme: 'dark' | 'light'
  /** The Bot changed (status, deleted): the roster reloads. */
  onChanged: () => void
  onDeleted: () => void
}

const TAB_KEY = 'astonish-bot-tab:'
function loadTab(botId: string): string {
  try { return window.sessionStorage.getItem(TAB_KEY + botId) ?? LEAD_TAB } catch { return LEAD_TAB }
}

/** No per-turn flags for Bot turns. */
type BotTurnOpts = Record<string, never>
const NO_OPTS: BotTurnOpts = {}

/** A Bot: Lead + agent tabs, transcript, composer, and the five-tab right panel. */
export default function BotWorkspace({ bot: initial, onChanged, onDeleted }: BotWorkspaceProps) {
  const [panelOpen, setPanelOpen] = useState(true)
  const [panelTab, setPanelTab] = useState<string>(BotPanelTab.Activity)
  const live = useBotLive(initial, panelOpen && panelTab === BotPanelTab.Activity, onChanged)
  const { bot, team } = live
  const run = useMemo(() => fromBotTeam(team), [team])
  const roles = useMemo(() => (run ? tabRolesFromRun(run) : []), [run])

  const [tab, setTabState] = useState(() => loadTab(bot.id))
  const [tabBot, setTabBot] = useState(bot.id)
  // roleWork: the work whose conversation a specialist tab shows when it was
  // opened from a work card (null: the role's current work, as before).
  const [roleWork, setRoleWork] = useState<string | null>(null)
  if (tabBot !== bot.id) { setTabBot(bot.id); setTabState(loadTab(bot.id)); setRoleWork(null) }
  const selectTab = useCallback((id: string) => {
    setTabState(id)
    try { window.sessionStorage.setItem(TAB_KEY + bot.id, id) } catch { /* storage unavailable */ }
  }, [bot.id])
  const setTab = useCallback((id: string) => { setRoleWork(null); selectTab(id) }, [selectTab])
  const openWorkRole = useCallback((roleId: string, work: string) => { setRoleWork(work); selectTab(roleId) }, [selectTab])
  const roleSessionId = tab !== LEAD_TAB
    ? (roleWork != null ? run?.roles[tab]?.sessions?.[roleWork] ?? '' : roleSessionIdOf(run?.roles[tab]))
    : ''
  // A work deleted while its conversation is open: back to the role's
  // current conversation.
  if (roleWork != null && run && !run.works?.some(w => w.id === roleWork)) setRoleWork(null)
  const roleWorkTitle = roleWork != null ? (run?.works?.find(w => w.id === roleWork)?.title ?? roleWork) : null
  const viewingRole = tab !== LEAD_TAB && !!roleSessionId
  const viewedRole = viewingRole ? run?.pack.roles.find(r => r.id === tab) : undefined

  const sessionStatus = bot.session?.status
  const chat = useAgentChat<BotTurnOpts>(bot.sessionId, {
    appName: BOT_APP, watch: true, ready: sessionStatus !== 'starting', onTurnDone: live.reloadTeam, reloadKey: run?.updatedAt,
  })
  const roleChat = useAgentChat<BotTurnOpts>(roleSessionId, { appName: BOT_APP, readOnly: true, watch: true, reloadKey: run?.updatedAt })

  const [input, setInput] = useState('')
  const inputRef = useRef<HTMLTextAreaElement>(null)
  const [busy, setBusy] = useState<null | 'pause' | 'resume' | 'delete'>(null)
  const [actionError, setActionError] = useState<string | null>(null)
  const [confirmDelete, setConfirmDelete] = useState(false)
  const paused = bot.status === 'paused' || sessionStatus === 'paused'
  const starting = !!bot.session && startupVisible(bot.session)

  // Computer: the Code Cloud Computer pane on the Bot's container. A human
  // step opens it with its reason and Done.
  const compute = useBotCompute(bot.id, chat.messages, run, chat.loading, !paused)
  // The Computer pane's session argument is ignored: the Bot's own route
  // reads its computer's browser (owner-checked).
  const computeApi = useMemo(() => ({ status: () => fetchBotBrowserStatus(initial.id), start: () => startBotBrowser(initial.id) }), [initial.id])
  // Browser activity only marks the tab (the user's panel is not taken over);
  // a human step opens it.
  const browserLive = compute.signal > 0 && panelTab !== BotPanelTab.Computer
  const requestKey = compute.request?.id ?? null
  const [seenRequest, setSeenRequest] = useState<string | null>(null)
  if (requestKey !== seenRequest) {
    setSeenRequest(requestKey)
    if (requestKey) { setPanelOpen(true); setPanelTab(BotPanelTab.Computer) }
  }


  const prefill = useCallback((text: string) => {
    setTab(LEAD_TAB)
    setInput(text)
    window.setTimeout(() => inputRef.current?.focus(), 0)
  }, [setTab])

  const lifecycle = async (kind: 'pause' | 'resume' | 'delete') => {
    setBusy(kind)
    setActionError(null)
    try {
      if (kind === 'delete') {
        await deleteBot(bot.id)
        onDeleted()
        return
      }
      live.setBot(await (kind === 'pause' ? pauseBot(bot.id) : resumeBot(bot.id)))
      onChanged()
    } catch (err) {
      setActionError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(null)
      setConfirmDelete(false)
    }
  }

  const attachments = useBotAttachments(bot.id)
  const [filesRefresh, setFilesRefresh] = useState(0)
  const send = async () => {
    if (viewingRole || attachments.uploading) return
    const text = input
    if (!text.trim() && attachments.files.length === 0) return
    let message = text
    if (attachments.files.length > 0) {
      // Upload into the Bot's computer first (this also resumes a paused
      // Bot), then tell the Lead where the files are.
      let uploads
      try {
        uploads = await attachments.uploadAll()
      } catch {
        return // the composer shows the error; text and the remaining files stay
      }
      message = botAttachmentMessage(text, uploads)
      setFilesRefresh(n => n + 1)
    }
    // Sending to a paused Bot resumes it on the server.
    chat.send(message, NO_OPTS)
    setInput('')
    if (paused) window.setTimeout(live.reloadBot, 500)
  }

  // The user finished the requested step: end exactly that share on the
  // server. The agent that asked watches the page and continues; nothing
  // starts a new chat turn here (that could replace one still running).
  const humanDone = () => { void compute.finish() }

  const open = openItemCount(run)
  const panelTabs: AgentPanelTab[] = panelOpen ? [
    { id: BotPanelTab.Activity, label: 'Activity', badge: open > 0 ? open : undefined, render: () => (
      <BotActivityPanel botId={bot.id} botName={bot.name} run={run} loading={live.teamLoading} error={live.teamError} onRetry={live.reloadTeam} onTeamView={live.setTeam} onOpenRole={setTab} onOpenWorkRole={openWorkRole} />
    ) },
    { id: BotPanelTab.Team, label: 'Team', render: () => (
      <BotTeamPanel botId={bot.id} run={run} proposals={team?.proposals ?? []} onOpenRole={setTab} onEditInChat={prefill} onTeamView={live.setTeam} lead={team?.lead} />
    ) },
    { id: BotPanelTab.Files, label: 'Files', render: () => (
      <FilesPane sessionId={bot.id} visible={panelTab === BotPanelTab.Files} refreshSignal={filesRefresh} list={listBotFiles} read={readBotFileContent} download={downloadBotFile} />
    ) },
    { id: BotPanelTab.Computer, label: 'Computer', badge: compute.request ? '!' : browserLive ? '●' : undefined, render: () => (
      <BrowserPane
        sessionId={bot.sessionId}
        visible={panelTab === BotPanelTab.Computer}
        running={!paused && sessionStatus === 'running'}
        activitySignal={compute.signal}
        humanRequest={compute.request?.reason}
        onHumanDone={humanDone}
        humanDoneBusy={compute.finishing}
        humanDoneError={compute.finishError}
        humanNotice={compute.processLocal ? 'This deployment runs several API servers: a step an agent asks you to do in the browser may not show here. Human browser steps need a single API server.' : null}
        api={computeApi}
      />
    ) },
    { id: BotPanelTab.Routines, label: 'Routines', render: () => (
      <BotRoutinesPanel botId={bot.id} botName={bot.name} visible={panelTab === BotPanelTab.Routines} />
    ) },
    { id: BotPanelTab.Identity, label: 'Identity', render: () => (
      <BotIdentityPanel botId={bot.id} visible={panelTab === BotPanelTab.Identity} onEditInChat={prefill} />
    ) },
  ] : []

  const pill = paused ? { label: 'Paused', className: 'bg-muted text-muted-foreground' }
    : starting ? { label: 'Starting', className: 'animate-pulse bg-primary/15 text-primary' }
      : sessionStatus === 'error' ? { label: 'Error', className: 'bg-destructive/15 text-destructive' }
        : { label: 'Active', className: 'bg-[color:var(--success-soft,var(--item-hover))] text-[color:var(--success)]' }

  const header = (
    <header className="flex h-12 shrink-0 items-center gap-3 border-b border-border px-4">
      <h1 className="min-w-0 truncate text-sm font-semibold text-foreground" title={bot.name}>{bot.name}</h1>
      <span className={cn('rounded-full px-2 py-0.5 text-[10px] font-medium', pill.className)} data-testid="bot-status">{pill.label}</span>
      <div className="flex-1" />
      {actionError && <span className="max-w-xs truncate text-xs text-destructive" role="alert">{actionError}</span>}
      {paused ? (
        <Button size="sm" variant="outline" onClick={() => { void lifecycle('resume') }} disabled={busy !== null}>
          {busy === 'resume' ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Play className="size-3.5" aria-hidden />} Resume
        </Button>
      ) : (
        <Button size="sm" variant="ghost" onClick={() => { void lifecycle('pause') }} disabled={busy !== null || starting}>
          {busy === 'pause' ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Pause className="size-3.5" aria-hidden />} Pause
        </Button>
      )}
      {confirmDelete ? (
        <span className="inline-flex items-center gap-1">
          <Button size="sm" variant="destructive" onClick={() => { void lifecycle('delete') }} disabled={busy !== null}>
            {busy === 'delete' ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Trash2 className="size-3.5" aria-hidden />} Delete Bot
          </Button>
          <Button size="sm" variant="ghost" aria-label="Cancel delete" onClick={() => setConfirmDelete(false)}><X className="size-3.5" aria-hidden /></Button>
        </span>
      ) : (
        <Button size="sm" variant="ghost" aria-label="Delete Bot" title="Delete Bot" onClick={() => setConfirmDelete(true)} disabled={busy !== null}>
          <Trash2 className="size-3.5" aria-hidden />
        </Button>
      )}
      <Button size="sm" variant="ghost" aria-label="Toggle panel" aria-pressed={panelOpen} onClick={() => setPanelOpen(o => !o)}>
        <PanelRight className="size-3.5" aria-hidden />
      </Button>
    </header>
  )

  const downloadFile = useCallback((path: string) => downloadBotFile(bot.id, path), [bot.id])
  const workspace = bot.session?.workspace
  const transcript = viewingRole ? (
    <div className="flex h-full min-h-0 flex-col">
      {roleWorkTitle != null && (
        <div className="shrink-0 border-b border-border px-4 py-1.5 text-xs text-muted-foreground" data-testid="bot-role-work">
          Work: <span className="font-medium text-foreground">{roleWorkTitle}</span>
        </div>
      )}
      {viewedRole && (viewedRole.description || viewedRole.instructions) && (
        <div className="shrink-0 border-b border-border px-4 py-2 text-xs" data-testid="bot-role-header">
          <RoleBrief roleId={`tab-${viewedRole.id}`} description={viewedRole.description} instructions={viewedRole.instructions} />
        </div>
      )}
      <div className="flex min-h-0 flex-1 flex-col">
        <CodeTranscript key={roleSessionId} emptyText="This agent has not been given work yet." messages={roleChat.messages} isStreaming={roleChat.isStreaming} loading={roleChat.loading} container={bot.session?.container} onDownloadFile={downloadFile} workspace={workspace} />
      </div>
    </div>
  ) : (
    <CodeTranscript
      emptyText={`Tell ${bot.name} what you need.`}
      messages={chat.messages}
      isStreaming={chat.isStreaming}
      loading={chat.loading}
      container={bot.session?.container}
      onDownloadFile={downloadFile}
      workspace={workspace}
      onAnswerQuestion={(id, answer) => chat.answerQuestion(id, answer, NO_OPTS)}
      onRetry={chat.lastUserText ? () => chat.send(chat.lastUserText!, NO_OPTS) : undefined}
    />
  )

  return (
    <AgentWorkspaceLayout
      header={header}
      overlay={starting && bot.session ? <SessionStartupOverlay session={bot.session} onRetry={async () => { live.reloadBot() }} /> : undefined}
      tabs={roles.length > 0 ? <AgentTabs leadLabel={BOT_LEAD_LABEL} roles={roles} selected={viewingRole ? tab : LEAD_TAB} onSelect={setTab} /> : undefined}
      transcript={transcript}
      composer={(
        <BotComposer
          ref={inputRef}
          botName={bot.name}
          value={input}
          onChange={setInput}
          onSend={() => { void send() }}
          onStop={chat.stop}
          streaming={chat.isStreaming}
          readOnly={viewingRole}
          paused={paused}
          resuming={busy === 'resume'}
          onResume={() => { void lifecycle('resume') }}
          disabled={starting}
          files={attachments.files}
          onAddFiles={attachments.add}
          onRemoveFile={attachments.remove}
          uploadProgress={attachments.progress}
          uploadError={attachments.error}
        />
      )}
      panelTabs={panelTabs}
      panelTab={panelTab}
      onPanelTabChange={setPanelTab}
      panelWidthKey="astonish-bot-panel-width"
      panelLabel="Bot panel"
    />
  )
}
