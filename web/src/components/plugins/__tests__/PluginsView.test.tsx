import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { PluginCard, PluginListResponse } from '@/api/plugins'
import PluginsView from '../PluginsView'

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

const card = (key: string, category: string, extra: Partial<PluginCard> = {}): PluginCard => ({
  key,
  name: key.split('@')[0],
  display_name: key.split('@')[0].toUpperCase(),
  short_description: `${key} description`,
  category,
  scope: 'platform',
  marketplace: 'openai-curated',
  state: 'available',
  components: { skills: 1, mcp: 0, runs_code: false },
  ...extra,
})

function listResponse(plugins: PluginCard[], admin = false): PluginListResponse {
  return {
    plugins,
    categories: [...new Set(plugins.map(p => p.category ?? ''))].filter(Boolean),
    can_manage_platform: admin,
    can_manage_org: false,
  }
}

describe('PluginsView', () => {
  const originalFetch = globalThis.fetch
  let calls: string[] = []
  let respond: (url: string) => Response | Promise<Response>

  beforeEach(() => {
    calls = []
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
      calls.push(url)
      return respond(url)
    }) as typeof fetch
  })

  afterEach(() => {
    globalThis.fetch = originalFetch
    vi.useRealTimers()
  })

  const noop = () => {}

  it('renders category sections with plugin cards and no heading or tabs', async () => {
    respond = () => json(listResponse([card('figma@x', 'Design'), card('github@x', 'Coding'), card('linear@x', 'Coding')], true))
    render(<PluginsView onOpenPlugin={noop} onClosePlugin={noop} />)

    expect(await screen.findByRole('heading', { level: 2, name: 'Design' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { level: 2, name: 'Coding' })).toBeInTheDocument()
    expect(screen.getByText('FIGMA')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Enable GITHUB' })).toBeInTheDocument()
    expect(screen.getByPlaceholderText('Search plugins')).toBeInTheDocument()
    expect(screen.queryByRole('heading', { level: 1 })).toBeNull()
    expect(screen.queryByRole('tab')).toBeNull()
    expect(screen.queryByText('Manage')).toBeNull()
  })

  it('shows Not available in Astonish instead of Enable for unsupported plugins', async () => {
    respond = () => json(listResponse([card('teams@x', 'Communication', { state: 'unsupported', reason: 'Not available in Astonish: only provides ChatGPT app' })]))
    render(<PluginsView onOpenPlugin={noop} onClosePlugin={noop} />)
    expect(await screen.findByText('Not available in Astonish')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Enable TEAMS' })).toBeNull()
  })

  it('shows skeletons while loading', () => {
    respond = () => new Promise<Response>(() => {})
    render(<PluginsView onOpenPlugin={noop} onClosePlugin={noop} />)
    expect(screen.getByTestId('plugins-loading')).toBeInTheDocument()
  })

  it('sends the search query and shows the no-match message', async () => {
    respond = url => (url.includes('q=') ? json(listResponse([])) : json(listResponse([card('figma@x', 'Design')])))
    render(<PluginsView onOpenPlugin={noop} onClosePlugin={noop} />)
    await screen.findByText('FIGMA')

    vi.useFakeTimers()
    fireEvent.change(screen.getByPlaceholderText('Search plugins'), { target: { value: 'zzz' } })
    await act(async () => {
      vi.advanceTimersByTime(300)
    })
    vi.useRealTimers()

    await waitFor(() => expect(calls.some(u => u.includes('/api/plugins?q=zzz'))).toBe(true))
    expect(await screen.findByText('No plugins match “zzz”.')).toBeInTheDocument()
  })

  it('opens a plugin through onOpenPlugin', async () => {
    respond = () => json(listResponse([card('figma@x', 'Design')]))
    const onOpenPlugin = vi.fn()
    render(<PluginsView onOpenPlugin={onOpenPlugin} onClosePlugin={noop} />)
    fireEvent.click(await screen.findByTestId('plugin-card-figma@x'))
    expect(onOpenPlugin).toHaveBeenCalledWith('figma@x')
  })

  it('offers plugin management to admins in the empty state', async () => {
    respond = () => json(listResponse([], true))
    const onOpenManage = vi.fn()
    render(<PluginsView onOpenPlugin={noop} onClosePlugin={noop} onOpenManage={onOpenManage} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Open plugin management' }))
    expect(onOpenManage).toHaveBeenCalled()
  })

  it('opens the sign-in popup synchronously in the Enable click, before any request', async () => {
    const plugin = card('linear@x', 'Productivity', { components: { skills: 0, mcp: 1, runs_code: false, sign_in: true } })
    respond = () => json(listResponse([plugin]))
    const originalOpen = window.open
    let requestsAtOpen = -1
    const popup = { closed: false, location: { href: '' }, close() { this.closed = true } }
    window.open = vi.fn(() => {
      requestsAtOpen = calls.length
      return popup as unknown as Window
    }) as typeof window.open
    try {
      render(<PluginsView onOpenPlugin={noop} onClosePlugin={noop} />)
      const button = await screen.findByRole('button', { name: 'Enable LINEAR' })
      const before = calls.length
      respond = url => (url.endsWith('/enable') ? json({ key: 'linear@x', state: 'enabled', sign_in: [] }) : json({ variables: [] }))
      fireEvent.click(button)
      expect(window.open).toHaveBeenCalledTimes(1)
      expect(requestsAtOpen).toBe(before)
      // No sign-in was needed after all: the unused popup is closed.
      await waitFor(() => expect(popup.closed).toBe(true))
    } finally {
      window.open = originalOpen
    }
  })

  it('hides the management link from members', async () => {
    respond = () => json(listResponse([]))
    render(<PluginsView onOpenPlugin={noop} onClosePlugin={noop} onOpenManage={noop} />)
    expect(await screen.findByText(/No plugins are available yet/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Open plugin management' })).toBeNull()
  })
})
