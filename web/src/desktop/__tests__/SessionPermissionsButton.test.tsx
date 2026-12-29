import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const engine = vi.hoisted(() => ({ getSessionPermissions: vi.fn(), setSessionPermission: vi.fn() }))
vi.mock('../localEngine', async orig => ({ ...(await orig<typeof import('../localEngine')>()), ...engine }))
vi.mock('@tauri-apps/api/core', () => ({ invoke: vi.fn() }))
vi.mock('@tauri-apps/plugin-dialog', () => ({ open: vi.fn() }))

import SessionPermissionsButton from '../SessionPermissionsButton'

const perms = (over = {}) => ({ allFolders: false, allTools: false, planFullAccess: false, cliOverride: false, source: 'current_approvals', ...over })

describe('SessionPermissionsButton', () => {
  beforeEach(() => { engine.getSessionPermissions.mockReset(); engine.setSessionPermission.mockReset() })

  async function open() {
    await userEvent.click(screen.getByRole('button', { name: 'Session permissions' }))
  }

  it('loads and toggles a grant', async () => {
    engine.getSessionPermissions.mockResolvedValue(perms())
    engine.setSessionPermission.mockResolvedValue(perms({ allFolders: true, source: 'session_all_folders' }))
    render(<SessionPermissionsButton repoId="r1" sessionId="s1" />)
    await open()
    expect(await screen.findByText('Asking for each tool')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('switch', { name: 'Access to all folders' }))
    expect(engine.setSessionPermission).toHaveBeenCalledWith('r1', 's1', 'all_folders', true)
    expect(await screen.findByText('Granted for this session')).toBeInTheDocument()
  })

  it('rolls back on error', async () => {
    engine.getSessionPermissions.mockResolvedValue(perms())
    engine.setSessionPermission.mockRejectedValue(new Error('nope'))
    render(<SessionPermissionsButton repoId="r1" sessionId="s1" />)
    await open()
    const sw = await screen.findByRole('switch', { name: 'Run all tools without asking' })
    await userEvent.click(sw)
    expect(await screen.findByRole('alert')).toHaveTextContent('nope')
    expect(screen.getByRole('switch', { name: 'Run all tools without asking' })).not.toBeChecked()
  })

  it('locks the switches under the CLI override and revokes plan access', async () => {
    engine.getSessionPermissions.mockResolvedValue(perms({ cliOverride: true, source: 'cli_override' }))
    const { unmount } = render(<SessionPermissionsButton repoId="r1" sessionId="s1" />)
    await open()
    expect(await screen.findByText('Auto-approve is on in the composer')).toBeInTheDocument()
    expect(screen.getByRole('switch', { name: 'Access to all folders' })).toBeDisabled()
    unmount()

    engine.getSessionPermissions.mockResolvedValue(perms({ planFullAccess: true, source: 'plan_full_access' }))
    engine.setSessionPermission.mockResolvedValue(perms())
    render(<SessionPermissionsButton repoId="r1" sessionId="s1" />)
    await open()
    await userEvent.click(await screen.findByRole('button', { name: 'Revoke' }))
    expect(engine.setSessionPermission).toHaveBeenCalledWith('r1', 's1', 'plan_full_access', false)
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Revoke' })).not.toBeInTheDocument())
  })

  it('shows a load error with Retry and is disabled when read-only', async () => {
    engine.getSessionPermissions.mockRejectedValueOnce(new Error('down')).mockResolvedValue(perms())
    const { rerender } = render(<SessionPermissionsButton repoId="r1" sessionId="s1" />)
    await open()
    expect(await screen.findByRole('alert')).toHaveTextContent('down')
    await userEvent.click(screen.getByRole('button', { name: /Retry/ }))
    expect(await screen.findByText('Asking for each tool')).toBeInTheDocument()
    rerender(<SessionPermissionsButton repoId="r1" sessionId="s1" readOnly />)
  })

  it('is disabled when read-only', () => {
    render(<SessionPermissionsButton repoId="r1" sessionId="s1" readOnly />)
    expect(screen.getByRole('button', { name: 'Session permissions' })).toBeDisabled()
  })
})
