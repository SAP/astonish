import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const api = vi.hoisted(() => ({
  providerTypes: vi.fn(), listProviders: vi.fn(), createProvider: vi.fn(), updateProvider: vi.fn(),
  deleteProvider: vi.fn(), testProvider: vi.fn(), listProviderModels: vi.fn(), setDefaultModel: vi.fn(),
}))
const storeStatus = vi.hoisted(() => ({ error: undefined as string | undefined }))
vi.mock('../localSettings', async orig => ({
  ...(await orig<typeof import('../localSettings')>()), ...api,
  listProvidersWithStatus: async () => ({ providers: await api.listProviders(), credentialStoreError: storeStatus.error }),
}))
vi.mock('@tauri-apps/api/core', () => ({ invoke: vi.fn() }))
vi.mock('@tauri-apps/plugin-dialog', () => ({ open: vi.fn() }))

import { EngineError } from '../localEngine'
import ProvidersPane, { EMPTY_PROVIDERS_TEXT } from '../settings/ProvidersPane'

const types = [
  { id: 'openai_compat', displayName: 'OpenAI compatible', auth: 'api_key', recommended: true,
    fields: [{ key: 'base_url', label: 'Base URL', default: 'https://api.openai.com/v1' }, { key: 'api_key', label: 'API Key', secret: true }] },
  { id: 'poe', displayName: 'Poe', auth: 'api_key', fields: [{ key: 'api_key', label: 'API Key', secret: true }] },
]
const entry = { name: 'fake', type: 'openai_compat', displayName: 'OpenAI compatible', fields: { base_url: 'http://x/v1' }, secretsSet: { api_key: true }, isDefault: true }

describe('ProvidersPane', () => {
  beforeEach(() => {
    storeStatus.error = undefined
    Object.values(api).forEach(f => f.mockReset())
    api.providerTypes.mockResolvedValue(types)
    api.listProviderModels.mockResolvedValue([])
  })

  it('shows the empty state and creates a provider without keeping the key', async () => {
    api.listProviders.mockResolvedValueOnce([]).mockResolvedValue([entry])
    api.createProvider.mockResolvedValue(entry)
    const changed = vi.fn()
    render(<ProvidersPane config={null} onConfigChanged={changed} />)
    expect(await screen.findByText(EMPTY_PROVIDERS_TEXT)).toBeInTheDocument()
    await userEvent.click(screen.getAllByRole('button', { name: /Add provider/ })[0])
    const dialog = await screen.findByRole('dialog')
    await userEvent.click(within(dialog).getByRole('button', { name: /OpenAI compatible/ }))
    await userEvent.type(within(dialog).getByLabelText('API Key'), 'sk-secret')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(api.createProvider).toHaveBeenCalledWith('openai_compat', 'openai_compat', { base_url: 'https://api.openai.com/v1', api_key: 'sk-secret' }))
    expect(await screen.findByRole('listitem', { name: 'Provider fake' })).toBeInTheDocument()
    expect(document.body.textContent).not.toContain('sk-secret')
    expect(changed).toHaveBeenCalled()
  })

  it('shows a duplicate name error', async () => {
    api.listProviders.mockResolvedValue([])
    api.createProvider.mockRejectedValue(new EngineError(409, 'exists'))
    render(<ProvidersPane config={null} onConfigChanged={vi.fn()} />)
    await userEvent.click((await screen.findAllByRole('button', { name: /Add provider/ }))[0])
    const dialog = await screen.findByRole('dialog')
    await userEvent.click(within(dialog).getByRole('button', { name: /OpenAI compatible/ }))
    await userEvent.type(within(dialog).getByLabelText('API Key'), 'k')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Save' }))
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('A provider with this name already exists')
  })

  it('edits with a blank secret that keeps the stored key', async () => {
    api.listProviders.mockResolvedValue([entry])
    api.updateProvider.mockResolvedValue(entry)
    render(<ProvidersPane config={null} onConfigChanged={vi.fn()} />)
    await userEvent.click(await screen.findByRole('button', { name: 'Edit fake' }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByLabelText('API Key')).toHaveAttribute('placeholder', 'Stored — leave blank to keep')
    expect(within(dialog).getByLabelText('API Key')).toHaveValue('')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(api.updateProvider).toHaveBeenCalledWith('fake', { base_url: 'http://x/v1', api_key: '' }))
  })

  it('tests and deletes with confirmation', async () => {
    api.listProviders.mockResolvedValue([entry])
    api.testProvider.mockResolvedValue({ ok: false, message: '401 unauthorized' })
    api.deleteProvider.mockResolvedValue(undefined)
    render(<ProvidersPane config={null} onConfigChanged={vi.fn()} />)
    const row = await screen.findByRole('listitem', { name: 'Provider fake' })
    expect(within(row).getByText('Default')).toBeInTheDocument()
    expect(within(row).getByText('API key set')).toBeInTheDocument()
    await userEvent.click(within(row).getByRole('button', { name: /Test/ }))
    expect(await within(row).findByRole('status')).toHaveTextContent('401 unauthorized')
    await userEvent.click(within(row).getByRole('button', { name: 'Delete fake' }))
    const dialog = await screen.findByRole('dialog')
    expect(dialog).toHaveTextContent('Its stored key is removed. You will need to choose another default model.')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Delete' }))
    await waitFor(() => expect(api.deleteProvider).toHaveBeenCalledWith('fake'))
  })

  it('shows a load error with Retry', async () => {
    api.listProviders.mockRejectedValueOnce(new Error('engine down')).mockResolvedValue([])
    render(<ProvidersPane config={null} onConfigChanged={vi.fn()} />)
    expect(await screen.findByRole('alert')).toHaveTextContent('engine down')
    await userEvent.click(screen.getByRole('button', { name: /Retry/ }))
    expect(await screen.findByText(EMPTY_PROVIDERS_TEXT)).toBeInTheDocument()
  })

  it('lists providers and explains an unreadable credential store', async () => {
    storeStatus.error = "Saved API keys can't be read"
    api.listProviders.mockResolvedValue([{ ...entry, secretsSet: {} }])
    render(<ProvidersPane config={null} onConfigChanged={vi.fn()} />)
    expect(await screen.findByText("Saved API keys can't be read")).toBeInTheDocument()
    expect(screen.getByLabelText('Provider fake')).toBeInTheDocument()
  })
})
