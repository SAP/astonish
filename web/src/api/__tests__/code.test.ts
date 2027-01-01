import { describe, it, expect, vi, afterEach } from 'vitest'
import {
  CODE_CLOUD_APP,
  codeTerminalWsUrl,
  fetchCodeBrowserStatus,
  hasCodeTerminalResolver,
  resolveCodeTerminalWsUrl,
  setCodeTerminalResolver,
  createCodeSession,
  createProjectSession,
  deleteCodeSession,
  fetchCodePorts,
  getCodeSession,
  listCodeSessions,
  pauseCodeSession,
  resumeCodeSession,
} from '../code'
import { setActiveTeam } from '../teamContext'

function mockResponse(data: unknown, ok = true, status = 200, statusText = 'OK') {
  return vi.fn().mockResolvedValue({
    ok,
    status,
    statusText,
    json: () => Promise.resolve(data),
    text: () => Promise.resolve(data == null ? '' : typeof data === 'string' ? data : JSON.stringify(data)),
  })
}

const session = {
  id: 's1',
  title: 'Todo app',
  status: 'running',
  createdAt: '2026-01-01T00:00:00Z',
  updatedAt: '2026-01-01T00:00:00Z',
  workspace: '/root/workspace',
  isRunning: false,
}

function call(i = 0): [string, RequestInit] {
  return (globalThis.fetch as ReturnType<typeof vi.fn>).mock.calls[i] as [string, RequestInit]
}

