import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const api = vi.hoisted(() => ({
  getCodeIntel: vi.fn(), setCodeIntel: vi.fn(), getCodegraphStatus: vi.fn(), buildCodegraph: vi.fn(),
}))
vi.mock('../localSettings', async orig => ({ ...(await orig<typeof import('../localSettings')>()), ...api }))
vi.mock('@tauri-apps/api/core', () => ({ invoke: vi.fn() }))

import CodeIntelPane, { NPX_MISSING_TEXT } from '../settings/CodeIntelPane'

const repo = (id: string, name: string) => ({ id, name, path: `/src/${name}`, branch: 'main', remote: '', isGit: true, missing: false, addedAt: '' })

describe('CodeIntelPane', () => {
  beforeEach(() => {
    Object.values(api).forEach(f => f.mockReset())
  })
  afterEach(() => { vi.useRealTimers() })

  it('shows statuses, builds an index and polls until ready', async () => {
    api.getCodeIntel.mockResolvedValue({ builtinTools: true, codegraph: true, npxAvailable: true })
    api.getCodegraphStatus.mockImplementation(async (id: string) => (id === 'a' ? { status: 'none' } : { status: 'failed', error: 'init failed' }))
    api.buildCodegraph.mockResolvedValue(undefined)
    render(<CodeIntelPane repositories={[repo('a', 'alpha'), repo('b', 'beta')]} onConfigChanged={vi.fn()} />)
    const a = await screen.findByLabelText('Index alpha')
    expect(await within(a).findByText('Not indexed')).toBeInTheDocument()
    const b = screen.getByLabelText('Index beta')
    expect(await within(b).findByText('Failed')).toHaveAttribute('title', 'init failed')
    expect(within(b).getByRole('button', { name: 'Rebuild' })).toBeEnabled()

    vi.useFakeTimers({ shouldAdvanceTime: true })
    api.getCodegraphStatus.mockResolvedValueOnce({ status: 'building' }).mockResolvedValue({ status: 'ready' })
    await userEvent.click(within(a).getByRole('button', { name: 'Build index' }))
    expect(api.buildCodegraph).toHaveBeenCalledWith('a')
    expect(await within(a).findByText('Indexing…')).toBeInTheDocument()
    expect(within(a).getByRole('button', { name: 'Build index' })).toBeDisabled()
    await act(async () => { await vi.advanceTimersByTimeAsync(3100) })
    await act(async () => { await vi.advanceTimersByTimeAsync(3100) })
    expect(await within(a).findByText('Ready')).toBeInTheDocument()
  })

  it('warns without npx and disables builds when unavailable', async () => {
    api.getCodeIntel.mockResolvedValue({ builtinTools: true, codegraph: true, npxAvailable: false })
    api.getCodegraphStatus.mockResolvedValue({ status: 'unavailable', error: 'Requires Node.js (npx)' })
    render(<CodeIntelPane repositories={[repo('a', 'alpha')]} onConfigChanged={vi.fn()} />)
    expect(await screen.findByText(new RegExp(NPX_MISSING_TEXT.replace(/[()]/g, '\\$&')))).toBeInTheDocument()
    const a = screen.getByLabelText('Index alpha')
    expect(await within(a).findByText('Unavailable')).toBeInTheDocument()
    expect(within(a).getByRole('button', { name: 'Build index' })).toBeDisabled()
  })

  it('toggles settings and rolls back on error', async () => {
    api.getCodeIntel.mockResolvedValue({ builtinTools: true, codegraph: true, npxAvailable: true })
    api.setCodeIntel.mockResolvedValueOnce({ builtinTools: false, codegraph: true, npxAvailable: true }).mockRejectedValueOnce(new Error('save failed'))
    const changed = vi.fn()
    render(<CodeIntelPane repositories={[]} onConfigChanged={changed} />)
    const tools = await screen.findByRole('switch', { name: 'Built-in code tools' })
    await userEvent.click(tools)
    await waitFor(() => expect(api.setCodeIntel).toHaveBeenCalledWith({ builtinTools: false }))
    expect(tools).toHaveAttribute('data-state', 'unchecked')
    expect(changed).toHaveBeenCalled()
    const cg = screen.getByRole('switch', { name: 'CodeGraph' })
    await userEvent.click(cg)
    expect(await screen.findByText('save failed')).toBeInTheDocument()
    expect(cg).toHaveAttribute('data-state', 'checked')
    expect(screen.getByText('Add a folder to index it.')).toBeInTheDocument()
  })
})
