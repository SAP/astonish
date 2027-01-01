import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'

vi.mock('@tauri-apps/plugin-notification', () => ({ isPermissionGranted: vi.fn(), requestPermission: vi.fn(), sendNotification: vi.fn() }))
vi.mock('@tauri-apps/plugin-dialog', () => ({ open: vi.fn(), ask: vi.fn() }))
vi.mock('@tauri-apps/api/core', () => ({ invoke: vi.fn() }))
vi.mock('@tauri-apps/api/event', () => ({ listen: vi.fn().mockResolvedValue(() => {}) }))

const eng = vi.hoisted(() => ({ fetchConfigSummary: vi.fn() }))
vi.mock('../localEngine', async orig => ({
  ...(await orig<typeof import('../localEngine')>()),
  fetchConfigSummary: (...a: unknown[]) => eng.fetchConfigSummary(...a),
}))
const settings = vi.hoisted(() => ({ listProviders: vi.fn(), listProviderModels: vi.fn(), setDefaultModel: vi.fn() }))
vi.mock('../localSettings', async orig => ({
  ...(await orig<typeof import('../localSettings')>()),
  listProviders: (...a: unknown[]) => settings.listProviders(...a),
  listProviderModels: (...a: unknown[]) => settings.listProviderModels(...a),
  setDefaultModel: (...a: unknown[]) => settings.setDefaultModel(...a),
}))

import type { Repository } from '../localEngine'
import LocalHome from '../LocalHome'

const repo: Repository = { id: 'r1', name: 'anvil', path: '/src/anvil', branch: 'main', remote: '', isGit: false, missing: false, addedAt: '' }

beforeEach(() => {
  window.localStorage.clear()
  eng.fetchConfigSummary.mockReset()
  eng.fetchConfigSummary.mockResolvedValue({ configured: true, defaultProvider: 'fake', defaultModel: 'fake-a', providers: ['fake'] })
  settings.listProviders.mockReset()
  settings.listProviders.mockResolvedValue([{ name: 'fake' }])
  settings.listProviderModels.mockReset()
  settings.listProviderModels.mockResolvedValue([{ id: 'fake-a' }, { id: 'fake-b' }])
  settings.setDefaultModel.mockReset()
})

describe('LocalHome model chip', () => {
  it('a pick before the session exists goes to the new session, never to the default', async () => {
    const onStart = vi.fn()
    const onModelChanged = vi.fn()
    render(<LocalHome repository={repo} onStart={onStart} onModelChanged={onModelChanged} />)
    const chip = screen.getByRole('button', { name: 'Model' })
    await waitFor(() => expect(chip).toHaveTextContent('fake · fake-a'))
    await userEvent.click(chip)
    await userEvent.click(await screen.findByRole('button', { name: /Browse models/ }))
    await userEvent.click((await screen.findAllByText('fake-b'))[0])
    await waitFor(() => expect(screen.getByRole('button', { name: 'Model' })).toHaveTextContent('fake · fake-b'))
    expect(settings.setDefaultModel).not.toHaveBeenCalled()

    await userEvent.type(screen.getByRole('textbox', { name: 'Message Astonish' }), 'fix it')
    await userEvent.click(screen.getByRole('button', { name: 'Send' }))
    expect(onStart).toHaveBeenCalledWith(expect.objectContaining({ text: 'fix it', model: { provider: 'fake', model: 'fake-b' } }))
    expect(settings.setDefaultModel).not.toHaveBeenCalled()
  })

  it('without a pick the new session starts on the default (no model in the request)', async () => {
    const onStart = vi.fn()
    render(<LocalHome repository={repo} onStart={onStart} />)
    await waitFor(() => expect(screen.getByRole('button', { name: 'Model' })).toHaveTextContent('fake · fake-a'))
    await userEvent.type(screen.getByRole('textbox', { name: 'Message Astonish' }), 'go')
    await userEvent.click(screen.getByRole('button', { name: 'Send' }))
    expect(onStart).toHaveBeenCalledTimes(1)
    expect(onStart.mock.calls[0][0].model).toBeUndefined()
  })
})
