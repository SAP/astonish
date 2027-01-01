import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const invokeMock = vi.fn()
vi.mock('@tauri-apps/api/core', () => ({ invoke: (...args: unknown[]) => invokeMock(...args) }))
vi.mock('@tauri-apps/plugin-dialog', () => ({ open: vi.fn() }))

import { resetEngineInfo } from '../localEngine'
import {
  appsAccess, AppsAccess, BOTS_SCOPE, cancelConnect, CODE_SCOPE, ConnectError, ConnectErrorCode, connectErrorText, disconnectPlatform, fetchCliLogin, fetchPlatform, hostOf, lacksToolScope,
  pollConnect, reopenConnect, scopeAccess, ScopeAccess, startConnect,
} from '../localPlatform'

const BASE = 'http://127.0.0.1:4321/local/v1/platform'

function json(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
}

describe('localPlatform', () => {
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

  it('reads the platform and the CLI login', async () => {
    fetchMock.mockResolvedValueOnce(json(200, { state: 'connected', email: 'a@b' }))
    expect((await fetchPlatform()).email).toBe('a@b')
    expect(last()).toMatchObject({ url: BASE, method: 'GET' })

    fetchMock.mockResolvedValueOnce(json(200, { url: 'https://p.example', email: 'me@x' }))
    expect(await fetchCliLogin()).toEqual({ url: 'https://p.example', email: 'me@x' })
    expect(last().url).toBe(`${BASE}/cli-login`)

    fetchMock.mockResolvedValueOnce(json(200, {}))
    expect(await fetchCliLogin()).toBeNull()
    fetchMock.mockResolvedValueOnce(json(200, { url: '', email: '' }))
    expect(await fetchCliLogin()).toBeNull()
  })

  it('starts, polls, cancels and disconnects', async () => {
    fetchMock.mockResolvedValueOnce(json(201, { flowId: 'f1', authorizeUrl: 'https://p/oauth/authorize', opened: true }))
    expect((await startConnect('https://p')).flowId).toBe('f1')
    expect(last()).toMatchObject({ url: `${BASE}/connect`, method: 'POST', body: { url: 'https://p' } })

    fetchMock.mockResolvedValueOnce(json(200, { status: 'pending' }))
    expect((await pollConnect('f1')).status).toBe('pending')
    expect(last()).toMatchObject({ url: `${BASE}/connect/f1`, method: 'GET' })

    fetchMock.mockResolvedValueOnce(json(200, { opened: false }))
    expect(await reopenConnect('f 1')).toEqual({ opened: false })
    expect(last()).toMatchObject({ url: `${BASE}/connect/f%201/open`, method: 'POST' })

    fetchMock.mockResolvedValueOnce(new Response(null, { status: 204 }))
    await cancelConnect('f1')
    expect(last()).toMatchObject({ url: `${BASE}/connect/f1`, method: 'DELETE' })

    fetchMock.mockResolvedValueOnce(json(200, { state: 'disconnected' }))
    expect((await disconnectPlatform()).state).toBe('disconnected')
    expect(last()).toMatchObject({ url: `${BASE}/disconnect`, method: 'POST' })
  })

  it('maps a coded engine error to a ConnectError and rethrows others', async () => {
    fetchMock.mockResolvedValueOnce(json(502, { error: 'dial tcp: refused', code: 'unreachable' }))
    const err = await startConnect('https://p').catch(e => e)
    expect(err).toBeInstanceOf(ConnectError)
    expect(err).toMatchObject({ code: 'unreachable', message: 'dial tcp: refused' })

    fetchMock.mockResolvedValueOnce(json(500, { error: 'boom' }))
    const other = await startConnect('https://p').catch(e => e)
    expect(other).not.toBeInstanceOf(ConnectError)
    expect(other.message).toBe('boom')

    fetchMock.mockRejectedValueOnce(new TypeError('Failed to fetch'))
    await expect(startConnect('https://p')).rejects.toBeInstanceOf(TypeError)
  })

  it('hostOf returns the host or the raw string', () => {
    expect(hostOf('https://astonish.example.com:8443/x')).toBe('astonish.example.com:8443')
    expect(hostOf('not a url')).toBe('not a url')
  })

  it('has text for every code', () => {
    const h = 'p.example'
    expect(connectErrorText(ConnectErrorCode.Unreachable, h)).toBe('Could not reach p.example.')
    expect(connectErrorText(ConnectErrorCode.NotAstonish, h)).toBe('p.example is not an Astonish platform.')
    expect(connectErrorText(ConnectErrorCode.TooOld, h)).toBe(
      'p.example runs an older Astonish version that the desktop app cannot use. Ask your administrator to update it.')
    expect(connectErrorText(ConnectErrorCode.Denied, h)).toBe('Sign-in was cancelled or denied in the browser.')
    expect(connectErrorText(ConnectErrorCode.Timeout, h)).toBe('Sign-in took too long. Try again.')
    expect(connectErrorText(ConnectErrorCode.InvalidUrl, h)).toBe('Enter an https:// address (http:// only for this computer).')
    expect(connectErrorText(ConnectErrorCode.Failed, h, 'token exchange failed')).toBe('token exchange failed')
    expect(connectErrorText(ConnectErrorCode.Failed, h)).toBe('Sign-in failed.')
  })

  it('lacksToolScope: only a known scope list without chat:tools or tool:execute lacks tools', () => {
    expect(lacksToolScope(null)).toBe(false)
    expect(lacksToolScope({ state: 'connected' })).toBe(false)
    expect(lacksToolScope({ state: 'connected', scopes: [] })).toBe(false)
    expect(lacksToolScope({ state: 'connected', scopes: ['openid', 'chat'] })).toBe(true)
    expect(lacksToolScope({ state: 'connected', scopes: ['chat', 'tool:execute'] })).toBe(false)
    expect(lacksToolScope({ state: 'connected', scopes: ['chat', 'chat:tools'] })).toBe(false)
  })
})

