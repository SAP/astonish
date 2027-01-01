import { lazy, Suspense, useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { Loader2, RefreshCw } from 'lucide-react'

import { Button } from '@/components/ui/button'
import CliInstallBanner from './CliInstallBanner'
import { setPendingTurn } from '@/code/pendingTurn'
import DesktopHome, { type DesktopSelection } from './DesktopHome'
import type { LocalStartRequest } from './LocalHome'
import RepositoriesSidebar from './RepositoriesSidebar'
import {
  addRepository, createSession, engineLogs, fetchConfigSummary, fetchHealth, getEngineInfo, isEngineLost, listRepositories,
  onEngineTerminated, pickFolder, removeRepository, resetEngineInfo, restartEngine, setSessionModel,
  EngineError, LocalSessionError, type ConfigSummary, type Repository,
} from './localEngine'
import { READ_ONLY_TEXT } from './localTransport'
import { STOP_FIRST_TEXT } from './SidebarSessionRow'
import type { RepositoryOpenTarget } from './RepositoriesSidebar'
import { openRepository } from './localWorkbench'
import useDesktopLifecycle from './useDesktopLifecycle'
import useLocalSessions from './useLocalSessions'
import { listen } from '@tauri-apps/api/event'
import { applyAppearance, loadAppearance } from './appearance'
import { isTauri } from './localEngine'
import SettingsView from './settings/SettingsView'
import { SettingsSection, SETTINGS_SECTIONS, type SettingsSectionId } from './settings/settingsSections'
import SetupView from './settings/SetupView'
import TitleBar from './TitleBar'
import ConnectDialog from './ConnectDialog'
import { disconnectPlatform, fetchPlatform, hostOf, lacksToolScope, PlatformState, type PlatformInfo } from './localPlatform'
import { PLATFORM_EXPIRED_EVENT } from './remotePlatform'
import { PlatformExpiredBanner, PlatformNoToolsBanner } from './platformBanners'
import { StudioChatSurface } from '@/components/StudioChat'
import { DOWNLOAD_SAVED_EVENT } from './studioRouter'
import useDocumentTheme from './useDocumentTheme'
import { notifyTurnDone } from './LocalSessionView'
import { UNTITLED_SESSION } from './SidebarSessionRow'
import usePlatformChats, { PlatformChatsStatus } from './usePlatformChats'
import usePlatformTeams from './usePlatformTeams'
import { AppSection, isAppSection, visibleSections, type AppSectionId } from './appSections'
import ChatSidebar from './ChatSidebar'
import AppsSection from './AppsSection'
import BotsSection from './BotsSection'
import { loadSection, saveSection } from './desktopPrefs'
import { CODE_CLOUD_APP, createProjectSession, type CodeProject } from '@/api/code'
import { matchCloudProject } from './cloudMatch'
import useCodeCloud from '@/code/useCodeCloud'
import CodeCloudMain from '@/code/CodeCloudMain'
import CloudGroup from './CloudGroup'
import useCloudSelection from './useCloudSelection'
import { CloudAccess, cloudAccessOf, CloudView, CodeView, SidebarConnection, type SidebarConnectionId } from './cloudSelection'
import { CODE_SCOPE } from './localPlatform'
import { SCOPE_MISSING_EVENT, scopeOfEvent, setDesktopPlatformUrl } from './studioRouter'

// Studio's own chat (the same component as the web), loaded on first use.
const StudioChat = lazy(() => import('@/components/StudioChat'))

// Light/dark and brand before the first render.
applyAppearance(loadAppearance())

/** The app's top-level screens. */
export const AppView = {
  Home: 'home',
  Settings: 'settings',
  Setup: 'setup',
} as const
export type AppViewId = typeof AppView[keyof typeof AppView]

export const OPEN_SETTINGS_EVENT = 'app://open-settings'

function isSection(v: string | undefined): v is SettingsSectionId {
  return !!v && SETTINGS_SECTIONS.some(s => s.id === v)
}

/** What the Chat section shows: an open or a new chat. */
export const PlatformChatKind = {
  Chat: 'chat',
  New: 'new',
} as const
export type PlatformChatSelection =
  | { kind: typeof PlatformChatKind.Chat; sessionId: string }
  | { kind: typeof PlatformChatKind.New }

/** Delay of the second chat-list refresh after a turn (the platform sets the title). */
const TITLE_REFRESH_MS = 1500

export const EngineStatus = {
  Connecting: 'connecting',
  Ready: 'ready',
  Failed: 'failed',
} as const
export type EngineStatusId = typeof EngineStatus[keyof typeof EngineStatus]

const NOTICE_MS = 3000
/** How long a saved platform section waits for the first platform read. */
export const PLATFORM_CHECK_MS = 1500

/** ⌘ on the Mac, Ctrl elsewhere (section shortcuts). */
const IS_MAC = typeof navigator !== 'undefined' && /Mac|iPhone|iPad/i.test(navigator.platform || navigator.userAgent || '')

function message(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

/** User-facing text for a failed session rename or delete. */
export function sessionActionError(err: unknown): string {
  if (err instanceof EngineError) {
    if (err.code === LocalSessionError.ReadOnly) return READ_ONLY_TEXT
    if (err.code === LocalSessionError.Busy) return STOP_FIRST_TEXT
    // 409 with a message: the workspace is in use elsewhere (or similar).
    if (err.status === 409) return err.message
    if (err.status === 404) return 'This session no longer exists.'
  }
  return message(err)
}

export default function DesktopApp() {
  const [status, setStatus] = useState<EngineStatusId>(EngineStatus.Connecting)
  const [failure, setFailure] = useState<string>('')
  const [logs, setLogs] = useState<string[]>([])
  const [repositories, setRepositories] = useState<Repository[]>([])
  const [loadingRepos, setLoadingRepos] = useState(true)
  const [config, setConfig] = useState<ConfigSummary | null>(null)
  const [configError, setConfigError] = useState<string | null>(null)
  const [selection, setSelection] = useState<DesktopSelection | null>(null)
  const selectedId = selection?.repoId ?? null
  const [streamingSessionId, setStreamingSessionId] = useState<string | null>(null)
  const [creatingRepoId, setCreatingRepoId] = useState<string | null>(null)
  const [startError, setStartError] = useState<string | null>(null)
  const [notice, setNotice] = useState<string | null>(null)
  const [listError, setListError] = useState<string | null>(null)
  const noticeTimer = useRef<number | undefined>(undefined)
  const [attempt, setAttempt] = useState(0)
  const [view, setView] = useState<AppViewId>(AppView.Home)
  const [settingsSection, setSettingsSection] = useState<SettingsSectionId>(SettingsSection.Models)
  const [setupDeferred, setSetupDeferred] = useState(false)
  const [engineVersion, setEngineVersion] = useState('')
  const [platform, setPlatform] = useState<PlatformInfo | null>(null)
  const [connectOpen, setConnectOpen] = useState(false)
  const [connectUrl, setConnectUrl] = useState<string | undefined>(undefined)
  const [chatSel, setChatSel] = useState<PlatformChatSelection | null>(null)
  // Sections (D10): Code, plus the platform ones while signed in. Each keeps
  // its own selection.
  const [section, setSectionState] = useState<AppSectionId>(() => {
    const saved = loadSection()
    return isAppSection(saved) ? saved : AppSection.Code
  })
  const setSection = useCallback((id: AppSectionId) => { setSectionState(id); saveSection(id) }, [])
  const titleTimer = useRef<number | undefined>(undefined)
  useEffect(() => () => window.clearTimeout(titleTimer.current), [])
  useDesktopLifecycle()

  const openSettings = useCallback((section?: string) => {
    if (isSection(section)) setSettingsSection(section)
    setView(AppView.Settings)
  }, [])
  const refreshConfig = useCallback(() => {
    fetchConfigSummary().then(c => { setConfig(c); setConfigError(null) }).catch(err => setConfigError(message(err)))
  }, [])
  // The platform connection is optional. A 501 (no platform support) keeps
  // it unknown; any other failure shows Connect so the user can still sign in.
  // platformChecked: the first platform read answered (also 501), so the
  // saved section can be shown without first flashing Code.
  const [platformChecked, setPlatformChecked] = useState(false)
  const refreshPlatform = useCallback((isCancelled: () => boolean = () => false) => {
    fetchPlatform()
      .then(p => { if (!isCancelled()) { setPlatform(p); setPlatformChecked(true) } })
      .catch(err => {
        if (isCancelled()) return
        setPlatformChecked(true)
        if (err instanceof EngineError && err.status === 501) return
        console.warn('Could not read the platform connection:', err)
        setPlatform(prev => prev ?? { state: PlatformState.Disconnected })
      })
  }, [])
  // A platform call through the gateway was refused as expired: re-read the
  // state so the title bar shows Sign in again right away.
  useEffect(() => {
    const onExpired = () => refreshPlatform()
    window.addEventListener(PLATFORM_EXPIRED_EVENT, onExpired)
    return () => window.removeEventListener(PLATFORM_EXPIRED_EVENT, onExpired)
  }, [refreshPlatform])

  // The Code tab's Cloud half (Code Cloud): which half shows, the Cloud page
  // and the collapsed groups. Choosing a Local item shows the Local half.
  const cloudNav = useCloudSelection()
  const { showLocal } = cloudNav
  const [codeQuery, setCodeQuery] = useState('')
  // Selecting a repository shows its start page; sessions open from the sidebar.
  const selectRepo = useCallback((id: string) => { setStartError(null); setSelection({ repoId: id, sessionId: null }); showLocal() }, [showLocal])
  // The sidebar + opens the repository's start page and focuses its composer;
  // the session is created by the first message there (current branch or a
  // new workspace), so no empty session or unused workspace is ever made.
  const [composeSignal, setComposeSignal] = useState(0)
  const newSession = useCallback((id: string) => {
    selectRepo(id)
    setComposeSignal(n => n + 1)
  }, [selectRepo])
  const openSession = useCallback((repoId: string, sessionId: string) => { setStartError(null); setSelection({ repoId, sessionId }); showLocal() }, [showLocal])

  const showNotice = useCallback((text: string) => {
    setNotice(text)
    window.clearTimeout(noticeTimer.current)
    noticeTimer.current = window.setTimeout(() => setNotice(null), NOTICE_MS)
  }, [])
  useEffect(() => () => window.clearTimeout(noticeTimer.current), [])
  // A file saved from a chat (Download, PDF, DOCX) lands in Downloads.
  useEffect(() => {
    const onSaved = (e: Event) => showNotice(`Saved to ${(e as CustomEvent<string>).detail}`)
    window.addEventListener(DOWNLOAD_SAVED_EVENT, onSaved)
    return () => window.removeEventListener(DOWNLOAD_SAVED_EVENT, onSaved)
  }, [showNotice])

  // The engine died after it was ready (Tauri event or a network failure):
  // forget the cached URL/token and show the failure screen with Retry.
  const engineLost = useCallback(async (reason: string) => {
    resetEngineInfo()
    setFailure(reason)
    setLogs(await engineLogs())
    setStatus(EngineStatus.Failed)
  }, [])

  useEffect(() => {
    let unlisten: (() => void) | undefined
    let disposed = false
    onEngineTerminated(reason => { void engineLost(reason) })
      .then(fn => { if (disposed) fn(); else unlisten = fn })
      .catch(() => {})
    return () => { disposed = true; unlisten?.() }
  }, [engineLost])

  // Server answers become inline errors; an unreachable engine is a failure.
  const handleError = useCallback((err: unknown) => {
    if (isEngineLost(err)) {
      void engineLost('The local engine stopped responding.')
      return
    }
    setListError(message(err))
  }, [engineLost])

  const reload = useCallback(async () => {
    setLoadingRepos(true)
    try {
      const list = await listRepositories()
      setRepositories(list)
      setListError(null)
      setSelection(prev => (prev && list.some(r => r.id === prev.repoId) ? prev : list[0] ? { repoId: list[0].id, sessionId: null } : null))
    } catch (err) {
      handleError(err)
    } finally {
      setLoadingRepos(false)
    }
  }, [handleError])

  useEffect(() => {
    let cancelled = false
    setStatus(EngineStatus.Connecting)
    ;(async () => {
      try {
        await getEngineInfo()
        const health = await fetchHealth()
        if (cancelled) return
        setEngineVersion(health.version ?? '')
        setStatus(EngineStatus.Ready)
        setConfig(null)
        setConfigError(null)
        fetchConfigSummary()
          .then(c => {
            if (cancelled) return
            setConfig(c)
            if (c.needsSetup) setView(v => (v === AppView.Home ? AppView.Setup : v))
          })
          .catch(err => { if (!cancelled) setConfigError(message(err)) })
        setPlatform(null)
        setPlatformChecked(false)
        refreshPlatform(() => cancelled)
        // A platform read that hangs must not keep a saved platform section
        // blank: show Code after a short wait (the read can still finish).
        window.setTimeout(() => { if (!cancelled) setPlatformChecked(true) }, PLATFORM_CHECK_MS)
        void reload()
      } catch (err) {
        if (cancelled) return
        setFailure(message(err))
        setLogs(await engineLogs())
        setStatus(EngineStatus.Failed)
      }
    })()
    return () => { cancelled = true }
  }, [attempt, reload, refreshPlatform])

  // The section switch for the keyboard handler (by tab index): set while the
  // main screen or Settings shows (not the first-run setup).
  const sectionSwitchRef = useRef<((index: number) => boolean) | null>(null)
  // ⌘, and the app menu's Settings… open Settings; Escape leaves it.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.metaKey && e.key === ',') {
        e.preventDefault()
        openSettings()
        return
      }
      // ⌘1, ⌘2, … (Ctrl on other systems) switch to the visible sections in
      // title-bar order; not while a dialog or menu is open over the window.
      const mod = IS_MAC ? e.metaKey && !e.ctrlKey : e.ctrlKey && !e.metaKey
      if (mod && !e.shiftKey && !e.altKey && /^[1-9]$/.test(e.key) && sectionSwitchRef.current
        && !document.querySelector('[role="dialog"], [role="alertdialog"], [data-radix-popper-content-wrapper]')) {
        if (sectionSwitchRef.current(Number(e.key) - 1)) e.preventDefault()
        return
      }
      if (e.key === 'Escape' && view === AppView.Settings && !document.querySelector('[role="dialog"], [data-radix-popper-content-wrapper]')) {
        setView(AppView.Home)
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [openSettings, view])
  useEffect(() => {
    if (!isTauri()) return
    let unlisten: (() => void) | undefined
    let disposed = false
    listen(OPEN_SETTINGS_EVENT, () => openSettings())
      .then(fn => { if (disposed) fn(); else unlisten = fn })
      .catch(() => {})
    return () => { disposed = true; unlisten?.() }
  }, [openSettings])

  const retry = useCallback(async () => {
    setStatus(EngineStatus.Connecting)
    try {
      await restartEngine()
    } catch {
      /* the next connect attempt reports the failure */
    }
    setAttempt(a => a + 1)
  }, [])

  const add = useCallback(async () => {
    setListError(null)
    let path: string | null
    try {
      path = await pickFolder()
    } catch (err) {
      setListError(message(err))
      return
    }
    if (!path) return
    try {
      const result = await addRepository(path)
      if (result.status === 'duplicate') showNotice('Already added')
      await reload()
      selectRepo(result.repository.id)
    } catch (err) {
      handleError(err)
    }
  }, [reload, showNotice, handleError, selectRepo])

  // Session list failures: a lost engine shows the failure screen; HTTP
  // errors stay inline in the sessions view.
  const sessionError = useCallback((err: unknown) => {
    if (isEngineLost(err)) void engineLost('The local engine stopped responding.')
  }, [engineLost])

  const sessions = useLocalSessions(repositories, sessionError)
  const activeSessionId = selection?.sessionId ?? null
  const onStreamingChange = useCallback((streaming: boolean) => {
    setStreamingSessionId(streaming ? activeSessionId : null)
  }, [activeSessionId])

  // New session from the sidebar "+" (empty session) or from the start page
  // (the prompt becomes the session's first turn).
  const startSession = useCallback(async (repoId: string, first?: LocalStartRequest) => {
    setCreatingRepoId(repoId)
    setStartError(null)
    try {
      const s = first?.workspace ? await createSession(repoId, { workspace: first.workspace }) : await createSession(repoId)
      if (first?.model) {
        // The start page's pick applies to this new session only.
        try {
          await setSessionModel(repoId, s.id, first.model.provider, first.model.model, first.mode)
        } catch (err) {
          if (isEngineLost(err)) throw err
          setStartError(message(err))
        }
      }
      if (first) setPendingTurn({ sessionId: s.id, text: first.text, mode: first.mode, autoApprove: first.autoApprove, attachments: first.attachments })
      sessions.add(repoId, s)
      setSelection({ repoId, sessionId: s.id })
    } catch (err) {
      if (isEngineLost(err)) void engineLost('The local engine stopped responding.')
      else {
        setStartError(message(err))
        setSelection({ repoId, sessionId: null })
      }
    } finally {
      setCreatingRepoId(null)
    }
  }, [sessions, engineLost])

  // Rename/delete from a sidebar row: a lost engine shows the failure
  // screen; other errors are rethrown as readable text for the row.
  const renameSession = useCallback(async (repoId: string, sessionId: string, title: string) => {
    try {
      await sessions.rename(repoId, sessionId, title)
    } catch (err) {
      if (isEngineLost(err)) { void engineLost('The local engine stopped responding.'); return }
      throw new Error(sessionActionError(err), { cause: err })
    }
  }, [sessions, engineLost])

  const deleteSession = useCallback(async (repoId: string, sessionId: string) => {
    try {
      await sessions.remove(repoId, sessionId)
      setSelection(prev => (prev && prev.sessionId === sessionId ? { repoId: prev.repoId, sessionId: null } : prev))
    } catch (err) {
      if (isEngineLost(err)) { void engineLost('The local engine stopped responding.'); return }
      throw new Error(sessionActionError(err), { cause: err })
    }
  }, [sessions, engineLost])

  const openRepo = useCallback(async (id: string, target: RepositoryOpenTarget) => {
    try {
      await openRepository(id, target)
    } catch (err) {
      handleError(err)
    }
  }, [handleError])

  const remove = useCallback(async (id: string) => {
    try {
      await removeRepository(id)
      await reload()
    } catch (err) {
      handleError(err)
    }
  }, [reload, handleError])

  const signOut = useCallback(async () => {
    setPlatform(await disconnectPlatform())
  }, [])
  const platformChats = usePlatformChats(status === EngineStatus.Ready ? platform : null)
  const { refresh: refreshChats } = platformChats
  const onConnected = useCallback((p: PlatformInfo) => {
    setPlatform(p)
    showNotice(`Connected to ${hostOf(p.url ?? '')} as ${p.email ?? ''}`)
    refreshChats()
  }, [showNotice, refreshChats])
  const openConnect = useCallback(() => { setConnectUrl(undefined); setConnectOpen(true) }, [])
  const signInAgain = useCallback(() => { setConnectUrl(platform?.url || undefined); setConnectOpen(true) }, [platform?.url])
  // Signing out (here or elsewhere) closes an open platform chat; an expired
  // sign-in keeps it open behind its banner so nothing typed is lost.
  // A sign-in saved before the engine recorded scopes learns them at its
  // first token refresh (the first chat call): re-read the platform then so
  // a sign-in without tool permission shows its notice.
  // Once per platform URL: an older server never reports scopes. If the
  // engine's access token is still fresh at that point no refresh happened,
  // the scopes stay unknown (counted as allowed) and the notice appears only
  // after a later re-read (Connect dialog, expiry).
  const scopesKnown = !!platform?.scopes
  const chatsReady = platformChats.status === PlatformChatsStatus.Ready
  const scopeProbe = useRef('')
  const probeUrl = platform?.url ?? ''
  useEffect(() => {
    if (!chatsReady || scopesKnown || scopeProbe.current === probeUrl) return
    scopeProbe.current = probeUrl
    refreshPlatform()
  }, [chatsReady, scopesKnown, probeUrl, refreshPlatform])
  const platformState = platform?.state
  useEffect(() => {
    if (platformState === PlatformState.Disconnected) setChatSel(null)
  }, [platformState])
  const chatHost = hostOf(platform?.url ?? '')
  const openChat = useCallback((id: string) => setChatSel({ kind: PlatformChatKind.Chat, sessionId: id }), [])
  const onChatTurnDone = useCallback(() => {
    refreshChats()
    window.clearTimeout(titleTimer.current)
    titleTimer.current = window.setTimeout(refreshChats, TITLE_REFRESH_MS)
  }, [refreshChats])
  const openChatId = chatSel?.kind === PlatformChatKind.Chat ? chatSel.sessionId : null
  // An expired sign-in clears the list, but an open chat keeps its title.
  const listedTitle = openChatId ? platformChats.chats.find(c => c.id === openChatId)?.title : undefined
  const [keptTitle, setKeptTitle] = useState({ id: '', title: '' })
  useEffect(() => {
    if (openChatId && listedTitle !== undefined) setKeptTitle({ id: openChatId, title: listedTitle })
  }, [openChatId, listedTitle])
  const openChatTitle = listedTitle ?? (keptTitle.id === openChatId ? keptTitle.title : '')
  const { remove: removeChat } = platformChats
  // The team switcher: a new team shows that team's chats, from a new chat.
  const teams = usePlatformTeams(status === EngineStatus.Ready && platform?.state === PlatformState.Connected)
  const { select: selectTeam, rejected: rejectedTeam, clearRejected } = teams
  const switchTeam = useCallback((slug: string) => {
    selectTeam(slug)
    setChatSel(null)
    refreshChats()
  }, [selectTeam, refreshChats])
  useEffect(() => {
    if (!rejectedTeam) return
    showNotice(`You are no longer a member of ${rejectedTeam}`)
    clearRejected()
    setChatSel(null)
    refreshChats()
  }, [rejectedTeam, clearRejected, showNotice, refreshChats])
  // "+" / New chat always opens a fresh composer, even from a new chat.
  const [newChatKey, setNewChatKey] = useState(0)
  const newChat = useCallback(() => { setNewChatKey(n => n + 1); setChatSel({ kind: PlatformChatKind.New }) }, [])
  // Improve with AI (Apps): a new chat that starts from the app's context.
  const [pendingChat, setPendingChat] = useState<{ message: string; systemContext?: string } | null>(null)
  const onPendingChatConsumed = useCallback(() => setPendingChat(null), [])
  // A gateway answer for a missing scope (Apps, Bots): re-read the platform
  // so the section shows its sign-in banner.
  const onScopeMissing = useCallback(() => refreshPlatform(), [refreshPlatform])
  // Code Cloud: the Cloud group of the Code tab, for the active team.
  const cloudAccess = cloudAccessOf(status === EngineStatus.Ready ? platform : null)
  const cloudEnabled = status === EngineStatus.Ready && platform?.state === PlatformState.Connected && cloudAccess === CloudAccess.Available
  const { cloudSel, navigateCloud } = cloudNav
  const cloudSessionId = cloudSel?.view === CloudView.Session ? cloudSel.id ?? '' : ''
  const cloudProjectId = cloudSel?.view === CloudView.Project ? cloudSel.id ?? '' : ''
  const cloud = useCodeCloud({
    sessionId: cloudSessionId, projectId: cloudProjectId, onNavigate: navigateCloud,
    enabled: cloudEnabled, reloadKey: teams.current || 'default',
  })
  // Open in Cloud / Continue in Cloud: only for a repository whose origin
  // matches a Cloud project (the Local and Cloud groups stay separate).
  const cloudProjects = cloud.projects
  const { refresh: refreshCloud, refreshAll: refreshCloudAll } = cloud
  const { selectCloud } = cloudNav
  const selectedRepo = repositories.find(r => r.id === selectedId) ?? null
  const selectedCloudProject = useMemo(
    () => (cloudEnabled && selectedRepo ? matchCloudProject(selectedRepo, cloudProjects) : null),
    [cloudEnabled, selectedRepo, cloudProjects],
  )
  const openCloudSession = useCallback((id: string) => {
    void refreshCloud()
    selectCloud({ view: CloudView.Session, id })
  }, [refreshCloud, selectCloud])
  const onOpenInCloud = useCallback(async (project: CodeProject) => {
    const created = await createProjectSession(project.id)
    refreshCloudAll()
    selectCloud({ view: CloudView.Session, id: created.id })
  }, [refreshCloudAll, selectCloud])
  useEffect(() => {
    const on = (e: Event) => { if (scopeOfEvent(e) === CODE_SCOPE) refreshPlatform() }
    window.addEventListener(SCOPE_MISSING_EVENT, on)
    return () => window.removeEventListener(SCOPE_MISSING_EVENT, on)
  }, [refreshPlatform])
  // "Open in browser" links of the Code Cloud panes go to the signed-in platform.
  const platformUrl = platform?.state === PlatformState.Connected || platform?.state === PlatformState.Expired ? platform.url ?? '' : ''
  useEffect(() => { setDesktopPlatformUrl(platformUrl) }, [platformUrl])
  // StudioChat reports the chat it shows (a new chat gets its id from the
  // first turn's session event; New chat reports null).
  const onChatSessionChange = useCallback((sid: string | null) => {
    setChatSel(cur => {
      if (sid) return cur?.kind === PlatformChatKind.Chat && cur.sessionId === sid ? cur : { kind: PlatformChatKind.Chat, sessionId: sid }
      return cur?.kind === PlatformChatKind.New ? cur : null
    })
  }, [])
  const openChatTitleRef = useRef('')
  useEffect(() => { openChatTitleRef.current = openChatTitle })
  const onStudioTurnDone = useCallback(() => {
    onChatTurnDone()
    if (document.hidden) notifyTurnDone(openChatTitleRef.current || UNTITLED_SESSION)
  }, [onChatTurnDone])
  const deleteChat = useCallback(async (id: string) => {
    await removeChat(id)
    setChatSel(cur => (cur?.kind === PlatformChatKind.Chat && cur.sessionId === id ? null : cur))
  }, [removeChat])
  // The open chat is the one streaming (StudioChat shows one chat at a time).
  const [chatStreaming, setChatStreaming] = useState(false)
  const streamingChatId = chatStreaming ? openChatId : null
  const onChatStreamingChange = useCallback((s: boolean) => setChatStreaming(s), [])
  const theme = useDocumentTheme()

  // Platform sections show while signed in (connected, or expired so the
  // user can sign in again from there); disconnected hides them.
  const signedIn = platform?.state === PlatformState.Connected || platform?.state === PlatformState.Expired
  const sections = visibleSections(status === EngineStatus.Ready && platformChats.status !== PlatformChatsStatus.Hidden && signedIn)
  const shownSection: AppSectionId = sections.some(x => x.id === section) ? section : AppSection.Code
  // Until the platform is known, a saved platform section shows nothing
  // rather than Code for a moment.
  const holdSection = section !== AppSection.Code && !platformChecked
  const switchSection = (id: AppSectionId) => {
    if (!sections.some(x => x.id === id)) return
    setView(AppView.Home)
    setSection(id)
  }
  // Opening Apps or Bots re-reads the platform: the engine then re-checks
  // what the platform offers (a platform upgraded after the sign-in starts
  // offering Apps or Bots), so the banner matches the platform as it is now.
  const scopedShown = view !== AppView.Settings && (shownSection === AppSection.Apps || shownSection === AppSection.Bots)
    ? shownSection : null
  useEffect(() => { if (scopedShown) refreshPlatform() }, [scopedShown, refreshPlatform])
  // Opening the Code tab from another section while signed in re-reads the
  // platform once, so the Cloud group matches what the platform offers now.
  const prevSection = useRef(shownSection)
  const connectedNow = platform?.state === PlatformState.Connected
  useEffect(() => {
    const prev = prevSection.current
    prevSection.current = shownSection
    if (shownSection === AppSection.Code && prev !== AppSection.Code && connectedNow) refreshPlatform()
  }, [shownSection, connectedNow, refreshPlatform])
  const improveApp = (msg: string, systemContext: string) => {
    setPendingChat({ message: msg, systemContext })
    newChat()
    switchSection(AppSection.Chat)
  }
  const sectionSwitchEnabled = status === EngineStatus.Ready && !(view === AppView.Setup && !setupDeferred)
  useEffect(() => {
    sectionSwitchRef.current = sectionSwitchEnabled
      ? (i: number) => { const t = sections[i]; if (!t) return false; switchSection(t.id); return true }
      : null
  })
  const titleBar = (
    <TitleBar
      config={status === EngineStatus.Ready ? config : null}
      configError={status === EngineStatus.Ready ? configError : null}
      onOpenModels={() => openSettings(SettingsSection.Models)}
      onSetup={() => { setSetupDeferred(false); setView(AppView.Setup) }}
      platform={status === EngineStatus.Ready ? platform : null}
      onConnect={openConnect}
      onReconnect={signInAgain}
      onSignOut={signOut}
      sections={status === EngineStatus.Ready && !(view === AppView.Setup && !setupDeferred) ? sections : []}
      section={view === AppView.Settings ? undefined : shownSection}
      onSectionChange={switchSection}
      busySection={streamingChatId && shownSection !== AppSection.Chat ? AppSection.Chat : null}
    />
  )
  const connectDialog = (
    <ConnectDialog open={connectOpen} initialUrl={connectUrl} onConnected={onConnected}
      onOpenChange={o => { setConnectOpen(o); if (!o) refreshPlatform() }} />
  )
  const screen = (body: ReactNode, withConnect = false) => (
    <div className="flex h-screen flex-col bg-background text-foreground">
      {titleBar}
      <div className="flex min-h-0 flex-1">{body}</div>
      {withConnect && connectDialog}
    </div>
  )

  if (status === EngineStatus.Connecting) {
    return screen(
      <div className="flex flex-1 items-center justify-center gap-3 bg-background text-sm text-muted-foreground">
        <Loader2 className="size-5 animate-spin text-primary" aria-hidden /> Starting local engine…
      </div>,
    )
  }

  if (status === EngineStatus.Failed) {
    return screen(
      <div className="flex flex-1 flex-col items-center justify-center gap-4 overflow-y-auto bg-background px-8">
        <h1 className="text-lg font-semibold text-foreground">Local engine failed to start</h1>
        <p className="max-w-xl text-center text-sm text-muted-foreground">{failure}</p>
        {logs.length > 0 && (
          <pre className="max-h-64 w-full max-w-3xl overflow-auto rounded-md border border-border bg-card p-3 text-xs text-muted-foreground">
            {logs.join('\n')}
          </pre>
        )}
        <Button onClick={retry}><RefreshCw /> Retry</Button>
      </div>,
    )
  }

  const selected = repositories.find(r => r.id === selectedId) ?? null
  if (view === AppView.Setup && !setupDeferred) {
    return screen(
      <SetupView
        onDefer={() => { setSetupDeferred(true); setView(AppView.Home); refreshConfig() }}
        onFinish={() => { setView(AppView.Home); refreshConfig() }}
        onAdd={() => { void add() }}
      />,
      true,
    )
  }
  // Settings shows over the sections instead of replacing them, so an open
  // chat or Code session keeps streaming and keeps typed text behind it.
  const inSettings = view === AppView.Settings
  const settingsView = inSettings && (
    <div className="min-w-0 flex-1">
      <SettingsView
        section={settingsSection}
        onSectionChange={setSettingsSection}
        onBack={() => setView(AppView.Home)}
        onConfigChanged={refreshConfig}
        config={config}
        repositories={repositories}
        engineVersion={engineVersion}
      />
    </div>
  )
  // Every visible section stays mounted; the hidden ones keep their state (a
  // streaming chat or Code session, typed text) while another one (or
  // Settings) shows.
  const expired = platform?.state === PlatformState.Expired
  const cloudShown = cloudNav.codeView === CodeView.Cloud && cloudEnabled && !!cloudSel
  const connection: SidebarConnectionId | undefined = !platform ? undefined
    : platform.state === PlatformState.Connected ? SidebarConnection.Connected
      : platform.state === PlatformState.Expired ? SidebarConnection.SignInAgain : SidebarConnection.SignedOut
  const cloudGroup = status === EngineStatus.Ready && platform && (
    <CloudGroup
      access={cloudAccess}
      host={chatHost}
      query={codeQuery}
      data={cloud}
      selection={cloudShown ? cloudSel : null}
      collapsed={cloudNav.collapsed.cloud}
      onToggle={() => cloudNav.toggleGroup('cloud')}
      onSelect={cloudNav.selectCloud}
      onNewProjectSession={id => { void cloud.newProjectSession(id) }}
      onSignIn={signInAgain}
      onConnect={openConnect}
    />
  )
  const chatSection = sections.some(x => x.id === AppSection.Chat) && (
      <div className="flex min-h-0 min-w-0 flex-1" data-section={AppSection.Chat} hidden={inSettings || shownSection !== AppSection.Chat}>
        <ChatSidebar
          host={chatHost}
          notice={notice}
          onOpenSettings={openSettings}
          teams={{ list: teams.teams, current: teams.current, onSelect: switchTeam }}
          chats={{
            status: platformChats.status,
            chats: platformChats.chats,
            error: platformChats.error,
            activeChatId: openChatId,
            streamingChatId,
            host: chatHost,
            onOpen: openChat,
            onNew: newChat,
            onDelete: deleteChat,
            onSignIn: signInAgain,
            onRetry: refreshChats,
          }}
        />
        <main className="flex min-w-0 flex-1 flex-col">
          {/* StudioChat's root is flex-1: it needs a flex parent to fill the
              height (as in the web's App), or its message area collapses. */}
          <div className="flex min-h-0 flex-1 flex-col overflow-hidden" data-testid="studio-chat-host">
            <Suspense fallback={null}>
              <StudioChat
                key={teams.current || 'default'}
                theme={theme}
                surface={StudioChatSurface.Desktop}
                hideSidebar
                isPlatformMode
                userDisplayName={platform?.displayName || platform?.email}
                initialSessionId={openChatId}
                newChatSignal={newChatKey}
                onSessionChange={onChatSessionChange}
                onSessionListChanged={refreshChats}
                onStreamingChange={onChatStreamingChange}
                onTurnDone={onStudioTurnDone}
                pendingChatMessage={pendingChat}
                onPendingChatMessageConsumed={onPendingChatConsumed}
                banner={expired
                  ? <PlatformExpiredBanner host={chatHost} onSignIn={signInAgain} />
                  : lacksToolScope(platform) ? <PlatformNoToolsBanner host={chatHost} onSignIn={signInAgain} /> : null}
                composerDisabled={expired}
              />
            </Suspense>
          </div>
        </main>
      </div>
  )
  const appsSection = sections.some(x => x.id === AppSection.Apps) && (
      <div className="flex min-h-0 min-w-0 flex-1 flex-col" data-section={AppSection.Apps} hidden={inSettings || shownSection !== AppSection.Apps}>
        {notice && (
          <div role="status" className="shrink-0 border-b border-border bg-muted px-4 py-1.5 text-xs text-foreground">{notice}</div>
        )}
        <AppsSection
          theme={theme}
          platform={platform}
          host={chatHost}
          teamKey={teams.current || 'default'}
          onSignIn={signInAgain}
          onImproveApp={improveApp}
          onNotice={showNotice}
          onScopeMissing={onScopeMissing}
        />
      </div>
  )
  const botsSection = sections.some(x => x.id === AppSection.Bots) && (
      <div className="flex min-h-0 min-w-0 flex-1 flex-col" data-section={AppSection.Bots} hidden={inSettings || shownSection !== AppSection.Bots}>
        <BotsSection
          theme={theme}
          platform={platform}
          host={chatHost}
          teamKey={teams.current || 'default'}
          onSignIn={signInAgain}
          onScopeMissing={onScopeMissing}
        />
      </div>
  )
  return screen(
    <>
      <div className="flex min-h-0 min-w-0 flex-1" data-section={AppSection.Code} hidden={inSettings || holdSection || shownSection !== AppSection.Code}>
      <RepositoriesSidebar
        repositories={repositories}
        loading={loadingRepos}
        sessions={sessions.byRepo}
        sessionsLoaded={sessions.loaded}
        selectedId={cloudShown ? null : selectedId}
        activeSessionId={cloudShown ? null : selection?.sessionId ?? null}
        creatingRepoId={creatingRepoId}
        streamingSessionId={streamingSessionId}
        notice={notice}
        error={listError}
        onSelect={selectRepo}
        onOpenSession={openSession}
        onNewSession={newSession}
        onRenameSession={renameSession}
        onDeleteSession={deleteSession}
        onAdd={add}
        onRemove={remove}
        onOpenRepository={(id, target) => { void openRepo(id, target) }}
        onOpenSettings={openSettings}
        connection={connection}
        cloud={cloudGroup}
        localCollapsed={cloudNav.collapsed.local}
        onToggleLocal={() => cloudNav.toggleGroup('local')}
        query={codeQuery}
        onQueryChange={setCodeQuery}
        hasCloudItems={cloudEnabled && (cloud.sessions.length > 0 || cloud.projects.length > 0)}
      />
      <main className="flex min-w-0 flex-1 flex-col">
        <CliInstallBanner />
        {cloudEnabled && cloudSel && (
          <div className="flex min-h-0 flex-1 flex-col" data-app={CODE_CLOUD_APP} data-mode={theme} hidden={!cloudShown} data-testid="code-cloud-main">
            <CodeCloudMain
              data={cloud}
              theme={theme}
              sessionId={cloudSessionId}
              projectId={cloudProjectId}
              subView={cloudSel.view === CloudView.Import || cloudSel.view === CloudView.Processes ? cloudSel.view : ''}
              subKey={cloudSel.subKey ?? ''}
              onNavigate={navigateCloud}
            />
          </div>
        )}
        <div className="min-h-0 flex-1" hidden={cloudShown}>
          <DesktopHome
            repositories={repositories}
            loading={loadingRepos}
            selected={selected}
            sessionId={selection?.sessionId ?? null}
            sessions={selected ? sessions.byRepo[selected.id] ?? [] : []}
            onAdd={add}
            onStart={req => { if (selected) void startSession(selected.id, req) }}
            starting={!!selected && creatingRepoId === selected.id}
            composeSignal={composeSignal}
            startError={startError}
            onChanged={() => { void sessions.refresh() }}
            onStreamingChange={onStreamingChange}
            onManageProviders={() => openSettings(SettingsSection.Models)}
            onModelChanged={refreshConfig}
            cloudProject={selectedCloudProject}
            onOpenInCloud={onOpenInCloud}
            onContinueInCloud={openCloudSession}
          />
        </div>
      </main>
      </div>
      {chatSection}
      {appsSection}
      {botsSection}
      {settingsView}
    </>,
    true,
  )
}
