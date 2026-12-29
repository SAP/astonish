import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const api = vi.hoisted(() => ({
  listMcpServers: vi.fn(), createMcpServer: vi.fn(), updateMcpServer: vi.fn(), deleteMcpServer: vi.fn(),
  setMcpServerEnabled: vi.fn(), testMcpServer: vi.fn(),
}))
vi.mock('../localSettings', async orig => ({ ...(await orig<typeof import('../localSettings')>()), ...api }))
vi.mock('@tauri-apps/api/core', () => ({ invoke: vi.fn() }))

import { EngineError } from '../localEngine'
import McpServersPane, { EMPTY_MCP_TEXT } from '../settings/McpServersPane'

const mine = { name: 'tool', transport: 'stdio', command: '/usr/bin/tool', args: ['--x'], envKeys: ['TOKEN'], enabled: true, standard: false }
const builtin = { name: 'codegraph', displayName: 'CodeGraph', transport: 'stdio', command: 'npx', args: [], envKeys: [], enabled: true, standard: true }

describe('McpServersPane', () => {
  beforeEach(() => {
    Object.values(api).forEach(f => f.mockReset())
  })

  it('shows loading, then the error with Retry', async () => {
    api.listMcpServers.mockRejectedValueOnce(new Error('engine down')).mockResolvedValue([builtin])
    render(<McpServersPane onConfigChanged={vi.fn()} />)
    expect(screen.getByLabelText('Loading')).toBeInTheDocument()
    expect(await screen.findByText('engine down')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /Retry/ }))
    expect(await screen.findByText(EMPTY_MCP_TEXT)).toBeInTheDocument()
    expect(screen.getByLabelText('MCP server codegraph')).toBeInTheDocument()
    // Built-in rows have only the switch.
    expect(within(screen.getByLabelText('MCP server codegraph')).queryByRole('button', { name: /Delete/ })).toBeNull()
  })

  it('adds a stdio server with masked env values', async () => {
    api.listMcpServers.mockResolvedValueOnce([]).mockResolvedValue([mine])
    api.createMcpServer.mockResolvedValue(undefined)
    const changed = vi.fn()
    render(<McpServersPane onConfigChanged={changed} />)
    await screen.findByText(EMPTY_MCP_TEXT)
    await userEvent.click(screen.getByRole('button', { name: /Add server/ }))
    const dialog = await screen.findByRole('dialog')
    await userEvent.type(within(dialog).getByLabelText('Name'), 'tool')
    await userEvent.type(within(dialog).getByLabelText('Command'), '/usr/bin/tool')
    await userEvent.type(within(dialog).getByLabelText('Arguments (one per line)'), '--x{enter}--y')
    await userEvent.click(within(dialog).getByRole('button', { name: /Add variable/ }))
    await userEvent.type(within(dialog).getByLabelText('Variable 1 name'), 'TOKEN')
    const value = within(dialog).getByLabelText('Variable 1 value')
    expect(value).toHaveAttribute('type', 'password')
    await userEvent.type(value, 'secret-1')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(api.createMcpServer).toHaveBeenCalledWith('tool', {
      transport: 'stdio', command: '/usr/bin/tool', args: ['--x', '--y'], env: [{ key: 'TOKEN', value: 'secret-1' }],
    }))
    expect(changed).toHaveBeenCalled()
    expect(await screen.findByLabelText('MCP server tool')).toBeInTheDocument()
  })

  it('edits with stored env values kept and shows a 409 on create', async () => {
    api.listMcpServers.mockResolvedValue([mine])
    api.updateMcpServer.mockResolvedValue(undefined)
    render(<McpServersPane onConfigChanged={vi.fn()} />)
    await userEvent.click(await screen.findByRole('button', { name: 'Edit tool' }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('Stored')).toBeInTheDocument()
    expect(within(dialog).queryByLabelText('Variable 1 value')).toBeNull()
    await userEvent.click(within(dialog).getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(api.updateMcpServer).toHaveBeenCalledWith('tool', expect.objectContaining({ env: [{ key: 'TOKEN', keep: true }], enabled: true })))

    api.createMcpServer.mockRejectedValue(new EngineError(409, 'exists'))
    await userEvent.click(screen.getByRole('button', { name: /Add server/ }))
    const d2 = await screen.findByRole('dialog')
    await userEvent.type(within(d2).getByLabelText('Name'), 'tool')
    await userEvent.type(within(d2).getByLabelText('Command'), 'x')
    await userEvent.click(within(d2).getByRole('button', { name: 'Save' }))
    expect(await within(d2).findByText('An MCP server with this name already exists')).toBeInTheDocument()
  })

  it('tests, toggles with rollback and deletes after confirm', async () => {
    api.listMcpServers.mockResolvedValue([mine, builtin])
    api.testMcpServer.mockResolvedValueOnce({ status: 'error', tools: [], error: 'exec: /usr/bin/tool: not found' })
      .mockResolvedValueOnce({ status: 'healthy', tools: ['a', 'b'] })
    api.setMcpServerEnabled.mockRejectedValue(new Error('locked'))
    api.deleteMcpServer.mockResolvedValue(undefined)
    render(<McpServersPane onConfigChanged={vi.fn()} />)
    const row = await screen.findByLabelText('MCP server tool')
    await userEvent.click(within(row).getByRole('button', { name: /Test/ }))
    expect(await within(row).findByText(/not found/)).toBeInTheDocument()
    await userEvent.click(within(row).getByRole('button', { name: /Test/ }))
    expect(await within(row).findByText(/2 tools/)).toBeInTheDocument()

    const sw = within(row).getByRole('switch', { name: 'Enable tool' })
    await userEvent.click(sw)
    expect(await within(row).findByText('locked')).toBeInTheDocument()
    expect(sw).toHaveAttribute('data-state', 'checked')

    await userEvent.click(within(row).getByRole('button', { name: 'Delete tool' }))
    const dialog = await screen.findByRole('dialog')
    await userEvent.click(within(dialog).getByRole('button', { name: /Delete/ }))
    await waitFor(() => expect(api.deleteMcpServer).toHaveBeenCalledWith('tool'))
  })
})
