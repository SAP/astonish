import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { PluginDetail } from '@/api/plugins'
import PluginDetailSheet from '../PluginDetailSheet'

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

function detail(extra: Partial<PluginDetail> = {}): PluginDetail {
  return {
    key: 'figma@openai-curated',
    name: 'figma',
    display_name: 'Figma',
    short_description: 'Design files',
    long_description: 'Work with Figma designs.',
    category: 'Design',
    developer: 'Figma, Inc.',
    capabilities: ['Read'],
    scope: 'platform',
    marketplace: 'openai-curated',
    state: 'available',
    components: { skills: 1, mcp: 2, runs_code: true, unsupported: ['hooks'] },
    skills: [{ name: 'design-review', description: 'Review a design' }],
    mcp_servers: [
      { name: 'figma-remote', kind: 'remote', host: 'mcp.figma.com', status: 'ok' },
      { name: 'figma-local', kind: 'sandbox', status: 'requires_sandbox' },
    ],
    variables: [{ name: 'FIGMA_TOKEN', set: false }],
    source: {
      marketplace: 'openai-curated',
      repo: 'openai/plugins',
      sha: 'a1b2c3d4e5f6',
      version: '1.2.0',
      license: 'MIT',
      privacy_url: 'https://figma.com/privacy',
      terms_url: 'https://figma.com/terms',
    },
    ...extra,
  }
}

