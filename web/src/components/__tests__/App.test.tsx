import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, act, waitFor } from '@testing-library/react'
import App from '../../App'
import { teamFetch } from '../../api/teamContext'

// Mock all heavyweight child components to isolate App rendering
vi.mock('../TopBar', () => ({ default: (props: any) => <div data-testid="top-bar" data-user={props.user?.id || ''}>TopBar</div> }))
vi.mock('../Sidebar', () => ({ default: () => <div data-testid="sidebar">Sidebar</div> }))
vi.mock('../FlowCanvas', () => ({ default: () => <div data-testid="flow-canvas">FlowCanvas</div> }))
vi.mock('../ChatPanel', () => ({ default: () => <div data-testid="chat-panel">ChatPanel</div> }))
vi.mock('../YamlDrawer', () => ({ default: () => <div data-testid="yaml-drawer">YamlDrawer</div> }))
vi.mock('../Header', () => ({ default: () => <div data-testid="header">Header</div> }))
vi.mock('../NodeEditor', () => ({ default: () => <div data-testid="node-editor">NodeEditor</div> }))
vi.mock('../EdgeEditor', () => ({ default: () => <div data-testid="edge-editor">EdgeEditor</div> }))
vi.mock('../CreateAgentModal', () => ({ default: () => null }))
vi.mock('../ConfirmDeleteModal', () => ({ default: () => null }))
vi.mock('../AIChatPanel', () => ({ default: () => null }))
vi.mock('../SettingsPage', () => ({ default: () => <div data-testid="settings-page">SettingsPage</div> }))
vi.mock('../SetupWizard', () => ({ default: ({ onComplete }: { onComplete: () => void }) => <div data-testid="setup-wizard">SetupWizard</div> }))
vi.mock('../StudioChat', () => ({ default: ({ botsUiEnabled }: { botsUiEnabled?: boolean }) => <div data-testid="studio-chat" data-bots-enabled={String(botsUiEnabled)}>StudioChat</div> }))
vi.mock('../FleetView', () => ({ default: () => <div data-testid="fleet-view">FleetView</div> }))
vi.mock('../DrillView', () => ({ default: () => <div data-testid="drill-view">DrillView</div> }))
vi.mock('../MCPDependenciesPanel', () => ({ default: () => null }))
vi.mock('../InstallMcpModal', () => ({ default: () => null }))
vi.mock('../ToastNotification', () => ({ default: () => null }))
vi.mock('../UpgradeDialog', () => ({ default: () => null }))

// Mock hooks
vi.mock('../../hooks/useTheme', () => ({
  useTheme: () => ({
    theme: 'dark',
    setTheme: vi.fn(),
    toggleTheme: vi.fn(),
    brandTheme: 'neutral',
    setBrandTheme: vi.fn(),
    setUserBrandTheme: vi.fn().mockResolvedValue(undefined),
    setPlatformBrandTheme: vi.fn().mockResolvedValue(undefined),
    userBrandPreference: '',
    platformBrandDefault: '',
    availableBrandThemes: ['neutral', 'classic', 'aster', 'nova', 'sage', 'ember'],
    refreshBrandTheme: vi.fn().mockResolvedValue(undefined),
  }),
}))
vi.mock('../../hooks/useHashRouter', () => ({
  useHashRouter: () => ({
    path: { view: 'chat', params: {} },
    navigate: vi.fn(),
    replaceHash: vi.fn(),
  }),
  buildPath: (view: string) => `/${view}`,
}))

// Mock @xyflow/react
vi.mock('@xyflow/react', () => ({
  ReactFlowProvider: ({ children }: { children: React.ReactNode }) => <div>{children}</div>,
}))

// Mock API modules
vi.mock('../../api/agents', () => ({
  fetchAgents: vi.fn().mockResolvedValue({ agents: [] }),
  fetchAgent: vi.fn().mockResolvedValue(null),
  saveAgent: vi.fn().mockResolvedValue({}),
  deleteAgent: vi.fn().mockResolvedValue({}),
  fetchTools: vi.fn().mockResolvedValue({ tools: [] }),
  checkMcpDependencies: vi.fn().mockResolvedValue(null),
  installMcpServer: vi.fn().mockResolvedValue({}),
  getMcpStoreServer: vi.fn().mockResolvedValue(null),
  installInlineMcpServer: vi.fn().mockResolvedValue({}),
}))