describe('code API', () => {
  const originalFetch = globalThis.fetch
  afterEach(() => {
    globalThis.fetch = originalFetch
    setActiveTeam(null)
    setCodeTerminalResolver(null)
  })

  it('exports the cloud app name', () => {
    expect(CODE_CLOUD_APP).toBe('astonish_cloud')
  })

  it('listCodeSessions GETs /api/code/sessions', async () => {
    globalThis.fetch = mockResponse([session])
    await expect(listCodeSessions()).resolves.toEqual([session])
    const [url, init] = call()
    expect(url).toBe('/api/code/sessions')
    expect(init.method).toBeUndefined()
  })

  it('listCodeSessions tolerates a null body', async () => {
    globalThis.fetch = mockResponse(null)
    await expect(listCodeSessions()).resolves.toEqual([])
  })

  it('getCodeSession GETs an encoded id', async () => {
    globalThis.fetch = mockResponse(session)
    await expect(getCodeSession('a/b')).resolves.toEqual(session)
    expect(call()[0]).toBe('/api/code/sessions/a%2Fb')
  })

  it('createCodeSession POSTs the title as JSON', async () => {
    globalThis.fetch = mockResponse({ ...session, status: 'starting' }, true, 201)
    const created = await createCodeSession('Todo app')
    expect(created.status).toBe('starting')
    const [url, init] = call()
    expect(url).toBe('/api/code/sessions')
    expect(init.method).toBe('POST')
    expect(JSON.parse(init.body as string)).toEqual({ title: 'Todo app' })
    expect(new Headers(init.headers).get('Content-Type')).toBe('application/json')
  })

  it('createProjectSession sends only the title without a branch', async () => {
    globalThis.fetch = mockResponse({ ...session, status: 'starting' }, true, 201)
    await createProjectSession('p1', 'Todo app')
    const [url, init] = call()
    expect(url).toBe('/api/code/projects/p1/sessions')
    expect(init.method).toBe('POST')
    expect(JSON.parse(init.body as string)).toEqual({ title: 'Todo app' })
  })

  it('createProjectSession ignores an empty branch', async () => {
    globalThis.fetch = mockResponse({ ...session, status: 'starting' }, true, 201)
    await createProjectSession('p1', 'Todo app', { branch: '' })
    expect(JSON.parse(call()[1].body as string)).toEqual({ title: 'Todo app' })
  })

  it('createProjectSession sends the branch when given', async () => {
    globalThis.fetch = mockResponse({ ...session, status: 'starting' }, true, 201)
    await createProjectSession('p1', 'Todo app', { branch: 'astonish/todo-app-1234abcd' })
    expect(JSON.parse(call()[1].body as string)).toEqual({ title: 'Todo app', branch: 'astonish/todo-app-1234abcd' })
  })

  it('pauseCodeSession POSTs /pause', async () => {
    globalThis.fetch = mockResponse({ ...session, status: 'paused' })
    await expect(pauseCodeSession('s1')).resolves.toMatchObject({ status: 'paused' })
    expect(call()[0]).toBe('/api/code/sessions/s1/pause')
    expect(call()[1].method).toBe('POST')
  })

  it('resumeCodeSession POSTs /resume and returns the envelope', async () => {
    globalThis.fetch = mockResponse({ session, status: 'running', bootstrap: 'ran' })
    await expect(resumeCodeSession('s1')).resolves.toMatchObject({ bootstrap: 'ran', session: { id: 's1' } })
    expect(call()[0]).toBe('/api/code/sessions/s1/resume')
    expect(call()[1].method).toBe('POST')
  })

  it('deleteCodeSession sends DELETE', async () => {
    globalThis.fetch = mockResponse(null, true, 204)
    await expect(deleteCodeSession('s1')).resolves.toBeUndefined()
    expect(call()[0]).toBe('/api/code/sessions/s1')
    expect(call()[1].method).toBe('DELETE')
  })

  it('fetchCodePorts GETs /ports', async () => {
    const ports = { status: 'running', ports: [{ port: 5173, url: 'http://x', previewUrl: 'http://x/__astonish_preview?t=1' }] }
    globalThis.fetch = mockResponse(ports)
    await expect(fetchCodePorts('s1')).resolves.toEqual(ports)
    expect(call()[0]).toBe('/api/code/sessions/s1/ports')
  })

  it('surfaces the server error message', async () => {
    globalThis.fetch = mockResponse({ error: 'sandbox is disabled' }, false, 503, 'Service Unavailable')
    await expect(createCodeSession('x')).rejects.toThrow('sandbox is disabled')
  })

  it('falls back to statusText when the body is empty', async () => {
    globalThis.fetch = mockResponse(null, false, 404, 'Not Found')
    await expect(deleteCodeSession('nope')).rejects.toThrow('Not Found')
  })

  it('codeTerminalWsUrl builds a ws URL with the active team', () => {
    expect(codeTerminalWsUrl('s 1')).toBe(`ws://${window.location.host}/api/code/sessions/s%201/terminal`)
    setActiveTeam('acme')
    expect(codeTerminalWsUrl('s1')).toBe(`ws://${window.location.host}/api/code/sessions/s1/terminal?team=acme`)
  })

  it('fetchCodeBrowserStatus GETs the owner-checked Code route', async () => {
    const status = { state: 'running', view_available: true, proxy_url: '/api/browser/vnc/s1/' }
    globalThis.fetch = mockResponse(status)
    await expect(fetchCodeBrowserStatus('s 1')).resolves.toEqual(status)
    expect(call()[0]).toBe('/api/code/sessions/s%201/browser')
    expect(call()[1]?.method ?? 'GET').toBe('GET')
  })

  it('resolveCodeTerminalWsUrl defaults to the same-host URL', async () => {
    await expect(resolveCodeTerminalWsUrl('s1')).resolves.toBe(codeTerminalWsUrl('s1'))
  })

  it('resolveCodeTerminalWsUrl uses an installed resolver, and null restores the default', async () => {
    const r = vi.fn().mockResolvedValue('ws://127.0.0.1:4321/local/v1/code-terminal/t1')
    setCodeTerminalResolver(r)
    await expect(resolveCodeTerminalWsUrl('s1')).resolves.toBe('ws://127.0.0.1:4321/local/v1/code-terminal/t1')
    expect(r).toHaveBeenCalledWith('s1')
    setCodeTerminalResolver(null)
    await expect(resolveCodeTerminalWsUrl('s1')).resolves.toBe(codeTerminalWsUrl('s1'))
  })

  it('hasCodeTerminalResolver reports whether a resolver is installed', () => {
    expect(hasCodeTerminalResolver()).toBe(false)
    setCodeTerminalResolver(() => Promise.resolve('ws://x/'))
    expect(hasCodeTerminalResolver()).toBe(true)
    setCodeTerminalResolver(null)
    expect(hasCodeTerminalResolver()).toBe(false)
  })

  it('resolveCodeTerminalWsUrl rejects on a resolver failure or empty answer (no fallback)', async () => {
    setCodeTerminalResolver(() => Promise.reject(new Error('no engine')))
    await expect(resolveCodeTerminalWsUrl('s1')).rejects.toThrow('no engine')
    setCodeTerminalResolver(() => Promise.resolve(''))
    await expect(resolveCodeTerminalWsUrl('s1')).rejects.toThrow('no terminal URL')
  })
})
