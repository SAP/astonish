import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import type { ConfigSummary, LocalSession, Repository } from '../localEngine'

const engine = vi.hoisted(() => ({
  getEngineInfo: vi.fn(),
  fetchHealth: vi.fn(),
  fetchConfigSummary: vi.fn(),
  listRepositories: vi.fn(),
  addRepository: vi.fn(),
  removeRepository: vi.fn(),
  pickFolder: vi.fn(),
  engineLogs: vi.fn(),
  restartEngine: vi.fn(),
  resetEngineInfo: vi.fn(),
  onEngineTerminated: vi.fn(),
  fetchCliStatus: vi.fn(),
  installCli: vi.fn(),
  listSessions: vi.fn(),
  createSession: vi.fn(),
  activeSessions: vi.fn(),
  sessionHistory: vi.fn(),
  sessionStatus: vi.fn(),
  stopSession: vi.fn(),
  renameSession: vi.fn(),
  deleteSession: vi.fn(),
  engineFetch: vi.fn(),
  handoffPush: vi.fn(),
  handoffSummary: vi.fn(),
}))

const tauri = vi.hoisted(() => ({
  invoke: vi.fn(),
  ask: vi.fn(),
  listeners: new Map<string, () => void>(),
}))
vi.mock('@tauri-apps/api/core', () => ({ invoke: tauri.invoke }))
vi.mock('@tauri-apps/api/event', () => ({
  listen: vi.fn(async (name: string, cb: () => void) => { tauri.listeners.set(name, cb); return () => tauri.listeners.delete(name) }),
}))
vi.mock('@tauri-apps/plugin-dialog', () => ({ open: vi.fn(), ask: tauri.ask }))
vi.mock('@tauri-apps/plugin-notification', () => ({
  isPermissionGranted: vi.fn().mockResolvedValue(true), requestPermission: vi.fn(), sendNotification: vi.fn(),
}))

const wb = vi.hoisted(() => ({ openRepository: vi.fn(), openInEngine: vi.fn() }))
vi.mock('../localWorkbench', async importOriginal => ({
  ...(await importOriginal<typeof import('../localWorkbench')>()),
  openRepository: wb.openRepository,
  openInEngine: wb.openInEngine,
}))

const settingsApi = vi.hoisted(() => ({
  providerTypes: vi.fn(), listProviders: vi.fn(), listProviderModels: vi.fn(),
}))
vi.mock('../localSettings', async importOriginal => ({
  ...(await importOriginal<typeof import('../localSettings')>()),
  ...settingsApi,
}))

const platformApi = vi.hoisted(() => ({
  fetchPlatform: vi.fn(), fetchCliLogin: vi.fn(), startConnect: vi.fn(), pollConnect: vi.fn(),
  cancelConnect: vi.fn(), disconnectPlatform: vi.fn(),
}))
vi.mock('../localPlatform', async importOriginal => ({
  ...(await importOriginal<typeof import('../localPlatform')>()),
  ...platformApi,
}))

const chatsApi = vi.hoisted(() => ({
  listPlatformChats: vi.fn(), deletePlatformChat: vi.fn(),
}))
vi.mock('../platformChats', async importOriginal => ({
  ...(await importOriginal<typeof import('../platformChats')>()),
  ...chatsApi,
}))

// StudioChat is the web's own chat (tested in components/__tests__); here a
// stub records the props the Chat section passes it.
const studio = vi.hoisted(() => ({ props: null as null | Record<string, any> }))
vi.mock('@/components/StudioChat', async () => {
  const React = await import('react')
  function StudioChatStub(props: Record<string, any>) {
    studio.props = props
    const [text, setText] = React.useState('')
    return React.createElement('div', { 'data-testid': 'studio-chat', 'data-session': props.initialSessionId || '' },
      props.banner,
      React.createElement('textarea', { 'data-testid': 'chat-input', value: text, disabled: !!props.composerDisabled, onChange: (e: any) => setText(e.target.value) }))
  }
  return { default: StudioChatStub, StudioChatSurface: { Web: 'web', Desktop: 'desktop' } }
})

// The Apps section is tested in AppsSection.test.tsx; here a stub records
// its props and offers its callbacks.
const appsSection = vi.hoisted(() => ({ props: null as null | Record<string, any> }))
vi.mock('../AppsSection', async () => {
  const React = await import('react')
  function AppsSectionStub(props: Record<string, any>) {
    appsSection.props = props
    return React.createElement('div', { 'data-testid': 'apps-section' },
      React.createElement('button', { type: 'button', onClick: () => props.onImproveApp('I want to improve this app.', 'APP CONTEXT') }, 'Improve stub'),
      React.createElement('button', { type: 'button', onClick: () => props.onNotice('App "Tetris" published to team') }, 'Notice stub'))
  }
  return { default: AppsSectionStub }
})

// The Bots section is tested in BotsSection.test.tsx; here a stub records
// its props.
const botsSection = vi.hoisted(() => ({ props: null as null | Record<string, any> }))
vi.mock('../BotsSection', async () => {
  const React = await import('react')
  function BotsSectionStub(props: Record<string, any>) {
    botsSection.props = props
    return React.createElement('div', { 'data-testid': 'bots-section' })
  }
  return { default: BotsSectionStub }
})

// Code Cloud's data hook and main area are tested in src/code/__tests__; here
// stubs record what the Code tab's Cloud half passes them.
const codeCloud = vi.hoisted(() => ({
  options: null as null | Record<string, any>,
  data: null as null | Record<string, any>,
  mainProps: null as null | Record<string, any>,
}))
vi.mock('@/code/useCodeCloud', () => ({
  default: (options: Record<string, any>) => {
    codeCloud.options = options
    return codeCloud.data
  },
}))
vi.mock('@/code/CodeCloudMain', async () => {
  const React = await import('react')
  function CodeCloudMainStub(props: Record<string, any>) {
    codeCloud.mainProps = props
    return React.createElement('div', { 'data-testid': 'code-cloud-stub', 'data-session': props.sessionId, 'data-project': props.projectId },
      React.createElement('button', { type: 'button', onClick: () => props.onNavigate('/code/p/p1') }, 'Go to project stub'),
      React.createElement('button', { type: 'button', onClick: () => props.onNavigate('/chat/x') }, 'Go elsewhere stub'))
  }
  return { default: CodeCloudMainStub }
})

const codeApi = vi.hoisted(() => ({ createProjectSession: vi.fn() }))
vi.mock('@/api/code', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/code')>()),
  createProjectSession: codeApi.createProjectSession,
}))

vi.mock('../localEngine', async importOriginal => {
  const actual = await importOriginal<typeof import('../localEngine')>()
  return { ...actual, ...engine }
})

import DesktopApp from '../DesktopApp'

const repo = (over: Partial<Repository> = {}): Repository => ({
  id: 'r1', name: 'anvil', path: '/src/anvil', branch: 'main', remote: '', isGit: true, missing: false, addedAt: '', ...over,
})

const configured: ConfigSummary = {
  configDir: '/c', configFile: '/c/config.yaml', configExists: true,
  defaultProvider: 'openai', defaultModel: 'gpt-4o', configured: true, providers: ['openai'], needsSetup: false, defaultProviderType: 'openai',
}

const session = (over: Partial<LocalSession> = {}): LocalSession => ({
  id: 's1', title: 'Fix the build', updatedAt: new Date().toISOString(), messageCount: 2, working: false, readOnly: false, ...over,
})

const cloudData = (over: Record<string, any> = {}) => ({
  sessions: [], projects: [], projectsLoading: false, loading: false, listError: null, startError: null, starting: false,
  dismissStartError: vi.fn(), start: vi.fn(), newProjectSession: vi.fn(), refresh: vi.fn(), refreshAll: vi.fn(),
  refreshProjects: vi.fn(), retryList: vi.fn(), activeSession: undefined, missing: false, ...over,
})

beforeEach(() => {
  studio.props = null
  codeCloud.options = null
  codeCloud.mainProps = null
  codeCloud.data = cloudData()
  window.sessionStorage.clear()
  appsSection.props = null
  Object.values(engine).forEach(fn => fn.mockReset())
  codeApi.createProjectSession.mockReset()
  settingsApi.providerTypes.mockResolvedValue([{ id: 'openai', displayName: 'OpenAI', auth: 'api_key', fields: [], recommended: true }])
  settingsApi.listProviders.mockResolvedValue([])
  settingsApi.listProviderModels.mockResolvedValue([])
  window.localStorage.clear()
  Object.values(platformApi).forEach(fn => fn.mockReset())
  platformApi.fetchPlatform.mockResolvedValue({ state: 'disconnected' })
  Object.values(chatsApi).forEach(fn => fn.mockReset())
  chatsApi.listPlatformChats.mockResolvedValue([])
  platformApi.fetchCliLogin.mockResolvedValue(null)
  platformApi.cancelConnect.mockResolvedValue(undefined)
  tauri.invoke.mockReset()
  tauri.ask.mockReset()
  tauri.listeners.clear()
  engine.listSessions.mockResolvedValue([])
  engine.sessionHistory.mockResolvedValue([])
  engine.sessionStatus.mockResolvedValue({ running: false })
  engine.activeSessions.mockResolvedValue(0)
  engine.getEngineInfo.mockResolvedValue({ baseUrl: 'http://127.0.0.1:1', token: 't' })
  engine.fetchHealth.mockResolvedValue({ status: 'ok', version: 'v', configDir: '/c' })
  engine.fetchConfigSummary.mockResolvedValue(configured)
  engine.listRepositories.mockResolvedValue([])
  engine.engineLogs.mockResolvedValue([])
  engine.restartEngine.mockResolvedValue(undefined)
  engine.onEngineTerminated.mockResolvedValue(() => {})
  engine.fetchCliStatus.mockResolvedValue({
    onPath: true, pathBinary: '/usr/local/bin/astonish', pathVersion: 'v', isBundledLink: true,
    bundledBinary: '/b', targetPath: '/usr/local/bin/astonish', targetExists: true, targetIsLink: true,
    targetIsDir: false, targetBroken: false, bundleTransient: false,
  })
})

