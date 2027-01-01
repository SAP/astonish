import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const invokeMock = vi.fn()
vi.mock('@tauri-apps/api/core', () => ({ invoke: (...args: unknown[]) => invokeMock(...args) }))
vi.mock('@tauri-apps/plugin-dialog', () => ({ open: vi.fn() }))

import {
  addRepository, engineFetch, engineRequest, EngineError, EngineUnavailableError, fetchHealth, getEngineInfo, handoffPush, handoffSummary,
  HandoffSummaryCode, HandoffSummaryError, resetEngineInfo, saveDownload,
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

  it('defaults Content-Type to JSON only for string bodies', async () => {
    const fetchMock = vi.fn().mockImplementation(async () => jsonResponse(200, {}))
    vi.stubGlobal('fetch', fetchMock)
    await engineFetch('/local/v1/x', { method: 'POST', body: '{}' })
    expect(new Headers(fetchMock.mock.calls[0][1].headers).get('Content-Type')).toBe('application/json')
    const form = new FormData()
    form.append('f', new Blob(['x']), 'x.txt')
    await engineFetch('/local/v1/remote/upload', { method: 'POST', body: form })
    expect(new Headers(fetchMock.mock.calls[1][1].headers).has('Content-Type')).toBe(false)
    await engineFetch('/local/v1/remote/upload', { method: 'POST', body: new Blob(['x']) })
    expect(new Headers(fetchMock.mock.calls[2][1].headers).has('Content-Type')).toBe(false)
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

  it('engineRequest returns error answers without throwing', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse(404, { error: 'nope' })))
    const res = await engineRequest('/local/v1/remote/x')
    expect(res.status).toBe(404)
  })

  it('saveDownload posts the blob to the downloads route', async () => {
    const fetchMock = vi.fn().mockResolvedValue(jsonResponse(200, { path: '/d/a b.pdf', name: 'a b.pdf' }))
    vi.stubGlobal('fetch', fetchMock)
    const blob = new Blob(['%PDF'])
    await expect(saveDownload(blob, 'a b.pdf')).resolves.toEqual({ path: '/d/a b.pdf', name: 'a b.pdf' })
    const [url, init] = fetchMock.mock.calls[0]
    expect(url).toBe('http://127.0.0.1:4321/local/v1/downloads?name=a%20b.pdf')
    expect(init.method).toBe('POST')
    expect(init.body).toBe(blob)
  })

  it('handoffPush posts the branch and returns the pushed head', async () => {
    const fetchMock = vi.fn().mockResolvedValue(jsonResponse(200, { branch: 'astonish/x-1', head: 'abc', committed: true }))
    vi.stubGlobal('fetch', fetchMock)
    await expect(handoffPush('r1', 's1', 'astonish/x-1')).resolves.toEqual({ branch: 'astonish/x-1', head: 'abc', committed: true })
    const [url, init] = fetchMock.mock.calls[0]
    expect(url).toBe('http://127.0.0.1:4321/local/v1/repositories/r1/sessions/s1/handoff/push')
    expect(init.method).toBe('POST')
    expect(JSON.parse(init.body)).toEqual({ branch: 'astonish/x-1' })
  })

  it('handoffPush surfaces the git message as EngineError', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse(409, { error: 'Permission denied (publickey)' })))
    const err = await handoffPush('r1', 's1', 'astonish/x-1').catch(e => e)
    expect(err).toBeInstanceOf(EngineError)
    expect(err.status).toBe(409)
    expect(err.message).toBe('Permission denied (publickey)')
  })

  it('handoffSummary returns the summary', async () => {
    const fetchMock = vi.fn().mockResolvedValue(jsonResponse(200, { summary: '## Goal' }))
    vi.stubGlobal('fetch', fetchMock)
    await expect(handoffSummary('r1', 's1', 'astonish/x-1')).resolves.toBe('## Goal')
    expect(fetchMock.mock.calls[0][0]).toBe('http://127.0.0.1:4321/local/v1/repositories/r1/sessions/s1/handoff-summary')
    expect(JSON.parse(fetchMock.mock.calls[0][1].body)).toEqual({ branch: 'astonish/x-1' })
  })

  it('handoffSummary maps 409 codes to HandoffSummaryError', async () => {
    for (const [code, text] of [
      [HandoffSummaryCode.NoModel, 'No model is configured for this session'],
      [HandoffSummaryCode.Empty, 'This session has no conversation yet'],
      [HandoffSummaryCode.Busy, 'Wait for the agent to finish'],
    ] as const) {
      vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse(409, { error: code })))
      const err = await handoffSummary('r1', 's1', 'astonish/x-1').catch(e => e)
      expect(err).toBeInstanceOf(HandoffSummaryError)
      expect(err.code).toBe(code)
      expect(err.message).toBe(text)
    }
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(jsonResponse(501, { error: 'not supported' })))
    const other = await handoffSummary('r1', 's1', 'astonish/x-1').catch(e => e)
    expect(other).toBeInstanceOf(EngineError)
  })
})