vi.mock('../../api/sandbox', () => ({
  fetchSandboxStatus: vi.fn().mockResolvedValue(null),
}))

vi.mock('../../utils/yamlToFlow', () => ({
  yamlToFlowAsync: vi.fn().mockResolvedValue({ nodes: [], edges: [] }),
  extractLayout: vi.fn().mockReturnValue({}),
}))

vi.mock('../../utils/flowToYaml', () => ({
  addStandaloneNode: vi.fn().mockReturnValue(''),
  addConnection: vi.fn().mockReturnValue(''),
  removeConnection: vi.fn().mockReturnValue(''),
  updateNode: vi.fn().mockReturnValue(''),
  orderYamlKeys: vi.fn().mockReturnValue(''),
}))

vi.mock('../../utils/formatters', () => ({
  snakeToTitleCase: (s: string) => s,
}))

vi.mock('js-yaml', () => {
  const load = vi.fn().mockReturnValue({})
  const dump = vi.fn().mockReturnValue('')
  return {
    default: { load, dump },
    load,
    dump,
  }
})

beforeEach(() => {
  // Mock fetch for setup status check and other API calls
  globalThis.fetch = vi.fn().mockImplementation((url: string) => {
    if (url.includes('/api/settings/status')) {
      return Promise.resolve({
        ok: true,
        json: () => Promise.resolve({ configured: true }),
      })
    }
    if (url.includes('/api/version')) {
      return Promise.resolve({
        ok: true,
        json: () => Promise.resolve({ version: 'test' }),
      })
    }
    if (url.includes('/api/updates')) {
      return Promise.resolve({
        ok: true,
        json: () => Promise.resolve(null),
      })
    }
    return Promise.resolve({
      ok: true,
      json: () => Promise.resolve({}),
    })
  }) as unknown as typeof fetch

  // Set hash to chat view
  window.location.hash = '#/chat'
})

