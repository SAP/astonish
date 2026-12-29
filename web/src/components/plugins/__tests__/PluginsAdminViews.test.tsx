import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { PluginOverrideDTO } from '@/api/plugins'
import OrgPluginsAdmin from '../OrgPluginsAdmin'
import PlatformPluginsAdmin from '../PlatformPluginsAdmin'

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

const figma: PluginOverrideDTO = { key: 'figma@openai-curated', marketplace: 'openai-curated', display_name: 'Figma', category: 'Design', hidden: false }

describe('Plugins admin views', () => {
  const originalFetch = globalThis.fetch
  let calls: { url: string; method: string; body?: string }[] = []
  let overrides: PluginOverrideDTO[] = []

  beforeEach(() => {
    calls = []
    overrides = [figma]
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
      const method = init?.method?.toUpperCase() ?? 'GET'
      calls.push({ url, method, body: typeof init?.body === 'string' ? init.body : undefined })
      if (url.includes('/admin/marketplaces')) return json({ scope: 'org', marketplaces: [] })
      if (url.includes('/admin/catalog')) return json({ scope: 'org', plugins: [] })
      if (url.includes('/admin/overrides')) {
        if (method === 'GET') return json({ overrides })
        return json({})
      }
      return json({})
    }) as typeof fetch
  })

  afterEach(() => {
    globalThis.fetch = originalFetch
  })

  it('PlatformPluginsAdmin manages platform marketplaces', async () => {
    render(<PlatformPluginsAdmin />)
    expect(screen.getByText('Marketplaces and plugins offered to every organization.')).toBeInTheDocument()
    await waitFor(() => expect(calls.some(c => c.url.includes('/admin/marketplaces?scope=platform'))).toBe(true))
    expect(calls.some(c => c.url.includes('/admin/overrides'))).toBe(false)
  })

  it('OrgPluginsAdmin manages org scope and lists inherited platform plugins without platform controls', async () => {
    render(<OrgPluginsAdmin />)
    expect(screen.getByRole('heading', { name: 'Organization marketplaces' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Organization plugins' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Inherited from platform' })).toBeInTheDocument()
    expect(await screen.findByText('Figma')).toBeInTheDocument()
    await waitFor(() => expect(calls.some(c => c.url.includes('/admin/marketplaces?scope=org'))).toBe(true))
    expect(calls.some(c => c.url.includes('/admin/overrides'))).toBe(true)
    expect(calls.some(c => c.url.includes('scope=platform'))).toBe(false)
  })

  it('toggling the hide switch calls setOverride', async () => {
    render(<OrgPluginsAdmin />)
    await userEvent.click(await screen.findByRole('switch', { name: 'Hide Figma' }))
    await waitFor(() => {
      const call = calls.find(c => c.url.includes('/admin/overrides') && c.method !== 'GET')
      expect(call).toBeDefined()
      expect(call?.url).toContain(encodeURIComponent('figma@openai-curated'))
    })
  })

  it('shows the inherited empty state', async () => {
    overrides = []
    render(<OrgPluginsAdmin />)
    expect(await screen.findByText('No platform plugins are offered to this organization.')).toBeInTheDocument()
  })
})