describe('appsAccess', () => {
  it('unknown or empty scopes count as available (older engines)', () => {
    expect(appsAccess(null)).toBe(AppsAccess.Available)
    expect(appsAccess({ state: 'connected' })).toBe(AppsAccess.Available)
    expect(appsAccess({ state: 'connected', scopes: [] })).toBe(AppsAccess.Available)
  })
  it('a sign-in with apps is available', () => {
    expect(appsAccess({ state: 'connected', scopes: ['chat', 'apps'] })).toBe(AppsAccess.Available)
  })
  it('a sign-in without apps on a platform that offers it needs a new sign-in', () => {
    expect(appsAccess({ state: 'connected', scopes: ['chat'], offeredScopes: ['chat', 'chat:tools', 'apps'] })).toBe(AppsAccess.SignInAgain)
    expect(appsAccess({ state: 'connected', scopes: ['chat'] })).toBe(AppsAccess.SignInAgain)
    expect(appsAccess({ state: 'connected', scopes: ['chat'], offeredScopes: [] })).toBe(AppsAccess.SignInAgain)
  })
  it('a platform that does not offer apps', () => {
    expect(appsAccess({ state: 'connected', scopes: ['chat'], offeredScopes: ['chat', 'chat:tools'] })).toBe(AppsAccess.NotOffered)
  })
})

describe('scopeAccess (bots)', () => {
  it('unknown or empty scopes count as available (older engines)', () => {
    expect(scopeAccess(null, BOTS_SCOPE)).toBe(ScopeAccess.Available)
    expect(scopeAccess({ state: 'connected' }, BOTS_SCOPE)).toBe(ScopeAccess.Available)
    expect(scopeAccess({ state: 'connected', scopes: [] }, BOTS_SCOPE)).toBe(ScopeAccess.Available)
  })
  it('a sign-in with bots is available', () => {
    expect(scopeAccess({ state: 'connected', scopes: ['chat', 'bots'] }, BOTS_SCOPE)).toBe(ScopeAccess.Available)
  })
  it('a sign-in with apps only needs a new sign-in for bots', () => {
    expect(scopeAccess({ state: 'connected', scopes: ['chat', 'apps'], offeredScopes: ['chat', 'apps', 'bots'] }, BOTS_SCOPE)).toBe(ScopeAccess.SignInAgain)
    expect(scopeAccess({ state: 'connected', scopes: ['chat'] }, BOTS_SCOPE)).toBe(ScopeAccess.SignInAgain)
    expect(scopeAccess({ state: 'connected', scopes: ['chat'], offeredScopes: [] }, BOTS_SCOPE)).toBe(ScopeAccess.SignInAgain)
  })
  it('a platform that does not offer bots', () => {
    expect(scopeAccess({ state: 'connected', scopes: ['chat', 'apps'], offeredScopes: ['chat', 'apps'] }, BOTS_SCOPE)).toBe(ScopeAccess.NotOffered)
  })
  it('the apps aliases are the generic access', () => {
    expect(AppsAccess).toBe(ScopeAccess)
  })
})

describe('scopeAccess (code)', () => {
  it('the code scope is "code"', () => {
    expect(CODE_SCOPE).toBe('code')
  })
  it('a sign-in with code is available; unknown scopes too', () => {
    expect(scopeAccess({ state: 'connected', scopes: ['chat', 'code'] }, CODE_SCOPE)).toBe(ScopeAccess.Available)
    expect(scopeAccess({ state: 'connected' }, CODE_SCOPE)).toBe(ScopeAccess.Available)
  })
  it('a sign-in without code needs a new sign-in when the platform offers it', () => {
    expect(scopeAccess({ state: 'connected', scopes: ['chat', 'bots'], offeredScopes: ['chat', 'bots', 'code'] }, CODE_SCOPE)).toBe(ScopeAccess.SignInAgain)
  })
  it('a platform that does not offer code', () => {
    expect(scopeAccess({ state: 'connected', scopes: ['chat', 'bots'], offeredScopes: ['chat', 'bots'] }, CODE_SCOPE)).toBe(ScopeAccess.NotOffered)
  })
})
