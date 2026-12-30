import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const api = vi.hoisted(() => ({
  providerTypes: vi.fn(), listProviders: vi.fn(), createProvider: vi.fn(), updateProvider: vi.fn(),
  testProvider: vi.fn(), listProviderModels: vi.fn(), setDefaultModel: vi.fn(),
  startProviderAuth: vi.fn(), providerAuthStatus: vi.fn(), cancelProviderAuth: vi.fn(),
}))
vi.mock('../localSettings', async orig => ({ ...(await orig<typeof import('../localSettings')>()), ...api }))
vi.mock('@tauri-apps/api/core', () => ({ invoke: vi.fn() }))
vi.mock('@tauri-apps/plugin-dialog', () => ({ open: vi.fn() }))

import SetupView from '../settings/SetupView'

const types = [
  { id: 'openai_compat', displayName: 'OpenAI compatible', auth: 'api_key', recommended: true,
    fields: [{ key: 'base_url', label: 'Base URL', default: 'http://x/v1' }, { key: 'api_key', label: 'API Key', secret: true }] },
  { id: 'copilot_oauth', displayName: 'GitHub Copilot', auth: 'device_code', recommended: true, fields: [] },
]

describe('SetupView', () => {
  beforeEach(() => {
    Object.values(api).forEach(f => f.mockReset())
    api.providerTypes.mockResolvedValue(types)
    api.listProviders.mockResolvedValue([])
    api.createProvider.mockResolvedValue({})
    api.updateProvider.mockResolvedValue({})
    api.listProviderModels.mockResolvedValue([{ id: 'fake-a' }, { id: 'fake-b' }])
    api.setDefaultModel.mockResolvedValue({})
    api.cancelProviderAuth.mockResolvedValue(undefined)
  })

  async function toConnect() {
    await userEvent.click(await screen.findByRole('button', { name: 'Get started' }))
    await userEvent.click(screen.getByRole('button', { name: /OpenAI compatible/ }))
  }

  it('walks welcome → provider → connect → model → done', async () => {
    api.testProvider.mockResolvedValue({ ok: true, message: 'Connected' })
    const onFinish = vi.fn()
    const onAdd = vi.fn()
    render(<SetupView onDefer={vi.fn()} onFinish={onFinish} onAdd={onAdd} />)
    await toConnect()
    await userEvent.type(screen.getByLabelText('API Key'), 'k')
    await userEvent.click(screen.getByRole('button', { name: 'Continue' }))
    await waitFor(() => expect(api.createProvider).toHaveBeenCalledWith('openai_compat', 'openai_compat', { base_url: 'http://x/v1', api_key: 'k' }))
    expect(await screen.findByRole('heading', { name: 'Choose a model' })).toBeInTheDocument()
    await userEvent.type(screen.getByLabelText('Search models'), 'b')
    expect(screen.queryByRole('option', { name: 'fake-a' })).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('option', { name: 'fake-b' }))
    await userEvent.click(screen.getByRole('button', { name: 'Finish' }))
    expect(api.setDefaultModel).toHaveBeenCalledWith('openai_compat', 'fake-b')
    expect(await screen.findByRole('heading', { name: "You're ready" })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /Add a folder/ }))
    expect(onFinish).toHaveBeenCalled()
    expect(onAdd).toHaveBeenCalled()
  })

  it('offers Edit and retry after a failed test, and Back paths', async () => {
    api.testProvider.mockResolvedValueOnce({ ok: false, message: '401 unauthorized' }).mockResolvedValue({ ok: true, message: 'ok' })
    render(<SetupView onDefer={vi.fn()} onFinish={vi.fn()} onAdd={vi.fn()} />)
    await toConnect()
    await userEvent.type(screen.getByLabelText('API Key'), 'bad')
    await userEvent.click(screen.getByRole('button', { name: 'Continue' }))
    expect(await screen.findByText(/401 unauthorized/)).toBeInTheDocument()
    await userEvent.clear(screen.getByLabelText('API Key'))
    await userEvent.type(screen.getByLabelText('API Key'), 'good')
    await userEvent.click(screen.getByRole('button', { name: 'Edit and retry' }))
    await waitFor(() => expect(api.updateProvider).toHaveBeenCalledWith('openai_compat', { base_url: 'http://x/v1', api_key: 'good' }))
    expect(await screen.findByRole('heading', { name: 'Choose a model' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /Back/ }))
    expect(await screen.findByRole('heading', { name: /Connect/ })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /Back/ }))
    expect(await screen.findByRole('heading', { name: 'Choose a provider' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /Back/ }))
    expect(await screen.findByRole('heading', { name: 'Welcome to Astonish' })).toBeInTheDocument()
  })

  it('signs in with a device code then picks a model', async () => {
    api.startProviderAuth.mockResolvedValue({ flowId: 'f', userCode: 'AB-12', verificationUrl: 'https://github.com/login/device', expiresIn: 900, opened: true })
    api.providerAuthStatus.mockResolvedValue({ status: 'done', provider: 'copilot_oauth' })
    render(<SetupView onDefer={vi.fn()} onFinish={vi.fn()} onAdd={vi.fn()} />)
    await userEvent.click(await screen.findByRole('button', { name: 'Get started' }))
    await userEvent.click(screen.getByRole('button', { name: /GitHub Copilot/ }))
    await userEvent.click(screen.getByRole('button', { name: 'Sign in with GitHub' }))
    expect(await screen.findByText('AB-12')).toBeInTheDocument()
    expect(await screen.findByRole('heading', { name: 'Choose a model' }, { timeout: 4000 })).toBeInTheDocument()
    expect(api.listProviderModels).toHaveBeenCalledWith('copilot_oauth')
  })

  it('defers and opens at the model step when providers exist', async () => {
    const onDefer = vi.fn()
    const { unmount } = render(<SetupView onDefer={onDefer} onFinish={vi.fn()} onAdd={vi.fn()} />)
    await userEvent.click(await screen.findByRole('button', { name: 'Set up later' }))
    expect(onDefer).toHaveBeenCalled()
    unmount()
    api.listProviders.mockResolvedValue([{ name: 'p', type: 'openai_compat', displayName: '', fields: {}, secretsSet: {}, isDefault: false }])
    render(<SetupView onDefer={vi.fn()} onFinish={vi.fn()} onAdd={vi.fn()} />)
    expect(await screen.findByRole('heading', { name: 'Choose a model' })).toBeInTheDocument()
    // The model list loads in an effect after the step renders.
    await waitFor(() => expect(api.listProviderModels).toHaveBeenCalledWith('p'))
  })

  it('takes a manual model id when the provider lists none', async () => {
    api.listProviders.mockResolvedValue([{ name: 'p', type: 'openai_compat', displayName: '', fields: {}, secretsSet: {}, isDefault: false }])
    api.listProviderModels.mockResolvedValue([])
    render(<SetupView onDefer={vi.fn()} onFinish={vi.fn()} onAdd={vi.fn()} />)
    await userEvent.type(await screen.findByLabelText('Model id'), 'my-model')
    await userEvent.click(screen.getByRole('button', { name: 'Finish' }))
    expect(api.setDefaultModel).toHaveBeenCalledWith('p', 'my-model')
  })
})
