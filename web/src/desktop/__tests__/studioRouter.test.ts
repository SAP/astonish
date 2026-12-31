import { afterEach, describe, expect, it, vi } from 'vitest'

const engineRequest = vi.fn()
const saveDownload = vi.fn()
const engineBase = { url: 'http://127.0.0.1:4321' }
vi.mock('../localEngine', () => ({
  engineRequest: (...a: unknown[]) => engineRequest(...a),
  saveDownload: (...a: unknown[]) => saveDownload(...a),
  getEngineInfo: () => Promise.resolve({ baseUrl: engineBase.url, token: 't' }),
}))

import {
  APPS_SCOPE_MISSING_EVENT, APPS_SIGN_IN_TEXT, desktopStudioFetch, desktopStudioPath, DOWNLOAD_SAVED_EVENT, installDesktopStudio, NOT_AVAILABLE,
  saveToDownloads,
} from '../studioRouter'
import { resolveAppSandboxUrl, setAppSandboxResolver } from '@/components/chat/appSandbox'
import { setRequestTransport, setTokenRefreshEnabled } from '@/api/teamContext'
import { setSaveFileHandler } from '@/utils/saveFile'
import { PLATFORM_EXPIRED_EVENT } from '../remotePlatform'

function json(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
}

describe('studioRouter', () => {
  afterEach(() => {
    engineRequest.mockReset()
    saveDownload.mockReset()
  })

  it('maps Studio paths and the aliases, keeping the query', () => {
    expect(desktopStudioPath('/api/studio/sessions/s1?app=astonish')).toBe('/local/v1/remote/sessions/s1?app=astonish')
    expect(desktopStudioPath('/api/studio/artifacts/pdf?path=%2Ftmp%2Fa.md&session=s')).toBe('/local/v1/remote/artifacts/pdf?path=%2Ftmp%2Fa.md&session=s')
    expect(desktopStudioPath('/api/settings/providers/effective')).toBe('/local/v1/remote/providers/effective')
    expect(desktopStudioPath('/api/providers/openai/models-metadata')).toBe('/local/v1/remote/providers/openai/models-metadata')
    expect(desktopStudioPath('/api/teams')).toBe('/local/v1/remote/teams')
    expect(desktopStudioPath('/api/memories/session/s1')).toBeNull()
    expect(desktopStudioPath('/api/studio/')).toBeNull()
  })

  it('answers other paths with a local 404 and no request', async () => {
    const res = await desktopStudioFetch('/api/memories/session/s1', { method: 'POST' })
    expect(res.status).toBe(404)
    expect((await res.json()).error).toBe(NOT_AVAILABLE)
    expect(engineRequest).not.toHaveBeenCalled()
  })

  it('sends through the engine, dropping Cookie and Authorization but keeping the team', async () => {
    engineRequest.mockResolvedValue(json(200, []))
    const res = await desktopStudioFetch('/api/studio/sessions', {
      headers: { Cookie: 'a=b', Authorization: 'Bearer web', 'X-Astonish-Team': 'research', 'X-Requested-With': 'XMLHttpRequest' },
    })
    expect(res.status).toBe(200)
    const [path, init] = engineRequest.mock.calls[0]
    expect(path).toBe('/local/v1/remote/sessions')
    const h = new Headers(init.headers)
    expect(h.has('Cookie')).toBe(false)
    expect(h.has('Authorization')).toBe(false)
    expect(h.get('X-Astonish-Team')).toBe('research')
  })

  it('fires the expired event on platform_expired and still returns the answer', async () => {
    engineRequest.mockResolvedValue(json(401, { code: 'platform_expired', error: 'expired' }))
    const seen = vi.fn()
    window.addEventListener(PLATFORM_EXPIRED_EVENT, seen)
    const res = await desktopStudioFetch('/api/studio/sessions')
    window.removeEventListener(PLATFORM_EXPIRED_EVENT, seen)
    expect(res.status).toBe(401)
    expect(seen).toHaveBeenCalledTimes(1)
  })

  it('does not fire the expired event on other 401s', async () => {
    engineRequest.mockResolvedValue(json(401, { error: 'nope' }))
    const seen = vi.fn()
    window.addEventListener(PLATFORM_EXPIRED_EVENT, seen)
    await desktopStudioFetch('/api/studio/sessions')
    window.removeEventListener(PLATFORM_EXPIRED_EVENT, seen)
    expect(seen).not.toHaveBeenCalled()
  })

  it('maps the Apps routes to the apps gateway, keeping the query', () => {
    expect(desktopStudioPath('/api/apps')).toBe('/local/v1/remote-apps/')
    expect(desktopStudioPath('/api/apps/')).toBe('/local/v1/remote-apps/')
    expect(desktopStudioPath('/api/apps/my-app')).toBe('/local/v1/remote-apps/my-app')
    expect(desktopStudioPath('/api/apps/my-app/model')).toBe('/local/v1/remote-apps/my-app/model')
    expect(desktopStudioPath('/api/apps/my-app?scope=team')).toBe('/local/v1/remote-apps/my-app?scope=team')
    expect(desktopStudioPath('/api/apps/state/query')).toBe('/local/v1/remote-apps/state/query')
    expect(desktopStudioPath('/api/appsx')).toBeNull()
  })

  it('keeps org-level Apps routes local (404, no request)', async () => {
    for (const p of ['/api/apps/org', '/api/apps/org/x', '/api/apps/promote']) {
      expect(desktopStudioPath(p)).toBeNull()
      const res = await desktopStudioFetch(p, { method: 'POST' })
      expect(res.status).toBe(404)
    }
    expect(engineRequest).not.toHaveBeenCalled()
  })

  it('a missing apps scope on an app data call answers in-band and fires the event', async () => {
    engineRequest.mockResolvedValue(json(403, { code: 'missing_scope', scope: 'apps', error: 'Sign in again to use Apps' }))
    const seen = vi.fn()
    window.addEventListener(APPS_SCOPE_MISSING_EVENT, seen)
    const res = await desktopStudioFetch('/api/apps/data', { method: 'POST', body: JSON.stringify({ requestId: 'r7', source: 'static:x' }) })
    window.removeEventListener(APPS_SCOPE_MISSING_EVENT, seen)
    expect(engineRequest.mock.calls[0][0]).toBe('/local/v1/remote-apps/data')
    expect(res.status).toBe(200)
    expect(await res.json()).toEqual({ requestId: 'r7', error: APPS_SIGN_IN_TEXT })
    expect(seen).toHaveBeenCalledTimes(1)
  })

  it('a platform-style insufficient_scope on an app data call answers in-band and fires the event', async () => {
    engineRequest.mockResolvedValue(json(403, { error: 'insufficient_scope', scope: 'apps' }))
    const seen = vi.fn()
    window.addEventListener(APPS_SCOPE_MISSING_EVENT, seen)
    const res = await desktopStudioFetch('/api/apps/data', { method: 'POST', body: JSON.stringify({ requestId: 'r8', source: 'static:x' }) })
    window.removeEventListener(APPS_SCOPE_MISSING_EVENT, seen)
    expect(res.status).toBe(200)
    expect(await res.json()).toEqual({ requestId: 'r8', error: 'Sign in again to use Apps' })
    expect(seen).toHaveBeenCalledTimes(1)
  })

  it('a missing apps scope on the list stays a 403 (and fires the event)', async () => {
    engineRequest.mockResolvedValue(json(403, { code: 'missing_scope', scope: 'apps', error: 'Sign in again to use Apps' }))
    const seen = vi.fn()
    window.addEventListener(APPS_SCOPE_MISSING_EVENT, seen)
    const res = await desktopStudioFetch('/api/apps')
    window.removeEventListener(APPS_SCOPE_MISSING_EVENT, seen)
    expect(res.status).toBe(403)
    expect((await res.json()).code).toBe('missing_scope')
    expect(seen).toHaveBeenCalledTimes(1)
  })

  it('other 403s on Apps routes fire no event', async () => {
    engineRequest.mockResolvedValue(json(403, { error: 'forbidden' }))
    const seen = vi.fn()
    window.addEventListener(APPS_SCOPE_MISSING_EVENT, seen)
    const res = await desktopStudioFetch('/api/apps/data', { method: 'POST', body: '{}' })
    window.removeEventListener(APPS_SCOPE_MISSING_EVENT, seen)
    expect(res.status).toBe(403)
    expect(seen).not.toHaveBeenCalled()
  })

  it('announces a saved download', async () => {
    saveDownload.mockResolvedValue({ path: '/Users/me/Downloads/r.pdf', name: 'r.pdf' })
    const seen = vi.fn()
    const onSaved = (e: Event) => seen((e as CustomEvent).detail)
    window.addEventListener(DOWNLOAD_SAVED_EVENT, onSaved)
    const blob = new Blob(['x'])
    await saveToDownloads(blob, 'r.pdf')
    window.removeEventListener(DOWNLOAD_SAVED_EVENT, onSaved)
    expect(saveDownload).toHaveBeenCalledWith(blob, 'r.pdf')
    expect(seen).toHaveBeenCalledWith('/Users/me/Downloads/r.pdf')
  })
})

describe('installDesktopStudio', () => {
  afterEach(() => {
    engineBase.url = 'http://127.0.0.1:4321'
    setAppSandboxResolver(null)
    setRequestTransport(null)
    setTokenRefreshEnabled(true)
    setSaveFileHandler(null)
  })

  it('points app previews at the current engine sandbox document, following a restart', async () => {
    expect(await resolveAppSandboxUrl()).toBe('/api/app-preview/sandbox-full')
    engineBase.url = 'http://127.0.0.1:4321'
    installDesktopStudio()
    expect(await resolveAppSandboxUrl()).toBe('http://127.0.0.1:4321/local/v1/app-preview/sandbox-full')
    // The engine restarts on a new port: the next preview follows it.
    engineBase.url = 'http://127.0.0.1:5555'
    expect(await resolveAppSandboxUrl()).toBe('http://127.0.0.1:5555/local/v1/app-preview/sandbox-full')
  })
})
