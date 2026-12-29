import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { PluginOAuthConfig } from '@/api/plugins'
import PluginOAuthSettingsDialog from '../PluginOAuthSettingsDialog'

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

function config(extra: Partial<PluginOAuthConfig['servers'][number]> = {}): PluginOAuthConfig {
  return {
    redirect_uri: 'http://localhost:9393/api/plugins/oauth/callback',
    servers: [
      {
        server: 'linear',
        url: 'https://mcp.linear.app/mcp',
        declared_scopes: ['read'],
        mode: 'dynamic',
        client_id: '',
        has_secret: false,
        authorize_url: '',
        token_url: '',
        scopes: [],
        ...extra,
      },
    ],
  }
}

describe('PluginOAuthSettingsDialog', () => {
  const originalFetch = globalThis.fetch
  let calls: { url: string; method: string; body?: string }[] = []
  let current: PluginOAuthConfig

  beforeEach(() => {
    calls = []
    current = config()
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
      const method = init?.method?.toUpperCase() ?? 'GET'
      const body = typeof init?.body === 'string' ? init.body : undefined
      calls.push({ url, method, body })
      if (method === 'PUT') {
        const b = JSON.parse(body ?? '{}') as Record<string, unknown>
        return json({ ...current.servers[0], ...b, has_secret: !!b.client_secret || current.servers[0].has_secret, scopes: b.scopes ?? [] })
      }
      return json(current)
    }) as typeof fetch
  })

  afterEach(() => {
    globalThis.fetch = originalFetch
  })

  const renderDialog = () =>
    render(<PluginOAuthSettingsDialog scope="org" pluginKey="linear@x" pluginName="Linear" open onOpenChange={() => {}} />)

  it('shows the redirect URL and never pre-fills a saved secret', async () => {
    current = config({ mode: 'static', client_id: 'cid-1', has_secret: true })
    renderDialog()
    expect(await screen.findByDisplayValue('http://localhost:9393/api/plugins/oauth/callback')).toBeInTheDocument()
    expect(calls[0].url).toContain('/api/plugins/admin/catalog/linear%40x/oauth?scope=org')
    const secret = screen.getByLabelText('Client secret')
    expect(secret).toHaveValue('')
    expect(secret).toHaveAttribute('type', 'password')
    expect(secret).toHaveAttribute('placeholder', '•••• saved')
    expect(screen.getByLabelText('Client ID')).toHaveValue('cid-1')
    expect(screen.getByText('Remove saved secret')).toBeInTheDocument()
  })

  it('saves a static client with client_id and leaves a blank secret out of the body', async () => {
    current = config({ mode: 'static', client_id: '', has_secret: true })
    renderDialog()
    fireEvent.change(await screen.findByLabelText('Client ID'), { target: { value: 'my-client' } })
    fireEvent.change(screen.getByLabelText('Scopes'), { target: { value: 'read write' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(calls.some(c => c.method === 'PUT')).toBe(true))
    const put = calls.find(c => c.method === 'PUT')
    expect(put?.url).toContain('/api/plugins/admin/catalog/linear%40x/oauth/linear?scope=org')
    const body = JSON.parse(put?.body ?? '{}') as Record<string, unknown>
    expect(body).toEqual({ mode: 'static', client_id: 'my-client', scopes: ['read', 'write'] })
    expect('client_secret' in body).toBe(false)
    expect(await screen.findByText('Saved')).toBeInTheDocument()
    expect(screen.getByLabelText('Client secret')).toHaveValue('')
  })

  it('sends a typed secret and clear_secret when removing the saved one', async () => {
    current = config({ mode: 'static', client_id: 'cid', has_secret: true })
    renderDialog()
    fireEvent.change(await screen.findByLabelText('Client secret'), { target: { value: 's3cret' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(calls.filter(c => c.method === 'PUT').length).toBe(1))
    expect(JSON.parse(calls.filter(c => c.method === 'PUT')[0].body ?? '{}')).toMatchObject({ client_secret: 's3cret' })

    fireEvent.click(screen.getByRole('checkbox'))
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(calls.filter(c => c.method === 'PUT').length).toBe(2))
    const body = JSON.parse(calls.filter(c => c.method === 'PUT')[1].body ?? '{}') as Record<string, unknown>
    expect(body.clear_secret).toBe(true)
    expect('client_secret' in body).toBe(false)
  })

  it('shows save errors inline', async () => {
    current = config({ mode: 'static', client_id: 'cid' })
    globalThis.fetch = vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) =>
      init?.method === 'PUT' ? json({ error: 'token_url must use https' }, 400) : json(current),
    ) as typeof fetch
    renderDialog()
    fireEvent.click(await screen.findByRole('button', { name: 'Save' }))
    expect(await screen.findByText('token_url must use https')).toBeInTheDocument()
  })

  it('hides static client fields in automatic mode', async () => {
    renderDialog()
    expect(await screen.findByText('https://mcp.linear.app/mcp')).toBeInTheDocument()
    expect(screen.queryByLabelText('Client ID')).toBeNull()
    expect(screen.queryByLabelText('Client secret')).toBeNull()
  })
})
