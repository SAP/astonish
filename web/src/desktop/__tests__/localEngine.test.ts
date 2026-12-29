import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const invokeMock = vi.fn()
vi.mock('@tauri-apps/api/core', () => ({ invoke: (...args: unknown[]) => invokeMock(...args) }))
vi.mock('@tauri-apps/plugin-dialog', () => ({ open: vi.fn() }))

import {
  addRepository, EngineError, EngineUnavailableError, fetchHealth, getEngineInfo, resetEngineInfo,
} from '../localEngine'

function jsonResponse(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
}

describe('localEngine', () => {
  beforeEach(() => {
    resetEngineInfo()
    invokeMock.mockReset()
    ;(window as unknown as Record<string, unknown>).__TAURI_INTERNALS__ = {}
    invokeMock.mockResolvedValue({ baseUrl: 'http://127.0.0.1:4321', token: 'tok-123' })
  })
  afterEach(() => {
    delete (window as unknown as Record<string, unknown>).__TAURI_INTERNALS__
    vi.unstubAllGlobals()
    vi.unstubAllEnvs()
  })

  it('gets engine info from Tauri and sends the bearer token', async () => {
    const fetchMock = vi.fn().mockResolvedValue(jsonResponse(200, { status: 'ok', version: 'v', configDir: '/c' }))
    vi.stubGlobal('fetch', fetchMock)
    const health = await fetchHealth()
    expect(health.status).toBe('ok')
    expect(invokeMock).toHaveBeenCalledWith('engine_info')
    const [url, init] = fetchMock.mock.calls[0]
    expect(url).toBe('http://127.0.0.1:4321/local/v1/health')
    expect(new Headers(init.headers).get('Authorization')).toBe('Bearer tok-123')
  })

  it('maps 409 to a duplicate result', async () => {
    const repo = { id: 'abc', name: 'r', path: '/r', branch: 'main', remote: '', isGit: true, missing: false, addedAt: '' }
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse(409, { error: 'already added', repository: repo })))
    await expect(addRepository('/r')).resolves.toEqual({ status: 'duplicate', repository: repo })
  })

  it('maps error JSON to EngineError', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse(400, { error: 'bad path' })))
    const err = await addRepository('rel').catch(e => e)
    expect(err).toBeInstanceOf(EngineError)
    expect(err.status).toBe(400)
    expect(err.message).toBe('bad path')
  })

  it('throws EngineUnavailableError without Tauri or env', async () => {
    delete (window as unknown as Record<string, unknown>).__TAURI_INTERNALS__
    vi.stubEnv('VITE_ASTONISH_ENGINE_URL', '')
    vi.stubEnv('VITE_ASTONISH_ENGINE_TOKEN', '')
    await expect(getEngineInfo()).rejects.toBeInstanceOf(EngineUnavailableError)
  })

  it('uses VITE_ASTONISH_ENGINE_* outside Tauri', async () => {
    delete (window as unknown as Record<string, unknown>).__TAURI_INTERNALS__
    vi.stubEnv('VITE_ASTONISH_ENGINE_URL', 'http://127.0.0.1:9999/')
    vi.stubEnv('VITE_ASTONISH_ENGINE_TOKEN', 'env-token')
    await expect(getEngineInfo()).resolves.toEqual({ baseUrl: 'http://127.0.0.1:9999', token: 'env-token' })
  })
})
