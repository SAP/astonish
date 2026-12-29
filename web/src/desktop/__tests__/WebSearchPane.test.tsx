import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const api = vi.hoisted(() => ({
  getWebSearch: vi.fn(), getPerplexityOptions: vi.fn(), installWebSearch: vi.fn(), configurePerplexity: vi.fn(), clearWebSearch: vi.fn(),
}))
vi.mock('../localSettings', async orig => ({ ...(await orig<typeof import('../localSettings')>()), ...api }))
vi.mock('@tauri-apps/api/core', () => ({ invoke: vi.fn() }))

import WebSearchPane from '../settings/WebSearchPane'

const providers = [
  { id: 'perplexity', displayName: 'Perplexity / Sonar', description: 'Model search', kind: 'model', installed: false, active: false, requiresKey: false },
  { id: 'tavily', displayName: 'Tavily', description: 'Tavily search', kind: 'mcp', installed: true, active: true, requiresKey: true },
  { id: 'brave-search', displayName: 'Brave Search', description: 'Brave', kind: 'mcp', installed: false, active: false, requiresKey: true },
]

describe('WebSearchPane', () => {
  beforeEach(() => {
    Object.values(api).forEach(f => f.mockReset())
    api.getPerplexityOptions.mockResolvedValue([])
  })

  it('sets up a key-based provider write-only and turns search off', async () => {
    api.getWebSearch.mockResolvedValue({ providers, active: 'tavily:tavily_search' })
    api.installWebSearch.mockResolvedValue(undefined)
    api.clearWebSearch.mockResolvedValue(undefined)
    const changed = vi.fn()
    render(<WebSearchPane onConfigChanged={changed} />)
    const tavily = await screen.findByLabelText('Web search Tavily')
    expect(within(tavily).getByText('Active')).toBeInTheDocument()
    expect(within(tavily).getByText('API key set')).toBeInTheDocument()
    const brave = screen.getByLabelText('Web search Brave Search')
    await userEvent.click(within(brave).getByRole('button', { name: /Set up/ }))
    const input = within(brave).getByLabelText('Brave Search API key')
    expect(input).toHaveAttribute('type', 'password')
    await userEvent.type(input, 'brave-key')
    await userEvent.click(within(brave).getByRole('button', { name: /Save/ }))
    await waitFor(() => expect(api.installWebSearch).toHaveBeenCalledWith('brave-search', 'brave-key'))
    expect(changed).toHaveBeenCalled()
    expect(screen.queryByDisplayValue('brave-key')).toBeNull()

    await userEvent.click(screen.getByRole('button', { name: /Turn off web search/ }))
    expect(api.clearWebSearch).toHaveBeenCalled()
  })

  it('re-selects an installed provider without a key', async () => {
    api.getWebSearch.mockResolvedValue({ providers: providers.map(p => ({ ...p, active: false })), active: '' })
    api.installWebSearch.mockResolvedValue(undefined)
    render(<WebSearchPane onConfigChanged={vi.fn()} />)
    const tavily = await screen.findByLabelText('Web search Tavily')
    await userEvent.click(within(tavily).getByRole('button', { name: /Use/ }))
    expect(api.installWebSearch).toHaveBeenCalledWith('tavily', '')
    expect(screen.queryByRole('button', { name: /Turn off web search/ })).toBeNull()
  })

  it('explains when no provider offers Sonar and shows errors', async () => {
    api.getWebSearch.mockRejectedValueOnce(new Error('boom')).mockResolvedValue({ providers, active: '' })
    render(<WebSearchPane onConfigChanged={vi.fn()} />)
    await userEvent.click(await screen.findByRole('button', { name: /Retry/ }))
    expect(await screen.findByText(/No configured provider offers Perplexity/)).toBeInTheDocument()
  })

  it('shows the list before the slow Sonar lookup finishes, then the options', async () => {
    let release: (v: unknown) => void = () => {}
    api.getWebSearch.mockResolvedValue({ providers, active: 'perplexity:perplexity_web_search', perplexityProvider: 'sap', perplexityModel: 'sonar-pro' })
    api.getPerplexityOptions.mockReturnValue(new Promise(r => { release = r }))
    render(<WebSearchPane onConfigChanged={vi.fn()} />)
    const px = await screen.findByLabelText('Web search Perplexity / Sonar')
    expect(within(px).getByText('sap · sonar-pro')).toBeInTheDocument()
    expect(within(px).getByText(/Looking for Sonar models/)).toBeInTheDocument()
    expect(screen.getByLabelText('Web search Tavily')).toBeInTheDocument()
    release([{ provider: 'sap', models: ['sonar', 'sonar-pro'] }])
    expect(await within(px).findByRole('combobox', { name: 'Perplexity provider' })).toBeInTheDocument()
  })

  it('reports a failed Sonar lookup with Retry', async () => {
    api.getWebSearch.mockResolvedValue({ providers, active: '' })
    api.getPerplexityOptions.mockRejectedValueOnce(new Error('timeout')).mockResolvedValue([])
    render(<WebSearchPane onConfigChanged={vi.fn()} />)
    const px = await screen.findByLabelText('Web search Perplexity / Sonar')
    expect(await within(px).findByText(/Could not list Sonar models: timeout/)).toBeInTheDocument()
    await userEvent.click(within(px).getByRole('button', { name: 'Retry' }))
    expect(await within(px).findByText(/No configured provider offers/)).toBeInTheDocument()
  })
})