describe('App', () => {
  it('keeps an open session mounted in no-auth mode after the refresh interval and an unrelated 401', async () => {
    const original = vi.mocked(globalThis.fetch).getMockImplementation()!
    vi.mocked(globalThis.fetch).mockImplementation((input, init) => {
      const url = String(input)
      if (url === '/api/auth/setup-status') return Promise.resolve({ ok: true, json: async () => ({ auth_mode: 'none' }) } as Response)
      if (url === '/api/auth/me') return Promise.resolve({ ok: true, json: async () => ({ user: { id: 'u' }, org: { slug: 'local' }, team: 'general' }) } as Response)
      if (url === '/api/auth/refresh' || url === '/api/test/external') return Promise.resolve(new Response('', { status: 401 }))
      return original(input, init)
    })
    const intervals = vi.spyOn(globalThis, 'setInterval')
    render(<App />)
    const session = await screen.findByTestId('studio-chat')
    await waitFor(() => expect(screen.getByTestId('top-bar')).toHaveAttribute('data-user', 'u'))
    const draft = document.createElement('textarea')
    session.appendChild(draft)
    draft.value = 'unfinished draft'
    try {
      await act(async () => { document.dispatchEvent(new Event('visibilitychange')); await Promise.resolve() })
      expect(intervals.mock.calls.some(([, delay]) => delay === 12 * 60 * 1000)).toBe(false)
      expect(screen.getByTestId('studio-chat')).toBe(session)
      expect(draft.value).toBe('unfinished draft')
      await act(async () => { await teamFetch('/api/test/external') })
      expect(screen.getByTestId('studio-chat')).toBe(session)
      expect(draft.value).toBe('unfinished draft')
      expect(vi.mocked(globalThis.fetch).mock.calls.filter(([url]) => url === '/api/auth/refresh')).toHaveLength(0)
    } finally {
      intervals.mockRestore()
    }
  })
  it('still refreshes and shows the login gate after a failed refresh in builtin mode', async () => {
    const original = vi.mocked(globalThis.fetch).getMockImplementation()!
    vi.mocked(globalThis.fetch).mockImplementation((input, init) => {
      const url = String(input)
      if (url === '/api/auth/setup-status') return Promise.resolve({ ok: true, json: async () => ({ auth_mode: 'builtin' }) } as Response)
      if (url === '/api/auth/me') return Promise.resolve({ ok: true, json: async () => ({ user: { id: 'u' }, org: { slug: 'local' }, team: 'general' }) } as Response)
      if (url === '/api/auth/refresh') return Promise.resolve(new Response('', { status: 401 }))
      return original(input, init)
    })
    const intervals = vi.spyOn(globalThis, 'setInterval')
    render(<App />)
    await screen.findByTestId('studio-chat')
    await waitFor(() => expect(screen.getByTestId('top-bar')).toHaveAttribute('data-user', 'u'))
    try {
      const refreshTimer = intervals.mock.calls.find(([, delay]) => delay === 12 * 60 * 1000)
      expect(refreshTimer).toBeDefined()
      await act(async () => { await (refreshTimer![0] as () => Promise<void>)() })
      expect(screen.queryByTestId('studio-chat')).not.toBeInTheDocument()
      expect(vi.mocked(globalThis.fetch).mock.calls.filter(([url]) => url === '/api/auth/refresh')).toHaveLength(1)
    } finally {
      intervals.mockRestore()
    }
  })

  it.each([
    ['enabled', { bots_ui_enabled: true }, true],
    ['disabled', { bots_ui_enabled: false }, false],
    ['absent', {}, false],
  ] as const)('uses the effective Bots flag when %s', async (_name, settings, enabled) => {
    const original = vi.mocked(globalThis.fetch).getMockImplementation()!
    vi.mocked(globalThis.fetch).mockImplementation((input, init) => String(input).includes('/api/auth/setup-status')
      ? Promise.resolve({ ok: false } as Response)
      : String(input).includes('/api/settings/config')
        ? Promise.resolve({ ok: true, json: async () => settings } as Response)
        : original(input, init))
    render(<App />)
    await waitFor(() => expect(screen.getByTestId('studio-chat')).toHaveAttribute('data-bots-enabled', String(enabled)))
    await waitFor(() => expect(globalThis.fetch).toHaveBeenCalledWith('/api/settings/config', expect.anything()))
  })

  it.each(['loading', 'rejected', 'http-error'] as const)('hides Bots while settings are %s', async state => {
    const original = vi.mocked(globalThis.fetch).getMockImplementation()!
    vi.mocked(globalThis.fetch).mockImplementation((input, init) => {
      if (String(input).includes('/api/auth/setup-status')) return Promise.resolve({ ok: false } as Response)
      if (String(input).includes('/api/settings/config')) {
        if (state === 'loading') return new Promise<Response>(() => {})
        if (state === 'rejected') return Promise.reject(new Error('Offline'))
        return Promise.resolve({ ok: false } as Response)
      }
      return original(input, init)
    })
    render(<App />)
    expect(await screen.findByTestId('studio-chat')).toHaveAttribute('data-bots-enabled', 'false')
    await waitFor(() => expect(globalThis.fetch).toHaveBeenCalledWith('/api/settings/config', expect.anything()))
  })
  it('renders without crashing', async () => {
    render(<App />)
    // App should render something
    expect(document.body.querySelector('div')).toBeTruthy()

    // Wait for async effects to settle
    await act(async () => {
      await new Promise(resolve => setTimeout(resolve, 0))
    })
  })

  it('shows loading state initially while checking setup', async () => {
    render(<App />)
    // During setup check, a loading spinner may appear
    // The loading state contains an animated element
    const _loadingEl = screen.queryByText(/loading/i) ||
      document.querySelector('[class*="animate"]')
    // App should either show loading or have rendered the main UI
    expect(document.body.innerHTML.length).toBeGreaterThan(0)

    // Wait for the async setup check to complete so React doesn't warn
    // about state updates outside of act()
    await act(async () => {
      await new Promise(resolve => setTimeout(resolve, 0))
    })
  })

  it('renders StudioChat when in chat view', async () => {
    render(<App />)
    // After setup check resolves, StudioChat should render for chat view
    const chatEl = await screen.findByTestId('studio-chat')
    expect(chatEl).toBeInTheDocument()
  })

  it('renders TopBar after setup check', async () => {
    render(<App />)
    const topBar = await screen.findByTestId('top-bar')
    expect(topBar).toBeInTheDocument()
  })
})
