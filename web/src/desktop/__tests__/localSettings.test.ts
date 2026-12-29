import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const invokeMock = vi.fn()
vi.mock('@tauri-apps/api/core', () => ({ invoke: (...args: unknown[]) => invokeMock(...args) }))
vi.mock('@tauri-apps/plugin-dialog', () => ({ open: vi.fn() }))

import { EngineError, resetEngineInfo } from '../localEngine'
import {
  cancelProviderAuth, createProvider, deleteProvider, deviceAuthKindFor, DeviceAuthKind, listProviderModels, listProviders,
  providerAuthStatus, providerTypes, setDefaultModel, startProviderAuth, testProvider, updateProvider,
} from '../localSettings'

const BASE = 'http://127.0.0.1:4321/local/v1'

function json(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
}

describe('localSettings', () => {
  let fetchMock: ReturnType<typeof vi.fn>
  beforeEach(() => {
    resetEngineInfo()
    ;(window as unknown as Record<string, unknown>).__TAURI_INTERNALS__ = {}
    invokeMock.mockResolvedValue({ baseUrl: 'http://127.0.0.1:4321', token: 'tok' })
    fetchMock = vi.fn()
    vi.stubGlobal('fetch', fetchMock)
  })
  afterEach(() => {
    delete (window as unknown as Record<string, unknown>).__TAURI_INTERNALS__
    vi.unstubAllGlobals()
  })
  const last = () => {
    const [url, init] = fetchMock.mock.calls[fetchMock.mock.calls.length - 1]
    return { url: url as string, method: (init?.method ?? 'GET') as string, body: init?.body ? JSON.parse(init.body as string) : undefined }
  }

  it('reads types and providers', async () => {
    fetchMock.mockResolvedValueOnce(json(200, { types: [{ id: 'openai', auth: 'api_key', fields: [] }] }))
    expect((await providerTypes())[0].id).toBe('openai')
    expect(last().url).toBe(`${BASE}/providers/types`)
    fetchMock.mockResolvedValueOnce(json(200, { providers: [] }))
    expect(await listProviders()).toEqual([])
  })

  it('creates, updates and deletes with the right bodies', async () => {
    fetchMock.mockResolvedValueOnce(json(201, { provider: { name: 'p' } }))
    await createProvider('p', 'openai', { api_key: 'k' })
    expect(last()).toEqual({ url: `${BASE}/providers`, method: 'POST', body: { name: 'p', type: 'openai', fields: { api_key: 'k' } } })
    fetchMock.mockResolvedValueOnce(json(200, { provider: { name: 'my p' } }))
    await updateProvider('my p', { api_key: '' })
    expect(last()).toEqual({ url: `${BASE}/providers/my%20p`, method: 'PUT', body: { fields: { api_key: '' } } })
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 204 }))
    await deleteProvider('p')
    expect(last().method).toBe('DELETE')
  })

  it('surfaces a duplicate name as EngineError exists', async () => {
    fetchMock.mockResolvedValueOnce(json(409, { error: 'exists' }))
    const err = await createProvider('p', 'openai', {}).catch(e => e)
    expect(err).toBeInstanceOf(EngineError)
    expect((err as EngineError).code).toBe('exists')
  })

  it('tests, lists models and sets the default', async () => {
    fetchMock.mockResolvedValueOnce(json(200, { ok: false, message: 'bad key' }))
    expect(await testProvider({ type: 'openai', fields: { api_key: 'x' } })).toEqual({ ok: false, message: 'bad key' })
    expect(last().url).toBe(`${BASE}/providers/test`)
    fetchMock.mockResolvedValueOnce(json(200, { models: [{ id: 'm' }] }))
    expect(await listProviderModels('p')).toEqual([{ id: 'm' }])
    expect(last().url).toBe(`${BASE}/providers/p/models`)
    fetchMock.mockResolvedValueOnce(json(200, { configured: true }))
    await setDefaultModel('p', 'm')
    expect(last()).toEqual({ url: `${BASE}/config/default`, method: 'PUT', body: { provider: 'p', model: 'm' } })
  })

  it('drives device sign-in', async () => {
    expect(deviceAuthKindFor('copilot_oauth')).toBe(DeviceAuthKind.Copilot)
    expect(deviceAuthKindFor('openai')).toBeNull()
    fetchMock.mockResolvedValueOnce(json(201, { flowId: 'f1', userCode: 'AB-12', verificationUrl: 'https://x', expiresIn: 900, opened: true }))
    expect((await startProviderAuth('copilot', 'gh')).userCode).toBe('AB-12')
    expect(last()).toEqual({ url: `${BASE}/provider-auth`, method: 'POST', body: { kind: 'copilot', name: 'gh' } })
    fetchMock.mockResolvedValueOnce(json(200, { status: 'pending' }))
    expect((await providerAuthStatus('f1')).status).toBe('pending')
    fetchMock.mockResolvedValueOnce(new Response(null, { status: 204 }))
    await cancelProviderAuth('f1')
    expect(last()).toMatchObject({ url: `${BASE}/provider-auth/f1`, method: 'DELETE' })
  })
})
