import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const api = vi.hoisted(() => ({
  getWebSearch: vi.fn(), installWebSearch: vi.fn(), configurePerplexity: vi.fn(), clearWebSearch: vi.fn(),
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
  })

  it('sets up a key-based provider write-only and turns search off', async () => {
    api.getWebSearch.mockResolvedValue({ providers, active: 'tavily:tavily_search', perplexity: [] })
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
    api.getWebSearch.mockResolvedValue({ providers: providers.map(p => ({ ...p, active: false })), active: '', perplexity: [] })
    api.installWebSearch.mockResolvedValue(undefined)
    render(<WebSearchPane onConfigChanged={vi.fn()} />)
    const tavily = await screen.findByLabelText('Web search Tavily')
    await userEvent.click(within(tavily).getByRole('button', { name: /Use/ }))
    expect(api.installWebSearch).toHaveBeenCalledWith('tavily', '')
    expect(screen.queryByRole('button', { name: /Turn off web search/ })).toBeNull()
  })

  it('explains when no provider offers Sonar and shows errors', async () => {
    api.getWebSearch.mockRejectedValueOnce(new Error('boom')).mockResolvedValue({ providers, active: '', perplexity: [] })
    render(<WebSearchPane onConfigChanged={vi.fn()} />)
    await userEvent.click(await screen.findByRole('button', { name: /Retry/ }))
    expect(await screen.findByText(/No configured provider offers Perplexity/)).toBeInTheDocument()
  })
})