describe('PluginDetailSheet', () => {
  const originalFetch = globalThis.fetch
  let calls: { url: string; method: string; body?: string }[] = []
  let current: PluginDetail
  let enableResponse: Record<string, unknown> | null = null
  let startStatus = 200

  beforeEach(() => {
    calls = []
    current = detail()
    enableResponse = null
    startStatus = 200
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
      const method = init?.method?.toUpperCase() ?? 'GET'
      calls.push({ url, method, body: typeof init?.body === 'string' ? init.body : undefined })
      if (url.endsWith('/enable')) return json(enableResponse ?? { key: current.key, state: 'enabled', sign_in: [] })
      if (url.endsWith('/oauth/start')) {
        if (startStatus === 409) return json({ error: 'not configured', code: 'oauth_client_required' }, 409)
        return json({ authorize_url: 'https://idp.example/authorize', state: 'st-1', server: 'linear' })
      }
      if (method === 'DELETE' && url.includes('/oauth/')) return json({ key: current.key, state: 'needs_setup', reason: 'sign_in_required', sign_in: ['linear'] })
      if (url.endsWith('/disable')) return json({ key: current.key, state: 'disabled' })
      return json(current)
    }) as typeof fetch
  })

  afterEach(() => {
    globalThis.fetch = originalFetch
    vi.restoreAllMocks()
  })

  const oauthServer = (status: 'needs_sign_in' | 'connected' | 'sign_in_unavailable') => ({
    name: 'linear',
    kind: 'remote' as const,
    host: 'mcp.linear.app',
    status,
    connectable: status !== 'sign_in_unavailable',
  })

  it('renders skills, MCP badges and source', async () => {
    render(<PluginDetailSheet pluginKey={current.key} onClose={() => {}} onChanged={() => {}} />)
    expect(await screen.findByText('design-review')).toBeInTheDocument()
    expect(screen.getByText('Remote · mcp.figma.com')).toBeInTheDocument()
    expect(screen.getByText('Requires sandbox')).toBeInTheDocument()
    expect(screen.getByText('hooks')).toBeInTheDocument()
    const repo = screen.getByRole('link', { name: /openai\/plugins/ })
    expect(repo).toHaveAttribute('href', 'https://github.com/openai/plugins')
    expect(repo).toHaveAttribute('rel', 'noopener noreferrer')
    expect(screen.getByText('a1b2c3d')).toBeInTheDocument()
    expect(screen.getByText('MIT')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /Publisher privacy policy/ })).toHaveAttribute('href', 'https://figma.com/privacy')
    expect(screen.getByRole('link', { name: /Publisher terms/ })).toBeInTheDocument()
  })

  it('does not render manifest links with non-http schemes', async () => {
    current = detail({ source: { ...detail().source, homepage: 'javascript:alert(1)', privacy_url: 'data:text/html,x', terms_url: 'https://figma.com/terms' } })
    render(<PluginDetailSheet pluginKey={current.key} onClose={() => {}} onChanged={() => {}} />)
    expect(await screen.findByRole('link', { name: /Publisher terms/ })).toHaveAttribute('href', 'https://figma.com/terms')
    expect(screen.queryByRole('link', { name: /Homepage/ })).toBeNull()
    expect(screen.queryByRole('link', { name: /Publisher privacy policy/ })).toBeNull()
  })

  it('keeps Enable disabled until variables are filled and sends them', async () => {
    const onChanged = vi.fn()
    render(<PluginDetailSheet pluginKey={current.key} onClose={() => {}} onChanged={onChanged} />)
    const enable = await screen.findByRole('button', { name: 'Enable' })
    expect(enable).toBeDisabled()

    fireEvent.change(screen.getByLabelText('FIGMA_TOKEN'), { target: { value: 'secret-1' } })
    expect(enable).toBeEnabled()
    fireEvent.click(enable)

    await waitFor(() => expect(onChanged).toHaveBeenCalled())
    const call = calls.find(c => c.url.endsWith('/enable'))
    expect(call?.method).toBe('POST')
    expect(call?.url).toContain(encodeURIComponent('figma@openai-curated'))
    expect(JSON.parse(call?.body ?? '{}')).toEqual({ variables: { FIGMA_TOKEN: 'secret-1' } })
  })

  it('disables an enabled plugin', async () => {
    current = detail({ state: 'enabled', variables: [{ name: 'FIGMA_TOKEN', set: true }] })
    const onChanged = vi.fn()
    render(<PluginDetailSheet pluginKey={current.key} onClose={() => {}} onChanged={onChanged} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Disable' }))
    await waitFor(() => expect(onChanged).toHaveBeenCalled())
    expect(calls.some(c => c.url.endsWith('/disable') && c.method === 'POST')).toBe(true)
    expect(screen.queryByRole('button', { name: 'Enable' })).toBeNull()
  })

  it('shows only Disable when the plugin was disabled by an admin', async () => {
    current = detail({ state: 'disabled_by_admin', reason: 'Hidden by your organization' })
    render(<PluginDetailSheet pluginKey={current.key} onClose={() => {}} onChanged={() => {}} />)
    expect(await screen.findByRole('button', { name: 'Disable' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Enable' })).toBeNull()
    expect(screen.getByText('Hidden by your organization')).toBeInTheDocument()
  })

  it('shows the reason and no Enable for a plugin Astonish cannot run', async () => {
    current = detail({
      state: 'unsupported', reason: 'Not available in Astonish: only provides ChatGPT app',
      skills: [], mcp_servers: [], variables: [], components: { skills: 0, mcp: 0, runs_code: false, unsupported: ['ChatGPT app'] },
    })
    render(<PluginDetailSheet pluginKey={current.key} onClose={() => {}} onChanged={() => {}} />)
    expect(await screen.findByTestId('plugin-unsupported-reason')).toHaveTextContent('ChatGPT app')
    expect(screen.queryByRole('button', { name: 'Enable' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Disable' })).toBeNull()
  })

  it('offers Disable for an unsupported plugin the user enabled earlier', async () => {
    current = detail({
      state: 'unsupported', user_enabled: true, reason: 'Not available in Astonish: only provides ChatGPT app',
      skills: [], mcp_servers: [], variables: [], components: { skills: 0, mcp: 0, runs_code: false, unsupported: ['ChatGPT app'] },
    })
    render(<PluginDetailSheet pluginKey={current.key} onClose={() => {}} onChanged={() => {}} />)
    expect(await screen.findByRole('button', { name: 'Disable' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Enable' })).toBeNull()
  })

  it('starts sign-in right after Enable when the response lists servers to connect', async () => {
    current = detail({ variables: [], mcp_servers: [oauthServer('needs_sign_in')] })
    enableResponse = { key: current.key, state: 'needs_setup', reason: 'sign_in_required', sign_in: ['linear'] }
    const popup = { closed: false, location: { href: '' }, close: vi.fn() }
    const open = vi.spyOn(window, 'open').mockReturnValue(popup as unknown as Window)
    render(<PluginDetailSheet pluginKey={current.key} onClose={() => {}} onChanged={() => {}} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Enable' }))
    expect(open).toHaveBeenCalledWith('', 'astonish-plugin-oauth', 'popup,width=520,height=720')
    await waitFor(() => expect(calls.some(c => c.url.endsWith('/oauth/start'))).toBe(true))
    const start = calls.find(c => c.url.endsWith('/oauth/start'))
    expect(JSON.parse(start?.body ?? '{}')).toEqual({ server: 'linear' })
    await waitFor(() => expect(popup.location.href).toBe('https://idp.example/authorize'))
    popup.closed = true
    expect(await screen.findByText('Sign-in was cancelled.', {}, { timeout: 3000 })).toBeInTheDocument()
  })

  it('shows Connected with Disconnect for a connected server', async () => {
    current = detail({ state: 'enabled', variables: [], mcp_servers: [oauthServer('connected')] })
    const onChanged = vi.fn()
    render(<PluginDetailSheet pluginKey={current.key} onClose={() => {}} onChanged={onChanged} />)
    expect(await screen.findByText('Connected')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Disconnect linear' }))
    await waitFor(() => expect(onChanged).toHaveBeenCalled())
    const del = calls.find(c => c.method === 'DELETE')
    expect(del?.url).toContain(`/api/plugins/${encodeURIComponent(current.key)}/oauth/linear`)
  })

  it('offers Connect in the footer and per server when sign-in is required', async () => {
    current = detail({ state: 'needs_setup', reason: 'sign_in_required', variables: [], mcp_servers: [oauthServer('needs_sign_in')] })
    render(<PluginDetailSheet pluginKey={current.key} onClose={() => {}} onChanged={() => {}} />)
    expect(await screen.findByText('Sign-in required')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Connect linear' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Connect' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Disable' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Enable' })).toBeNull()
  })

  it('shows the admin message for sign_in_unavailable', async () => {
    current = detail({ state: 'needs_setup', reason: 'sign_in_required', variables: [], mcp_servers: [oauthServer('sign_in_unavailable')] })
    render(<PluginDetailSheet pluginKey={current.key} onClose={() => {}} onChanged={() => {}} />)
    expect(await screen.findByText("Sign-in isn't configured for this plugin. Ask your administrator.")).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Connect linear' })).toBeNull()
  })

  it('shows the admin message when start returns 409', async () => {
    current = detail({ state: 'needs_setup', reason: 'sign_in_required', variables: [], mcp_servers: [oauthServer('needs_sign_in')] })
    startStatus = 409
    const popup = { closed: false, location: { href: '' }, close: vi.fn(() => { popup.closed = true }) }
    vi.spyOn(window, 'open').mockReturnValue(popup as unknown as Window)
    render(<PluginDetailSheet pluginKey={current.key} onClose={() => {}} onChanged={() => {}} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Connect linear' }))
    const msgs = await screen.findAllByText("Sign-in isn't configured for this plugin. Ask your administrator.")
    expect(msgs.length).toBeGreaterThan(0)
    expect(popup.close).toHaveBeenCalled()
    expect(screen.queryByRole('button', { name: 'Connect linear' })).toBeNull()
  })
})