/** The section shortcut modifier of this system (⌘ on the Mac, Ctrl elsewhere). */
const IS_MAC = /Mac|iPhone|iPad/i.test(navigator.platform || navigator.userAgent || '')
const MOD1 = IS_MAC ? '{Meta>}1{/Meta}' : '{Control>}1{/Control}'
const MOD2 = IS_MAC ? '{Meta>}2{/Meta}' : '{Control>}2{/Control}'
const MOD3 = IS_MAC ? '{Meta>}3{/Meta}' : '{Control>}3{/Control}'
const MOD4 = IS_MAC ? '{Meta>}4{/Meta}' : '{Control>}4{/Control}'

/** Switches to the Chat section with its title-bar tab. */
async function openPlatform() {
  const tabs = await screen.findByRole('navigation', { name: 'Sections' })
  await userEvent.click(within(tabs).getByRole('button', { name: /^Chat/ }))
}

describe('DesktopApp', () => {
  it('shows Connecting then the empty Ready state', async () => {
    let resolveHealth: (v: unknown) => void = () => {}
    engine.fetchHealth.mockReturnValue(new Promise(r => { resolveHealth = r }))
    render(<DesktopApp />)
    expect(screen.getByText('Starting local engine…')).toBeInTheDocument()
    resolveHealth({ status: 'ok' })
    expect(await screen.findByRole('heading', { name: 'Add a folder to start' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Local group' })).toHaveTextContent('Local')
    expect(screen.getByRole('navigation', { name: 'Repositories' })).toBeInTheDocument()
  })

  it('shows the failure state with logs and retries via restart_engine', async () => {
    engine.fetchHealth.mockRejectedValueOnce(new Error('engine exited with code 1'))
    engine.engineLogs.mockResolvedValue(['boom line'])
    render(<DesktopApp />)
    expect(await screen.findByText('Local engine failed to start')).toBeInTheDocument()
    expect(screen.getByText('engine exited with code 1')).toBeInTheDocument()
    expect(screen.getByText('boom line')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /Retry/ }))
    expect(engine.restartEngine).toHaveBeenCalled()
    expect(await screen.findByRole('heading', { name: 'Add a folder to start' })).toBeInTheDocument()
  })

  it('renders populated list with branch, non-git and Missing badge', async () => {
    engine.listRepositories.mockResolvedValue([
      repo(),
      repo({ id: 'r2', name: 'notes', path: '/notes', isGit: false, branch: '' }),
      repo({ id: 'r3', name: 'gone', path: '/gone', missing: true }),
    ])
    render(<DesktopApp />)
    const nav = await screen.findByRole('navigation', { name: 'Repositories' })
    await within(nav).findByText('anvil')
    expect(within(nav).getAllByText('main').length).toBeGreaterThan(0)
    expect(within(nav).getByText('not a git repository')).toBeInTheDocument()
    expect(within(nav).getByText('Missing')).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'anvil' })).toBeInTheDocument()
    expect(screen.getByRole('textbox', { name: 'Message Astonish' })).toHaveAttribute('placeholder', 'Describe what you want to change in anvil…')
  })

  it('add flow: cancel is a no-op, added selects, duplicate shows notice', async () => {
    render(<DesktopApp />)
    await screen.findByRole('heading', { name: 'Add a folder to start' })
    const addButton = screen.getAllByRole('button', { name: 'Add folder' })[0]

    engine.pickFolder.mockResolvedValueOnce(null)
    await userEvent.click(addButton)
    expect(engine.addRepository).not.toHaveBeenCalled()

    engine.pickFolder.mockResolvedValueOnce('/src/anvil')
    engine.addRepository.mockResolvedValueOnce({ status: 'added', repository: repo() })
    engine.listRepositories.mockResolvedValue([repo()])
    await userEvent.click(addButton)
    expect(engine.addRepository).toHaveBeenCalledWith('/src/anvil')
    expect(await screen.findByRole('heading', { name: 'anvil' })).toBeInTheDocument()

    engine.pickFolder.mockResolvedValueOnce('/src/anvil')
    engine.addRepository.mockResolvedValueOnce({ status: 'duplicate', repository: repo() })
    await userEvent.click(addButton)
    expect(await screen.findByText('Already added')).toBeInTheDocument()
  })

  it('remove asks for confirmation first', async () => {
    engine.listRepositories.mockResolvedValue([repo()])
    engine.removeRepository.mockResolvedValue(undefined)
    render(<DesktopApp />)
    const removeViaMenu = async () => {
      await userEvent.click(await screen.findByRole('button', { name: 'Repository actions for anvil' }))
      await userEvent.click(await screen.findByRole('menuitem', { name: /Remove from list/ }))
    }
    await removeViaMenu()
    expect(screen.getByText('Remove from list? Files are not deleted.')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'No' }))
    expect(engine.removeRepository).not.toHaveBeenCalled()
    await removeViaMenu()
    engine.listRepositories.mockResolvedValue([])
    await userEvent.click(screen.getByRole('button', { name: 'Yes' }))
    expect(engine.removeRepository).toHaveBeenCalledWith('r1')
    expect(await screen.findByRole('heading', { name: 'Add a folder to start' })).toBeInTheDocument()
  })

  it('shows the configured model in the middle of the title bar and Connect on its right', async () => {
    render(<DesktopApp />)
    const bar = await screen.findByTestId('title-bar')
    const model = await within(bar).findByRole('button', { name: 'Model: openai · gpt-4o' })
    const connect = await within(bar).findByRole('button', { name: 'Connect to a platform' })
    expect(connect).toHaveTextContent('Connect')
    expect(connect).toBeEnabled()
    expect(connect).toHaveAttribute('title', 'Sign in to an Astonish platform')
    expect(connect).not.toHaveAttribute('data-tauri-drag-region')
    expect(bar).toHaveAttribute('data-tauri-drag-region')
    expect(screen.getByRole('complementary', { name: 'Sessions' })).not.toHaveTextContent('gpt-4o')
    await userEvent.click(model)
    expect(await screen.findByRole('heading', { name: 'Settings' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Models & providers/ })).toHaveAttribute('aria-current', 'page')
  })

  it('Connect in the title bar opens the sign-in dialog', async () => {
    render(<DesktopApp />)
    const bar = await screen.findByTestId('title-bar')
    await userEvent.click(await within(bar).findByRole('button', { name: 'Connect to a platform' }))
    expect(await screen.findByRole('heading', { name: 'Connect to an Astonish platform' })).toBeInTheDocument()
    expect(screen.getByRole('textbox', { name: 'Server address' })).toBeInTheDocument()
  })

  it('a connected platform shows its email in the title bar', async () => {
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local' })
    render(<DesktopApp />)
    const bar = await screen.findByTestId('title-bar')
    expect(await within(bar).findByRole('button', { name: 'Account: dev@astonish.local' })).toBeInTheDocument()
    expect(within(bar).queryByRole('button', { name: 'Connect to a platform' })).toBeNull()
  })

  it('a connected platform lists its chats; opening one shows it and no repository row is active', async () => {
    engine.listRepositories.mockResolvedValue([repo()])
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local' })
    chatsApi.listPlatformChats.mockResolvedValue([
      { id: 'c1', title: 'Release notes', createdAt: '', updatedAt: new Date().toISOString(), messageCount: 2 },
    ])
    render(<DesktopApp />)
    // Code is the main area: its sidebar has repositories only, no chats.
    expect(await screen.findByTitle('/src/anvil')).toHaveAttribute('aria-current', 'page')
    expect(screen.queryByRole('list', { name: 'Platform chats' })).toBeNull()
    // Code and Chat sit side by side in the title bar.
    const tabs = screen.getByRole('navigation', { name: 'Sections' })
    expect(within(tabs).getAllByRole('button').map(b => b.textContent)).toEqual(['Code', 'Chat', 'Apps', 'Bots'])
    await openPlatform()
    expect(within(tabs).getByRole('button', { name: /^Chat/ })).toHaveAttribute('aria-current', 'page')
    expect(screen.getByRole('complementary', { name: 'Chats' })).toHaveTextContent('p.example')
    const list = await screen.findByRole('list', { name: 'Platform chats' })
    await userEvent.click(within(list).getByRole('button', { name: 'session Release notes' }))
    // The chat is Studio's own chat, for the desktop, opened on that chat.
    await waitFor(() => expect(screen.getByTestId('studio-chat')).toHaveAttribute('data-session', 'c1'))
    expect(studio.props).toMatchObject({ surface: 'desktop', hideSidebar: true, isPlatformMode: true, initialSessionId: 'c1', composerDisabled: false })
    expect(within(list).getByRole('button', { name: 'session Release notes' })).toHaveAttribute('aria-current', 'page')
    // Each area keeps its selection: Code still has the repository, and
    // back in Platform the chat is still open.
    await userEvent.click(within(tabs).getByRole('button', { name: 'Code' }))
    expect(screen.getByTitle('/src/anvil')).toHaveAttribute('aria-current', 'page')
    expect(screen.getByTestId('studio-chat').closest('[data-section]')).toHaveAttribute('hidden')
    await openPlatform()
    expect(screen.getByTestId('studio-chat')).toHaveAttribute('data-session', 'c1')
    expect(screen.getByTestId('studio-chat').closest('[data-section]')).not.toHaveAttribute('hidden')
  })

  it('New chat signals Studio chat; the chat it reports becomes the selected row', async () => {
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local' })
    chatsApi.listPlatformChats.mockResolvedValue([
      { id: 'c1', title: 'Release notes', createdAt: '', updatedAt: new Date().toISOString(), messageCount: 0 },
      { id: 'c2', title: 'Other', createdAt: '', updatedAt: new Date().toISOString(), messageCount: 0 },
    ])
    render(<DesktopApp />)
    await openPlatform()
    const list = await screen.findByRole('list', { name: 'Platform chats' })
    await waitFor(() => expect(studio.props).not.toBeNull())
    const before = studio.props!.newChatSignal
    await userEvent.click(screen.getAllByRole('button', { name: 'New chat' })[0])
    expect(studio.props!.newChatSignal).toBe(before + 1)
    // A first message creates a chat: Studio chat reports it, the row selects.
    act(() => { studio.props!.onSessionChange('c2') })
    await waitFor(() => expect(within(list).getByRole('button', { name: 'session Other' })).toHaveAttribute('aria-current', 'page'))
    expect(studio.props!.initialSessionId).toBe('c2')
  })

  it('the Team select switches the team: chats reload and a new chat shows', async () => {
    const { getActiveTeam, setActiveTeam } = await import('@/api/teamContext')
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local' })
    chatsApi.listPlatformChats.mockResolvedValue([
      { id: 'c1', title: 'Release notes', createdAt: '', updatedAt: new Date().toISOString(), messageCount: 0 },
    ])
    engine.engineFetch.mockImplementation(async (path: string) => {
      if (path.startsWith('/local/v1/remote/teams')) {
        return new Response(JSON.stringify({ teams: [{ slug: 'core', name: 'Core' }, { slug: 'research', name: 'Research' }], current: 'core' }))
      }
      return new Response('{}')
    })
    render(<DesktopApp />)
    await openPlatform()
    const list = await screen.findByRole('list', { name: 'Platform chats' })
    await userEvent.click(within(list).getByRole('button', { name: 'session Release notes' }))
    await waitFor(() => expect(studio.props?.initialSessionId).toBe('c1'))
    const select = await screen.findByRole('combobox', { name: 'Team' })
    const calls = chatsApi.listPlatformChats.mock.calls.length
    await userEvent.selectOptions(select, 'research')
    expect(getActiveTeam()).toBe('research')
    await waitFor(() => expect(studio.props?.initialSessionId).toBeNull())
    expect(chatsApi.listPlatformChats.mock.calls.length).toBeGreaterThan(calls)
    // Back to the sign-in's team clears the choice.
    await userEvent.selectOptions(select, 'core')
    expect(getActiveTeam()).toBeNull()
    setActiveTeam(null)
  })

  it('a remembered team the user left falls back with a notice', async () => {
    const { getActiveTeam, setActiveTeam } = await import('@/api/teamContext')
    setActiveTeam('gone')
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local' })
    engine.engineFetch.mockImplementation(async (path: string) => {
      if (path.startsWith('/local/v1/remote/teams')) {
        return new Response(JSON.stringify({ teams: [{ slug: 'core', name: 'Core' }, { slug: 'research', name: 'Research' }], current: 'core' }))
      }
      return new Response('{}')
    })
    render(<DesktopApp />)
    await openPlatform()
    expect(await within(screen.getByRole('complementary', { name: 'Chats' })).findByText('You are no longer a member of gone')).toBeInTheDocument()
    expect(getActiveTeam()).toBeNull()
  })

  it('a saved download shows where it went', async () => {
    const { DOWNLOAD_SAVED_EVENT } = await import('../studioRouter')
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local' })
    render(<DesktopApp />)
    await openPlatform()
    act(() => { window.dispatchEvent(new CustomEvent(DOWNLOAD_SAVED_EVENT, { detail: '/Users/me/Downloads/report.pdf' })) })
    expect(await within(screen.getByRole('complementary', { name: 'Chats' })).findByText('Saved to /Users/me/Downloads/report.pdf')).toBeInTheDocument()
  })

  it('⌘1 / ⌘2 switch sections, and the section is remembered', async () => {
    engine.listRepositories.mockResolvedValue([repo()])
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local' })
    const { unmount } = render(<DesktopApp />)
    await screen.findByTitle('/src/anvil')
    await screen.findByRole('navigation', { name: 'Sections' })
    await userEvent.keyboard(MOD2)
    expect(await screen.findByRole('complementary', { name: 'Chats' })).toBeInTheDocument()
    await userEvent.keyboard(MOD1)
    expect(screen.queryByRole('complementary', { name: 'Chats' })).toBeNull()
    await userEvent.keyboard(MOD2)
    unmount()
    render(<DesktopApp />)
    expect(await screen.findByRole('complementary', { name: 'Chats' })).toBeInTheDocument()
  })

  it('⌘3 shows Apps with the web Apps view for the active team', async () => {
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local', scopes: ['chat', 'apps'] })
    render(<DesktopApp />)
    const tabs = await screen.findByRole('navigation', { name: 'Sections' })
    expect(within(tabs).getByRole('button', { name: /^Apps/ })).toHaveAttribute('title', expect.stringContaining('3'))
    await userEvent.keyboard(MOD3)
    await waitFor(() => expect(screen.getByTestId('apps-section').closest('[data-section]')).not.toHaveAttribute('hidden'))
    expect(within(tabs).getByRole('button', { name: /^Apps/ })).toHaveAttribute('aria-current', 'page')
    expect(appsSection.props).toMatchObject({ host: 'p.example', teamKey: 'default' })
    expect(appsSection.props!.platform).toMatchObject({ scopes: ['chat', 'apps'] })
  })

  it('opening Apps re-reads the platform so a newly offered Apps is seen', async () => {
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local', scopes: ['chat', 'chat:tools'], offeredScopes: ['chat', 'chat:tools'] })
    render(<DesktopApp />)
    const tabs = await screen.findByRole('navigation', { name: 'Sections' })
    await waitFor(() => expect(appsSection.props).not.toBeNull())
    const calls = platformApi.fetchPlatform.mock.calls.length
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local', scopes: ['chat', 'chat:tools'], offeredScopes: ['chat', 'chat:tools', 'apps'] })
    await userEvent.click(within(tabs).getByRole('button', { name: /^Apps/ }))
    await waitFor(() => expect(platformApi.fetchPlatform.mock.calls.length).toBeGreaterThan(calls))
    await waitFor(() => expect(appsSection.props!.platform).toMatchObject({ offeredScopes: ['chat', 'chat:tools', 'apps'] }))
  })

  it('⌘4 shows Bots with the web Bots screen for the active team', async () => {
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local', scopes: ['chat', 'bots'] })
    render(<DesktopApp />)
    const tabs = await screen.findByRole('navigation', { name: 'Sections' })
    expect(within(tabs).getByRole('button', { name: /^Bots/ })).toHaveAttribute('title', expect.stringContaining('4'))
    await userEvent.keyboard(MOD4)
    await waitFor(() => expect(screen.getByTestId('bots-section').closest('[data-section]')).not.toHaveAttribute('hidden'))
    expect(within(tabs).getByRole('button', { name: /^Bots/ })).toHaveAttribute('aria-current', 'page')
    expect(screen.getByTestId('apps-section').closest('[data-section]')).toHaveAttribute('hidden')
    expect(botsSection.props).toMatchObject({ host: 'p.example', teamKey: 'default' })
    expect(botsSection.props!.platform).toMatchObject({ scopes: ['chat', 'bots'] })
    expect(typeof botsSection.props!.onScopeMissing).toBe('function')
  })

  it('opening Bots re-reads the platform so a newly offered Bots is seen', async () => {
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local', scopes: ['chat', 'apps'], offeredScopes: ['chat', 'apps'] })
    render(<DesktopApp />)
    const tabs = await screen.findByRole('navigation', { name: 'Sections' })
    await waitFor(() => expect(botsSection.props).not.toBeNull())
    const calls = platformApi.fetchPlatform.mock.calls.length
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local', scopes: ['chat', 'apps'], offeredScopes: ['chat', 'apps', 'bots'] })
    await userEvent.click(within(tabs).getByRole('button', { name: /^Bots/ }))
    await waitFor(() => expect(platformApi.fetchPlatform.mock.calls.length).toBeGreaterThan(calls))
    await waitFor(() => expect(botsSection.props!.platform).toMatchObject({ offeredScopes: ['chat', 'apps', 'bots'] }))
  })

  it('Improve with AI from Apps opens a new chat with the app context', async () => {
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local', scopes: ['chat', 'apps'] })
    render(<DesktopApp />)
    const tabs = await screen.findByRole('navigation', { name: 'Sections' })
    await userEvent.click(within(tabs).getByRole('button', { name: /^Apps/ }))
    await waitFor(() => expect(studio.props).not.toBeNull())
    const before = studio.props!.newChatSignal
    await userEvent.click(screen.getByRole('button', { name: 'Improve stub' }))
    expect(within(tabs).getByRole('button', { name: /^Chat/ })).toHaveAttribute('aria-current', 'page')
    expect(screen.getByTestId('studio-chat').closest('[data-section]')).not.toHaveAttribute('hidden')
    expect(screen.getByTestId('apps-section').closest('[data-section]')).toHaveAttribute('hidden')
    expect(studio.props!.newChatSignal).toBe(before + 1)
    expect(studio.props!.pendingChatMessage).toEqual({ message: 'I want to improve this app.', systemContext: 'APP CONTEXT' })
    act(() => { studio.props!.onPendingChatMessageConsumed() })
    await waitFor(() => expect(studio.props!.pendingChatMessage).toBeNull())
  })

  it('a notice from Apps shows over the Apps section', async () => {
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local', scopes: ['chat', 'apps'] })
    render(<DesktopApp />)
    const tabs = await screen.findByRole('navigation', { name: 'Sections' })
    await userEvent.click(within(tabs).getByRole('button', { name: /^Apps/ }))
    await userEvent.click(screen.getByRole('button', { name: 'Notice stub' }))
    const host = screen.getByTestId('apps-section').closest('[data-section]') as HTMLElement
    expect(within(host).getByRole('status')).toHaveTextContent('App "Tetris" published to team')
  })

  it('disconnected: no platform tabs at all; signing in adds them and shows the notice', async () => {
    engine.listRepositories.mockResolvedValue([repo()])
    window.localStorage.setItem('astonish-desktop-area', 'chat')
    platformApi.startConnect.mockResolvedValue({ flowId: 'f1', authorizeUrl: 'https://p.example/oauth/authorize?x', opened: true })
    platformApi.pollConnect.mockResolvedValue({ status: 'done', platform: { state: 'connected', url: 'https://p.example', email: 'dev@astonish.local' } })
    render(<DesktopApp />)
    await screen.findByTitle('/src/anvil')
    await act(async () => { await Promise.resolve() })
    expect(screen.queryByRole('navigation', { name: 'Sections' })).toBeNull()
    expect(screen.queryByRole('region', { name: 'Chats' })).toBeNull()
    const bar = screen.getByTestId('title-bar')
    await userEvent.click(within(bar).getByRole('button', { name: 'Connect to a platform' }))
    await userEvent.type(await screen.findByRole('textbox', { name: 'Server address' }), 'https://p.example')
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local' })
    await userEvent.click(screen.getByRole('button', { name: /^Continue|^Connect$|Sign in/ }))
    const tabs = await screen.findByRole('navigation', { name: 'Sections' }, { timeout: 4000 })
    expect(within(tabs).getByRole('button', { name: /^Chat/ })).toBeInTheDocument()
    expect(within(tabs).getByRole('button', { name: /^Apps/ })).toBeInTheDocument()
    // The saved section was Chat, so it shows now: the confirmation is visible there.
    expect(within(screen.getByRole('complementary', { name: 'Chats' })).getByRole('status')).toHaveTextContent('Connected to p.example as dev@astonish.local')
  })

  it('Settings keeps the open chat mounted (typed text survives); a tab switch returns home', async () => {
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local' })
    render(<DesktopApp />)
    await openPlatform()
    await userEvent.type(await screen.findByTestId('chat-input'), 'half typed')
    await userEvent.click(within(screen.getByRole('complementary', { name: 'Chats' })).getByRole('button', { name: 'Settings' }))
    expect(await screen.findByRole('heading', { name: 'Settings' })).toBeInTheDocument()
    const tabs = screen.getByRole('navigation', { name: 'Sections' })
    expect(within(tabs).getByRole('button', { name: /^Chat/ })).not.toHaveAttribute('aria-current')
    await userEvent.click(within(tabs).getByRole('button', { name: /^Chat/ }))
    expect(screen.queryByRole('heading', { name: 'Settings' })).toBeNull()
    expect(screen.getByTestId('chat-input')).toHaveValue('half typed')
  })

  it('no section tabs during the first-run setup', async () => {
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local' })
    engine.fetchConfigSummary.mockResolvedValue({ ...configured, configured: false, needsSetup: true, defaultProvider: '', defaultModel: '' })
    render(<DesktopApp />)
    expect(await screen.findByRole('button', { name: 'Set up later' })).toBeInTheDocument()
    await act(async () => { await Promise.resolve() })
    expect(screen.queryByRole('navigation', { name: 'Sections' })).toBeNull()
    await userEvent.keyboard(MOD2)
    expect(screen.queryByRole('complementary', { name: 'Chats' })).toBeNull()
  })

  it('⌘ with a number past the tabs, or while a dialog is open, does nothing', async () => {
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local' })
    render(<DesktopApp />)
    await screen.findByRole('navigation', { name: 'Sections' })
    const ev = new KeyboardEvent('keydown', { key: '5', metaKey: IS_MAC, ctrlKey: !IS_MAC, cancelable: true })
    act(() => { window.dispatchEvent(ev) })
    expect(ev.defaultPrevented).toBe(false)
    await userEvent.click(within(screen.getByTestId('title-bar')).getByRole('button', { name: /Account:/ }))
    await screen.findByRole('menu')
    await userEvent.keyboard(MOD2)
    expect(screen.queryByRole('complementary', { name: 'Chats' })).toBeNull()
  })

  it('an invalid saved section falls back to Code; the shortcut key follows the system', async () => {
    window.localStorage.setItem('astonish-desktop-area', 'bogus')
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local' })
    render(<DesktopApp />)
    await screen.findByRole('navigation', { name: 'Sections' })
    expect(screen.queryByRole('complementary', { name: 'Chats' })).toBeNull()
    const mac = IS_MAC
    // The other system's modifier does nothing.
    await userEvent.keyboard(mac ? '{Control>}2{/Control}' : '{Meta>}2{/Meta}')
    expect(screen.queryByRole('complementary', { name: 'Chats' })).toBeNull()
    await userEvent.keyboard(mac ? '{Meta>}2{/Meta}' : '{Control>}2{/Control}')
    expect(await screen.findByRole('complementary', { name: 'Chats' })).toBeInTheDocument()
  })

  it('a saved Chat section shows Code when the platform read hangs', async () => {
    window.localStorage.setItem('astonish-desktop-area', 'chat')
    engine.listRepositories.mockResolvedValue([repo()])
    platformApi.fetchPlatform.mockReturnValue(new Promise(() => {}))
    render(<DesktopApp />)
    const repoRow = await screen.findByTitle('/src/anvil')
    // Held (not shown) while the first platform read is pending…
    expect(repoRow.closest('[data-section]')).toHaveAttribute('hidden')
    // …then Code once the wait is over.
    await waitFor(() => expect(repoRow.closest('[data-section]')).not.toHaveAttribute('hidden'), { timeout: 3000 })
  })

  it('expired: the Chat tab stays, with Sign in again', async () => {
    platformApi.fetchPlatform.mockResolvedValue({ state: 'expired', url: 'https://p.example', email: 'dev@astonish.local' })
    render(<DesktopApp />)
    await openPlatform()
    const side = screen.getByRole('complementary', { name: 'Chats' })
    await userEvent.click(within(side).getByRole('button', { name: 'Sign in again' }))
    expect(await screen.findByRole('textbox', { name: 'Server address' })).toHaveValue('https://p.example')
  })

  it('a remembered Chat section falls back to Code while disconnected', async () => {
    window.localStorage.setItem('astonish-desktop-area', 'chat')
    engine.listRepositories.mockResolvedValue([repo()])
    render(<DesktopApp />)
    expect(await screen.findByTitle('/src/anvil')).toBeVisible()
    expect(screen.queryByRole('complementary', { name: 'Chats' })).toBeNull()
  })

  it('opening Chat shows a ready new chat (Studio chat\'s home), like the web', async () => {
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local', displayName: 'Dev Admin' })
    render(<DesktopApp />)
    await openPlatform()
    expect(await screen.findByTestId('studio-chat')).toHaveAttribute('data-session', '')
    expect(studio.props).toMatchObject({ userDisplayName: 'Dev Admin', surface: 'desktop' })
    expect(screen.getByTestId('chat-input')).toBeEnabled()
  })

  it('an expired sign-in during an open chat keeps it with a banner; Sign in again opens Connect pre-filled', async () => {
    const { PLATFORM_EXPIRED_EVENT } = await import('../remotePlatform')
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local' })
    chatsApi.listPlatformChats.mockResolvedValue([
      { id: 'c1', title: 'Release notes', createdAt: '', updatedAt: new Date().toISOString(), messageCount: 0 },
    ])
    render(<DesktopApp />)
    await openPlatform()
    const list = await screen.findByRole('list', { name: 'Platform chats' })
    await userEvent.click(within(list).getByRole('button', { name: 'session Release notes' }))
    await waitFor(() => expect(screen.getByTestId('studio-chat')).toHaveAttribute('data-session', 'c1'))
    await userEvent.type(screen.getByTestId('chat-input'), 'half typed')

    platformApi.fetchPlatform.mockResolvedValue({ state: 'expired', url: 'https://p.example', email: 'dev@astonish.local' })
    act(() => { window.dispatchEvent(new CustomEvent(PLATFORM_EXPIRED_EVENT)) })
    expect(await screen.findByText('Your session on p.example expired. Sign in again to continue.')).toBeInTheDocument()
    expect(screen.getByTestId('studio-chat')).toHaveAttribute('data-session', 'c1')
    expect(studio.props!.composerDisabled).toBe(true)
    expect(screen.getByTestId('chat-input')).toBeDisabled()
    expect(screen.getByTestId('chat-input')).toHaveValue('half typed')
    const section = screen.getByRole('region', { name: 'Chats' })
    expect(within(section).getByText('Signed out of p.example')).toBeInTheDocument()

    await userEvent.click(within(section).getByRole('button', { name: 'Sign in again' }))
    expect(await screen.findByRole('textbox', { name: 'Server address' })).toHaveValue('https://p.example')
  })

  it('signing out closes the open chat and removes the Chat tab', async () => {
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local' })
    platformApi.disconnectPlatform.mockResolvedValue({ state: 'disconnected' })
    chatsApi.listPlatformChats.mockResolvedValue([
      { id: 'c1', title: 'Release notes', createdAt: '', updatedAt: new Date().toISOString(), messageCount: 0 },
    ])
    render(<DesktopApp />)
    await openPlatform()
    const list = await screen.findByRole('list', { name: 'Platform chats' })
    await userEvent.click(within(list).getByRole('button', { name: 'session Release notes' }))
    await waitFor(() => expect(screen.getByTestId('studio-chat')).toHaveAttribute('data-session', 'c1'))
    const bar = screen.getByTestId('title-bar')
    await userEvent.click(within(bar).getByRole('button', { name: 'Account: dev@astonish.local' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: /Sign out…/ }))
    await userEvent.click(await screen.findByRole('button', { name: 'Sign out' }))
    // Signed out: the Chat tab goes away and the window shows Code.
    await waitFor(() => expect(screen.queryByTestId('studio-chat')).toBeNull())
    expect(screen.queryByRole('navigation', { name: 'Sections' })).toBeNull()
    expect(within(bar).getByRole('button', { name: 'Connect to a platform' })).toBeInTheDocument()
  })

  it('a sign-in without tool permission shows a notice over the chat; Sign in again opens Connect pre-filled', async () => {
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local', scopes: ['openid', 'offline_access', 'chat'] })
    chatsApi.listPlatformChats.mockResolvedValue([
      { id: 'c1', title: 'Release notes', createdAt: '', updatedAt: new Date().toISOString(), messageCount: 0 },
    ])
    render(<DesktopApp />)
    await openPlatform()
    const list = await screen.findByRole('list', { name: 'Platform chats' })
    await userEvent.click(within(list).getByRole('button', { name: 'session Release notes' }))
    const notice = await screen.findByRole('status')
    expect(notice).toHaveTextContent('Tools are turned off for this sign-in to p.example. Sign in again to let Astonish use tools (this needs an up-to-date platform).')
    // Chat still works: the composer is enabled.
    expect(screen.getByTestId('chat-input')).not.toBeDisabled()
    await userEvent.click(within(notice).getByRole('button', { name: 'Sign in again' }))
    expect(await screen.findByRole('textbox', { name: 'Server address' })).toHaveValue('https://p.example')
  })

  it('a sign-in with tool permission shows no tools notice', async () => {
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local', scopes: ['chat', 'chat:tools'] })
    chatsApi.listPlatformChats.mockResolvedValue([
      { id: 'c1', title: 'Release notes', createdAt: '', updatedAt: new Date().toISOString(), messageCount: 0 },
    ])
    render(<DesktopApp />)
    await openPlatform()
    const list = await screen.findByRole('list', { name: 'Platform chats' })
    await userEvent.click(within(list).getByRole('button', { name: 'session Release notes' }))
    await waitFor(() => expect(screen.getByTestId('studio-chat')).toHaveAttribute('data-session', 'c1'))
    expect(screen.queryByText(/Tools are turned off/)).toBeNull()
  })

  it('unknown scopes are re-read once after the chats load (an older sign-in learns them at its first refresh)', async () => {
    platformApi.fetchPlatform
      .mockResolvedValueOnce({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local' })
      .mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local', scopes: ['chat'] })
    chatsApi.listPlatformChats.mockResolvedValue([
      { id: 'c1', title: 'Release notes', createdAt: '', updatedAt: new Date().toISOString(), messageCount: 0 },
    ])
    render(<DesktopApp />)
    await openPlatform()
    const list = await screen.findByRole('list', { name: 'Platform chats' })
    await waitFor(() => expect(platformApi.fetchPlatform).toHaveBeenCalledTimes(2))
    await userEvent.click(within(list).getByRole('button', { name: 'session Release notes' }))
    expect(await screen.findByText(/Tools are turned off for this sign-in/)).toBeInTheDocument()
    expect(platformApi.fetchPlatform).toHaveBeenCalledTimes(2)
  })

  it('a streaming chat keeps running while Code is shown; leaving it clears its spinner', async () => {
    engine.listRepositories.mockResolvedValue([repo()])
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local', scopes: ['chat', 'chat:tools'] })
    chatsApi.listPlatformChats.mockResolvedValue([
      { id: 'c1', title: 'Release notes', createdAt: '', updatedAt: new Date().toISOString(), messageCount: 0 },
    ])
    render(<DesktopApp />)
    await openPlatform()
    const list = await screen.findByRole('list', { name: 'Platform chats' })
    await userEvent.click(within(list).getByRole('button', { name: 'session Release notes' }))
    await waitFor(() => expect(studio.props?.initialSessionId).toBe('c1'))
    act(() => { studio.props!.onStreamingChange(true) })
    await waitFor(() => expect(within(list).getByRole('button', { name: 'session Release notes' })).toContainElement(within(list).getByLabelText('Working')))
    // Switching to Code keeps the chat mounted; its tab shows it works.
    const chat = screen.getByTestId('studio-chat')
    const tabs = screen.getByRole('navigation', { name: 'Sections' })
    await userEvent.click(within(tabs).getByRole('button', { name: 'Code' }))
    expect(within(tabs).getByRole('button', { name: 'Chat, working' })).toBeInTheDocument()
    expect(screen.getByTestId('studio-chat')).toBe(chat)
    await openPlatform()
    // Leaving the chat (New chat) clears the spinner.
    await userEvent.click(screen.getAllByRole('button', { name: 'New chat' })[0])
    act(() => { studio.props!.onSessionChange(null); studio.props!.onStreamingChange(false) })
    await waitFor(() => expect(within(list).queryByLabelText('Working')).toBeNull())
  })

  it('a 501 platform (no platform support) shows no section tabs and no Chats', async () => {
    const { EngineError } = await vi.importActual<typeof import('../localEngine')>('../localEngine')
    platformApi.fetchPlatform.mockRejectedValue(new EngineError(501, 'not implemented'))
    render(<DesktopApp />)
    expect(await screen.findByRole('heading', { name: 'Add a folder to start' })).toBeInTheDocument()
    await act(async () => { await Promise.resolve() })
    expect(screen.queryByRole('region', { name: 'Chats' })).toBeNull()
    expect(screen.queryByRole('navigation', { name: 'Sections' })).toBeNull()
    expect(chatsApi.listPlatformChats).not.toHaveBeenCalled()
  })

  it('a generic fetchPlatform failure still offers Connect', async () => {
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {})
    platformApi.fetchPlatform.mockRejectedValue(new Error('boom'))
    render(<DesktopApp />)
    expect(await screen.findByRole('heading', { name: 'Add a folder to start' })).toBeInTheDocument()
    const bar = await screen.findByTestId('title-bar')
    expect(await within(bar).findByRole('button', { name: 'Connect to a platform' })).toBeInTheDocument()
    expect(warn).toHaveBeenCalled()
    warn.mockRestore()
  })

  it('a 501 from fetchPlatform (no platform support) shows no Connect', async () => {
    const { EngineError } = await vi.importActual<typeof import('../localEngine')>('../localEngine')
    platformApi.fetchPlatform.mockRejectedValue(new EngineError(501, 'not implemented'))
    render(<DesktopApp />)
    expect(await screen.findByRole('heading', { name: 'Add a folder to start' })).toBeInTheDocument()
    await waitFor(() => expect(platformApi.fetchPlatform).toHaveBeenCalled())
    await act(async () => { await Promise.resolve() })
    expect(screen.queryByRole('button', { name: 'Connect to a platform' })).toBeNull()
  })

  it('a platform_expired answer from the gateway switches the title bar to Sign in again', async () => {
    const { PLATFORM_EXPIRED_EVENT } = await import('../remotePlatform')
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local', scopes: ['chat', 'chat:tools'] })
    render(<DesktopApp />)
    const bar = await screen.findByTestId('title-bar')
    await within(bar).findByRole('button', { name: 'Account: dev@astonish.local' })
    expect(platformApi.fetchPlatform).toHaveBeenCalledTimes(1)
    platformApi.fetchPlatform.mockResolvedValue({ state: 'expired', url: 'https://p.example', email: 'dev@astonish.local' })
    act(() => { window.dispatchEvent(new Event(PLATFORM_EXPIRED_EVENT)) })
    await waitFor(() => expect(platformApi.fetchPlatform).toHaveBeenCalledTimes(2))
    expect(await within(bar).findByRole('button', { name: /Sign in again/ })).toBeInTheDocument()
  })

  it('closing the Connect dialog refetches the platform', async () => {
    render(<DesktopApp />)
    const bar = await screen.findByTestId('title-bar')
    await userEvent.click(await within(bar).findByRole('button', { name: 'Connect to a platform' }))
    await screen.findByRole('heading', { name: 'Connect to an Astonish platform' })
    expect(platformApi.fetchPlatform).toHaveBeenCalledTimes(1)
    // A sign-in that finished in the browser despite a late cancel.
    platformApi.fetchPlatform.mockResolvedValue({ state: 'connected', url: 'https://p.example', email: 'dev@astonish.local', scopes: ['chat', 'chat:tools'] })
    await userEvent.keyboard('{Escape}')
    await waitFor(() => expect(platformApi.fetchPlatform).toHaveBeenCalledTimes(2))
    expect(await within(bar).findByRole('button', { name: 'Account: dev@astonish.local' })).toBeInTheDocument()
  })

  it('the Connecting screen shows no Connect', async () => {
    engine.fetchHealth.mockReturnValue(new Promise(() => {}))
    render(<DesktopApp />)
    expect(screen.getByText('Starting local engine…')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Connect to a platform' })).toBeNull()
  })

  it('opens the guided setup when no model is configured; Set up later shows the banner', async () => {
    engine.fetchConfigSummary.mockResolvedValue({ ...configured, configured: false, needsSetup: true, defaultProvider: '', defaultModel: '' })
    render(<DesktopApp />)
    expect(await screen.findByRole('heading', { name: 'Welcome to Astonish' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Set up later' }))
    const bar = await screen.findByTestId('title-bar')
    await waitFor(() => expect(bar).toHaveTextContent('No model configured'))
    await userEvent.click(within(bar).getByRole('button', { name: /No model configured/ }))
    expect(await screen.findByRole('heading', { name: 'Welcome to Astonish' })).toBeInTheDocument()
  })

  it('opens Settings from the gear and ⌘, and returns with Escape keeping the selection', async () => {
    engine.listRepositories.mockResolvedValue([repo()])
    render(<DesktopApp />)
    expect(await screen.findByRole('heading', { name: 'anvil' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Settings' }))
    expect(await screen.findByRole('heading', { name: 'Settings' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Models & providers/ })).toHaveAttribute('aria-current', 'page')
    await userEvent.click(screen.getByRole('button', { name: /Appearance/ }))
    expect(await screen.findByRole('radiogroup', { name: 'Mode' })).toBeInTheDocument()
    await userEvent.keyboard('{Escape}')
    expect(await screen.findByRole('heading', { name: 'anvil' })).toBeInTheDocument()
    await userEvent.keyboard('{Meta>},{/Meta}')
    expect(await screen.findByRole('radiogroup', { name: 'Mode' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Back' }))
    expect(await screen.findByRole('heading', { name: 'anvil' })).toBeInTheDocument()
  })

  it('mounts the CLI install banner in the Ready state when astonish is not on PATH', async () => {
    engine.fetchCliStatus.mockResolvedValue({
      onPath: false, pathBinary: '', pathVersion: '', isBundledLink: false,
      bundledBinary: '/b', targetPath: '/usr/local/bin/astonish', targetExists: false, targetIsLink: false,
      targetIsDir: false, targetBroken: false, bundleTransient: false,
    })
    render(<DesktopApp />)
    expect(await screen.findByText(/Install the astonish command to use/)).toBeInTheDocument()
  })

  it('says the configuration could not be read when config.yaml is invalid', async () => {
    engine.fetchConfigSummary.mockRejectedValue(new Error('the Astonish configuration file could not be parsed'))
    render(<DesktopApp />)
    expect(await screen.findByText('The Astonish configuration could not be read')).toBeInTheDocument()
    expect(screen.queryByText(/No model configured/)).not.toBeInTheDocument()
  })

  it('returns to the failure screen when the engine exits after Ready', async () => {
    let terminated: (reason: string) => void = () => {}
    engine.onEngineTerminated.mockImplementation(async (cb: (r: string) => void) => { terminated = cb; return () => {} })
    engine.engineLogs.mockResolvedValue(['local engine exited (code Some(2), signal None)'])
    render(<DesktopApp />)
    await screen.findByRole('heading', { name: 'Add a folder to start' })
    terminated('local engine exited (code Some(2), signal None)')
    expect(await screen.findByText('Local engine failed to start')).toBeInTheDocument()
    expect(engine.resetEngineInfo).toHaveBeenCalled()
    expect(screen.getAllByText('local engine exited (code Some(2), signal None)').length).toBeGreaterThan(0)
  })

  it('treats a network failure as a lost engine, not an inline list error', async () => {
    engine.listRepositories.mockRejectedValue(new TypeError('Failed to fetch'))
    render(<DesktopApp />)
    expect(await screen.findByText('Local engine failed to start')).toBeInTheDocument()
    expect(screen.getByText('The local engine stopped responding.')).toBeInTheDocument()
  })

  it('lists sessions in the sidebar under their repository, with working spinner and read-only icon', async () => {
    engine.listRepositories.mockResolvedValue([repo()])
    engine.listSessions.mockResolvedValue([
      session(),
      session({ id: 's2', title: '', working: true }),
      session({ id: 's3', title: 'Locked one', readOnly: true }),
    ])
    render(<DesktopApp />)
    const list = await screen.findByRole('list', { name: 'anvil sessions' })
    expect(within(list).getByText('Fix the build')).toBeInTheDocument()
    expect(within(list).getByText('New session')).toBeInTheDocument()
    expect(within(list).getByLabelText('Working')).toBeInTheDocument()
    expect(within(list).getByLabelText('Read-only')).toBeInTheDocument()
    expect(within(list).getAllByText('just now').length).toBe(3)
    expect(screen.getByLabelText('anvil working')).toBeInTheDocument()
    expect(engine.listSessions).toHaveBeenCalledWith('r1')
  })

  it('opens a session from the sidebar and returns to the start page via the repository row', async () => {
    engine.listRepositories.mockResolvedValue([repo()])
    engine.listSessions.mockResolvedValue([session()])
    render(<DesktopApp />)
    await userEvent.click(await screen.findByRole('button', { name: 'session Fix the build' }))
    expect(await screen.findByText('This Mac · anvil · main')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'session Fix the build' })).toHaveAttribute('aria-current', 'page')
    await waitFor(() => expect(engine.sessionHistory).toHaveBeenCalledWith('r1', 's1'))
    await userEvent.click(screen.getByRole('button', { name: /^anvil/ }))
    expect(await screen.findByRole('heading', { name: 'anvil' })).toBeInTheDocument()
  })

  it('a missing folder shows no New session button', async () => {
    engine.listRepositories.mockResolvedValue([repo({ missing: true })])
    render(<DesktopApp />)
    expect(await screen.findByText('This folder no longer exists.')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /New session/ })).toBeNull()
    expect(screen.queryByRole('textbox', { name: 'Message Astonish' })).toBeNull()
  })

  it('the sidebar + opens the start page with the composer focused, without creating a session', async () => {
    engine.listRepositories.mockResolvedValue([repo(), repo({ id: 'r2', name: 'forge', path: '/src/forge' })])
    engine.listSessions.mockImplementation(async (rid: string) => (rid === 'r1' ? [session()] : []))
    render(<DesktopApp />)
    await userEvent.click(await screen.findByRole('button', { name: 'session Fix the build' }))
    expect(await screen.findByText('This Mac · anvil · main')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'New session in forge' }))
    expect(await screen.findByRole('heading', { name: 'forge' })).toBeInTheDocument()
    const box = screen.getByRole('textbox', { name: 'Message Astonish' })
    await waitFor(() => expect(box).toHaveFocus())
    expect(screen.getByRole('radiogroup', { name: 'Where' })).toBeInTheDocument()
    expect(engine.createSession).not.toHaveBeenCalled()
    // Pressing + again on the same start page keeps the draft and refocuses.
    await userEvent.type(box, 'draft')
    box.blur()
    await userEvent.click(screen.getByRole('button', { name: 'New session in forge' }))
    await waitFor(() => expect(screen.getByRole('textbox', { name: 'Message Astonish' })).toHaveFocus())
    expect(screen.getByRole('textbox', { name: 'Message Astonish' })).toHaveValue('draft')
    expect(engine.createSession).not.toHaveBeenCalled()
  })

  it('a prompt on the start page creates a session and sends it as the first turn', async () => {
    engine.listRepositories.mockResolvedValue([repo()])
    engine.createSession.mockResolvedValue(session({ id: 'new2', title: '', messageCount: 0 }))
    engine.engineFetch.mockResolvedValue(new Response(null, { status: 204 }))
    render(<DesktopApp />)
    await userEvent.type(await screen.findByRole('textbox', { name: 'Message Astonish' }), 'Add a README')
    await userEvent.click(screen.getByRole('button', { name: 'Send' }))
    expect(await screen.findByText('This Mac · anvil · main')).toBeInTheDocument()
    await waitFor(() => expect(engine.engineFetch).toHaveBeenCalledWith(
      expect.stringContaining('/sessions/new2/turn'),
      expect.objectContaining({ method: 'POST', body: expect.stringContaining('Add a README') }),
    ))
  })

  it('shows a New session failure inline on the start page', async () => {
    engine.listRepositories.mockResolvedValue([repo()])
    engine.createSession.mockRejectedValue(new Error('session child failed to start'))
    render(<DesktopApp />)
    await userEvent.type(await screen.findByRole('textbox', { name: 'Message Astonish' }), 'Go')
    await userEvent.click(screen.getByRole('button', { name: 'Send' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('session child failed to start')
  })

  describe('quit requested', () => {
    beforeEach(() => { (window as unknown as Record<string, unknown>).__TAURI_INTERNALS__ = {} })
    afterEach(() => { delete (window as unknown as Record<string, unknown>).__TAURI_INTERNALS__ })

    const requestQuit = async () => {
      render(<DesktopApp />)
      await screen.findByRole('heading', { name: 'Add a folder to start' })
      await waitFor(() => expect(tauri.listeners.has('app://quit-requested')).toBe(true))
      tauri.listeners.get('app://quit-requested')!()
    }

    it('quits at once with no working sessions', async () => {
      await requestQuit()
      await waitFor(() => expect(tauri.invoke).toHaveBeenCalledWith('quit_app'))
      expect(tauri.ask).not.toHaveBeenCalled()
    })

    it('asks with working sessions and quits when confirmed', async () => {
      engine.activeSessions.mockResolvedValue(2)
      tauri.ask.mockResolvedValue(true)
      await requestQuit()
      await waitFor(() => expect(tauri.invoke).toHaveBeenCalledWith('quit_app'))
      expect(tauri.ask).toHaveBeenCalledWith('2 session(s) working. Quit anyway?', expect.objectContaining({ kind: 'warning', okLabel: 'Quit', cancelLabel: 'Cancel' }))
    })

    it('stays open when the user cancels', async () => {
      engine.activeSessions.mockResolvedValue(2)
      tauri.ask.mockResolvedValue(false)
      await requestQuit()
      await waitFor(() => expect(tauri.ask).toHaveBeenCalled())
      await new Promise(r => setTimeout(r, 0))
      expect(tauri.invoke).toHaveBeenCalledWith('quit_ack')
      expect(tauri.invoke).not.toHaveBeenCalledWith('quit_app')
    })

    it('quits when the engine cannot be asked', async () => {
      engine.activeSessions.mockRejectedValue(new TypeError('Failed to fetch'))
      await requestQuit()
      await waitFor(() => expect(tauri.invoke).toHaveBeenCalledWith('quit_app'))
    })
  })

  it('search filters sessions by title, hides repositories without matches, and Escape clears it', async () => {
    engine.listRepositories.mockResolvedValue([repo(), repo({ id: 'r2', name: 'forge', path: '/src/forge' })])
    engine.listSessions.mockImplementation(async (rid: string) => (rid === 'r1'
      ? [session(), session({ id: 's2', title: 'Write docs' })]
      : [session({ id: 's3', title: 'Deploy pipeline' }), session({ id: 's4', title: '' })]))
    render(<DesktopApp />)
    const search = await screen.findByRole('searchbox', { name: 'Search sessions' })
    await screen.findByRole('button', { name: 'session Deploy pipeline' })
    await userEvent.type(search, 'BUILD')
    expect(screen.getByRole('button', { name: 'session Fix the build' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'session Write docs' })).toBeNull()
    expect(screen.queryByRole('list', { name: 'forge sessions' })).toBeNull()
    expect(screen.queryByRole('button', { name: /^forge/ })).toBeNull()
    await userEvent.clear(search)
    await userEvent.type(search, 'new sess')
    expect(screen.getByRole('button', { name: 'session New session' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /^anvil/ })).toBeNull()
    await userEvent.clear(search)
    await userEvent.type(search, 'zzz')
    expect(screen.getByText('No sessions match “zzz”')).toBeInTheDocument()
    await userEvent.keyboard('{Escape}')
    expect(search).toHaveValue('')
    expect(screen.getByRole('button', { name: 'session Write docs' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'session Deploy pipeline' })).toBeInTheDocument()
  })

  it('rename from the row menu updates the row', async () => {
    engine.listRepositories.mockResolvedValue([repo()])
    let title = 'Fix the build'
    engine.listSessions.mockImplementation(async () => [session({ title })])
    engine.renameSession.mockImplementation(async (_r: string, _s: string, t: string) => { title = t; return { id: 's1', title: t } })
    render(<DesktopApp />)
    await userEvent.click(await screen.findByRole('button', { name: 'Session actions for Fix the build' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: /Rename/ }))
    const input = screen.getByRole('textbox', { name: 'Session title' })
    await userEvent.clear(input)
    await userEvent.type(input, 'Renamed{Enter}')
    expect(await screen.findByRole('button', { name: 'session Renamed' })).toBeInTheDocument()
    expect(engine.renameSession).toHaveBeenCalledWith('r1', 's1', 'Renamed')
  })

  it('a failed rename rolls the title back and shows the error in the row', async () => {
    engine.listRepositories.mockResolvedValue([repo()])
    engine.listSessions.mockResolvedValue([session()])
    const { EngineError } = await vi.importActual<typeof import('../localEngine')>('../localEngine')
    engine.renameSession.mockRejectedValue(new EngineError(423, 'read_only'))
    render(<DesktopApp />)
    await userEvent.click(await screen.findByRole('button', { name: 'Session actions for Fix the build' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: /Rename/ }))
    const input = screen.getByRole('textbox', { name: 'Session title' })
    await userEvent.clear(input)
    await userEvent.type(input, 'Nope{Enter}')
    expect(await screen.findByRole('alert')).toHaveTextContent('open in another Astonish window')
    expect(screen.getByRole('button', { name: 'session Fix the build' })).toBeInTheDocument()
  })

  it('deleting the open session returns to the repository start page', async () => {
    engine.listRepositories.mockResolvedValue([repo()])
    let list = [session(), session({ id: 's2', title: 'Other' })]
    engine.listSessions.mockImplementation(async () => list)
    engine.deleteSession.mockImplementation(async (_r: string, sid: string) => { list = list.filter(s => s.id !== sid) })
    render(<DesktopApp />)
    await userEvent.click(await screen.findByRole('button', { name: 'session Fix the build' }))
    expect(await screen.findByText('This Mac · anvil · main')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Session actions for Fix the build' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: /Delete/ }))
    await userEvent.click(screen.getByRole('button', { name: 'Delete' }))
    expect(await screen.findByRole('heading', { name: 'anvil' })).toBeInTheDocument()
    expect(engine.deleteSession).toHaveBeenCalledWith('r1', 's1')
    expect(screen.queryByRole('button', { name: 'session Fix the build' })).toBeNull()
    expect(screen.getByRole('button', { name: 'session Other' })).toBeInTheDocument()
  })

  it('New workspace + Current changes creates the session in a workspace', async () => {
    engine.listRepositories.mockResolvedValue([repo()])
    const ws = { id: 'w1', path: '/ws/anvil', branch: 'astonish/ws-abcd1234', sourceBranch: 'main' }
    engine.createSession.mockResolvedValue(session({ id: 'new3', title: '', messageCount: 0, workspace: ws }))
    engine.engineFetch.mockResolvedValue(new Response(null, { status: 204 }))
    render(<DesktopApp />)
    const where = await screen.findByRole('radiogroup', { name: 'Where' })
    expect(within(where).getByLabelText('Current branch (main)')).toBeChecked()
    expect(screen.queryByRole('combobox', { name: 'Start from' })).toBeNull()
    await userEvent.click(within(where).getByLabelText('New workspace'))
    await userEvent.selectOptions(screen.getByRole('combobox', { name: 'Start from' }), 'Current changes')
    await userEvent.type(screen.getByRole('textbox', { name: 'Message Astonish' }), 'Try an idea')
    await userEvent.click(screen.getByRole('button', { name: 'Send' }))
    await waitFor(() => expect(engine.createSession).toHaveBeenCalledWith('r1', { workspace: { copy: 'current-work' } }))
    expect(await screen.findByText('Workspace · astonish/ws-abcd1234')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Reintegrate/ })).toBeInTheDocument()
    expect(screen.getByTestId('workspace-badge')).toHaveAttribute('title', 'astonish/ws-abcd1234')
  })

  it('a plain prompt on a git repository still starts on the current branch', async () => {
    engine.listRepositories.mockResolvedValue([repo()])
    engine.createSession.mockResolvedValue(session({ id: 'new4', title: '', messageCount: 0 }))
    engine.engineFetch.mockResolvedValue(new Response(null, { status: 204 }))
    render(<DesktopApp />)
    await userEvent.type(await screen.findByRole('textbox', { name: 'Message Astonish' }), 'Plain')
    await userEvent.click(screen.getByRole('button', { name: 'Send' }))
    await waitFor(() => expect(engine.createSession).toHaveBeenCalledWith('r1'))
    expect(screen.queryByRole('button', { name: /Reintegrate/ })).toBeNull()
  })

  it('non-git folders show no workspace choice', async () => {
    engine.listRepositories.mockResolvedValue([repo({ isGit: false, branch: '' })])
    render(<DesktopApp />)
    expect((await screen.findAllByText('not a git repository')).length).toBeGreaterThan(0)
    expect(await screen.findByRole('textbox', { name: 'Message Astonish' })).toBeInTheDocument()
    expect(screen.queryByRole('radiogroup', { name: 'Where' })).toBeNull()
  })

  it('deleting a workspace session warns that the workspace is removed', async () => {
    engine.listRepositories.mockResolvedValue([repo()])
    engine.listSessions.mockResolvedValue([session({ workspace: { id: 'w', path: '/w', branch: 'astonish/ws-9', sourceBranch: 'main' } })])
    render(<DesktopApp />)
    await userEvent.click(await screen.findByRole('button', { name: 'Session actions for Fix the build' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: /Delete/ }))
    expect(screen.getByText(/Delete this session and its workspace\? Its files, uncommitted changes and branch astonish\/ws-9 are removed; your original checkout is kept\./)).toBeInTheDocument()
  })

  it('the repository menu opens the folder in the editor or Finder', async () => {
    engine.listRepositories.mockResolvedValue([repo()])
    wb.openRepository.mockResolvedValue({ opened: 'cursor' })
    render(<DesktopApp />)
    await userEvent.click(await screen.findByRole('button', { name: 'Repository actions for anvil' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: /Open in editor/ }))
    expect(wb.openRepository).toHaveBeenCalledWith('r1', 'editor')
    await userEvent.click(screen.getByRole('button', { name: 'Repository actions for anvil' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: /Reveal in Finder/ }))
    expect(wb.openRepository).toHaveBeenCalledWith('r1', 'finder')
  })
})

describe('DesktopApp Code Cloud', () => {
  const connected = (scopes: string[], offeredScopes?: string[]) => ({
    state: 'connected', url: 'https://p.example', email: 'dev@astonish.local', scopes, ...(offeredScopes ? { offeredScopes } : {}),
  })
  const cloudSession = { id: 'cs1', title: 'Cloud work', status: 'running', updatedAt: new Date().toISOString(), projectId: 'p1' }
  const cloudProject = { id: 'p1', name: 'rocket', status: 'ready', currentEnv: 1, cloneUrl: '' }

  it('signed out: the Cloud group offers sign-in and fetches nothing', async () => {
    render(<DesktopApp />)
    const cloud = await screen.findByRole('region', { name: 'Cloud' })
    expect(screen.getByText('Signed out')).toBeInTheDocument()
    await userEvent.click(within(cloud).getByRole('button', { name: 'Sign in to use Code Cloud' }))
    expect(await screen.findByRole('heading', { name: 'Connect to an Astonish platform' })).toBeInTheDocument()
    expect(codeCloud.options).toMatchObject({ enabled: false })
  })

  it('a Cloud session opens CodeCloudMain; a Local repository returns to DesktopHome', async () => {
    engine.listRepositories.mockResolvedValue([repo()])
    platformApi.fetchPlatform.mockResolvedValue(connected(['chat', 'code']))
    codeCloud.data = cloudData({ sessions: [cloudSession], projects: [cloudProject] })
    render(<DesktopApp />)
    const cloud = await screen.findByRole('region', { name: 'Cloud' })
    await waitFor(() => expect(codeCloud.options).toMatchObject({ enabled: true, reloadKey: 'default' }))
    expect(screen.getByText('Connected')).toBeInTheDocument()
    await userEvent.click(within(cloud).getByRole('button', { name: /^session Cloud work/ }))
    const main = await screen.findByTestId('code-cloud-main')
    expect(main).not.toHaveAttribute('hidden')
    expect(main).toHaveAttribute('data-app', 'astonish_cloud')
    expect(screen.getByTestId('code-cloud-stub')).toHaveAttribute('data-session', 'cs1')
    expect(codeCloud.options).toMatchObject({ sessionId: 'cs1' })
    expect(within(cloud).getByRole('button', { name: /^session Cloud work/ })).toHaveAttribute('aria-current', 'page')
    await userEvent.click(screen.getByRole('button', { name: /^anvil/ }))
    expect(await screen.findByRole('heading', { name: 'anvil' })).toBeVisible()
    expect(screen.getByTestId('code-cloud-main')).toHaveAttribute('hidden')
    expect(within(cloud).getByRole('button', { name: /^session Cloud work/ })).not.toHaveAttribute('aria-current')
  })

  it('links inside Code Cloud stay in the Cloud area; other routes are ignored', async () => {
    platformApi.fetchPlatform.mockResolvedValue(connected(['chat', 'code']))
    codeCloud.data = cloudData({ sessions: [cloudSession], projects: [cloudProject] })
    render(<DesktopApp />)
    const cloud = await screen.findByRole('region', { name: 'Cloud' })
    await userEvent.click(within(cloud).getByRole('button', { name: /^session Cloud work/ }))
    await userEvent.click(await screen.findByRole('button', { name: 'Go to project stub' }))
    await waitFor(() => expect(screen.getByTestId('code-cloud-stub')).toHaveAttribute('data-project', 'p1'))
    expect(within(cloud).getByRole('button', { name: /^project rocket/ })).toHaveAttribute('aria-current', 'page')
    await userEvent.click(screen.getByRole('button', { name: 'Go elsewhere stub' }))
    expect(screen.getByTestId('code-cloud-stub')).toHaveAttribute('data-project', 'p1')
  })

  it('a sign-in without code shows Sign in again; a missing-scope answer re-reads the platform', async () => {
    const { dispatchScopeMissing } = await import('../studioRouter')
    platformApi.fetchPlatform.mockResolvedValue(connected(['chat', 'apps'], ['chat', 'apps', 'code']))
    render(<DesktopApp />)
    const cloud = await screen.findByRole('region', { name: 'Cloud' })
    expect(await within(cloud).findByText('Sign in again to use Code Cloud')).toBeInTheDocument()
    expect(codeCloud.options).toMatchObject({ enabled: false })
    await userEvent.click(within(cloud).getByRole('button', { name: 'Sign in again' }))
    expect(await screen.findByRole('heading', { name: 'Connect to an Astonish platform' })).toBeInTheDocument()
    const calls = platformApi.fetchPlatform.mock.calls.length
    act(() => { dispatchScopeMissing('code') })
    await waitFor(() => expect(platformApi.fetchPlatform.mock.calls.length).toBeGreaterThan(calls))
  })

  it('a platform that does not offer code says so', async () => {
    platformApi.fetchPlatform.mockResolvedValue(connected(['chat', 'apps'], ['chat', 'apps']))
    render(<DesktopApp />)
    const cloud = await screen.findByRole('region', { name: 'Cloud' })
    expect(await within(cloud).findByText('p.example does not offer Code Cloud to the desktop app yet')).toBeInTheDocument()
  })

  it('an expired sign-in asks to sign in again to the host', async () => {
    platformApi.fetchPlatform.mockResolvedValue({ state: 'expired', url: 'https://p.example', email: 'dev@astonish.local' })
    render(<DesktopApp />)
    const cloud = await screen.findByRole('region', { name: 'Cloud' })
    expect(within(cloud).getByRole('button', { name: 'Sign in again to p.example' })).toBeInTheDocument()
    expect(screen.getAllByText('Sign in again').length).toBeGreaterThan(0)
  })

  it('returning to the Code tab re-reads the platform once', async () => {
    platformApi.fetchPlatform.mockResolvedValue(connected(['chat', 'code']))
    render(<DesktopApp />)
    await openPlatform()
    await waitFor(() => expect(studio.props).not.toBeNull())
    const calls = platformApi.fetchPlatform.mock.calls.length
    const tabs = screen.getByRole('navigation', { name: 'Sections' })
    await userEvent.click(within(tabs).getByRole('button', { name: /^Code/ }))
    await waitFor(() => expect(platformApi.fetchPlatform.mock.calls.length).toBe(calls + 1))
  })

  it('the Local group collapses and the choice is remembered', async () => {
    engine.listRepositories.mockResolvedValue([repo()])
    const { unmount } = render(<DesktopApp />)
    await screen.findByRole('button', { name: /^anvil/ })
    await userEvent.click(screen.getByRole('button', { name: 'Local group' }))
    expect(screen.queryByRole('button', { name: /^anvil/ })).toBeNull()
    unmount()
    render(<DesktopApp />)
    expect(await screen.findByRole('button', { name: 'Local group' })).toHaveAttribute('aria-expanded', 'false')
  })

  describe('Open in Cloud / Continue in Cloud', () => {
    const matching = {
      ...cloudProject, repoOwner: 'acme', repoName: 'anvil', repoUrl: 'https://github.com/acme/anvil',
      cloneUrl: 'https://github.com/acme/anvil.git', updatedAt: '2026-01-01T00:00:00Z',
    }
    const originRepo = () => repo({ remote: 'git@github.com:Acme/anvil.git' })

    it('a repository whose origin matches a project shows both buttons', async () => {
      engine.listRepositories.mockResolvedValue([originRepo()])
      engine.listSessions.mockResolvedValue([session()])
      platformApi.fetchPlatform.mockResolvedValue(connected(['chat', 'code']))
      codeCloud.data = cloudData({ projects: [matching] })
      render(<DesktopApp />)
      expect(await screen.findByRole('button', { name: 'Open in Cloud · rocket' })).toBeInTheDocument()
      await userEvent.click(await screen.findByRole('button', { name: 'session Fix the build' }))
      expect(await screen.findByRole('button', { name: /Continue in Cloud/ })).toBeEnabled()
    })

    it('no matching project, signed out or without the scope: no buttons', async () => {
      engine.listRepositories.mockResolvedValue([originRepo()])
      engine.listSessions.mockResolvedValue([session()])
      codeCloud.data = cloudData({ projects: [matching] })
      const { unmount } = render(<DesktopApp />)
      expect(await screen.findByRole('heading', { name: 'anvil' })).toBeInTheDocument()
      expect(screen.queryByRole('button', { name: /Open in Cloud/ })).toBeNull()
      unmount()

      platformApi.fetchPlatform.mockResolvedValue(connected(['chat', 'apps'], ['chat', 'apps', 'code']))
      const second = render(<DesktopApp />)
      expect(await screen.findByRole('heading', { name: 'anvil' })).toBeInTheDocument()
      await screen.findByText('Sign in again to use Code Cloud')
      expect(screen.queryByRole('button', { name: /Open in Cloud/ })).toBeNull()
      second.unmount()

      platformApi.fetchPlatform.mockResolvedValue(connected(['chat', 'code']))
      codeCloud.data = cloudData({ projects: [{ ...matching, repoName: 'other' }] })
      render(<DesktopApp />)
      await waitFor(() => expect(codeCloud.options).toMatchObject({ enabled: true }))
      expect(await screen.findByRole('heading', { name: 'anvil' })).toBeInTheDocument()
      expect(screen.queryByRole('button', { name: /Open in Cloud/ })).toBeNull()
      await userEvent.click(await screen.findByRole('button', { name: 'session Fix the build' }))
      expect(await screen.findByText('This Mac · anvil · main')).toBeInTheDocument()
      expect(screen.queryByRole('button', { name: /Continue in Cloud/ })).toBeNull()
    })

    it('Open in Cloud starts a project session and opens it in the Cloud area', async () => {
      engine.listRepositories.mockResolvedValue([originRepo()])
      platformApi.fetchPlatform.mockResolvedValue(connected(['chat', 'code']))
      codeCloud.data = cloudData({ projects: [matching] })
      codeApi.createProjectSession.mockResolvedValue({ id: 'cs9', title: 'rocket', status: 'starting', createdAt: '', updatedAt: '' })
      render(<DesktopApp />)
      await userEvent.click(await screen.findByRole('button', { name: 'Open in Cloud · rocket' }))
      await waitFor(() => expect(screen.getByTestId('code-cloud-stub')).toHaveAttribute('data-session', 'cs9'))
      expect(codeApi.createProjectSession).toHaveBeenCalledWith('p1')
      expect(screen.getByTestId('code-cloud-main')).not.toHaveAttribute('hidden')
    })

    it('Continue in Cloud pushes, starts on the branch and selects the Cloud session', async () => {
      const { takePendingDraft } = await import('@/code/pendingTurn')
      engine.listRepositories.mockResolvedValue([originRepo()])
      engine.listSessions.mockResolvedValue([session()])
      platformApi.fetchPlatform.mockResolvedValue(connected(['chat', 'code']))
      codeCloud.data = cloudData({ projects: [matching] })
      engine.handoffPush.mockResolvedValue({ branch: 'astonish/fix-the-build-s1', head: 'abc', committed: true })
      engine.handoffSummary.mockResolvedValue('Summary text')
      codeApi.createProjectSession.mockResolvedValue({ id: 'cs7', title: 'Fix the build', status: 'starting', createdAt: '', updatedAt: '' })
      render(<DesktopApp />)
      await userEvent.click(await screen.findByRole('button', { name: 'session Fix the build' }))
      await userEvent.click(await screen.findByRole('button', { name: /Continue in Cloud/ }))
      await userEvent.click(await screen.findByRole('button', { name: 'Continue' }))
      await waitFor(() => expect(screen.getByTestId('code-cloud-stub')).toHaveAttribute('data-session', 'cs7'))
      expect(engine.handoffPush).toHaveBeenCalledWith('r1', 's1', 'astonish/fix-the-build-s1')
      expect(codeApi.createProjectSession).toHaveBeenCalledWith('p1', 'Fix the build', { branch: 'astonish/fix-the-build-s1' })
      expect(codeCloud.data?.refresh).toHaveBeenCalled()
      expect(takePendingDraft('cs7')).toBe('Summary text\n\nContinue from branch `astonish/fix-the-build-s1`.')
    })
  })
})
