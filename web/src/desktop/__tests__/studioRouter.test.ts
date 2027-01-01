import { afterEach, describe, expect, it, vi } from 'vitest'

const engineRequest = vi.fn()
const saveDownload = vi.fn()
const engineBase = { url: 'http://127.0.0.1:4321' }
vi.mock('../localEngine', () => ({
  engineRequest: (...a: unknown[]) => engineRequest(...a),
  saveDownload: (...a: unknown[]) => saveDownload(...a),
  getEngineInfo: () => Promise.resolve({ baseUrl: engineBase.url, token: 't' }),
  engineWsBase: () => Promise.resolve({ base: engineBase.url.replace(/^http/, 'ws'), token: 't' }),
}))

import {
  APPS_SIGN_IN_TEXT, CODE_SIGN_IN_TEXT, desktopBrowserUrl, desktopBrowserViewerUrl, desktopCodePreview, desktopCodeTerminalUrl, openExternalUrl, setDesktopPlatformUrl, desktopStudioFetch, desktopStudioPath, DOWNLOAD_SAVED_EVENT, installDesktopStudio, NOT_AVAILABLE,
  saveToDownloads, SCOPE_MISSING_EVENT, scopeOfEvent,
} from '../studioRouter'
import { BrowserViewerKind, resolveBrowserViewerUrl, setBrowserViewerResolver, viewerUrlFor } from '@/code/browserView'
import { codeTerminalWsUrl, resolveCodeTerminalWsUrl, setCodeTerminalResolver, type CodePort } from '@/api/code'
import { getCodePreviewResolver, setCodePreviewResolver } from '@/code/previewSource'
import { setActiveTeam } from '@/api/teamContext'
import { resolveAppSandboxUrl, setAppSandboxResolver } from '@/components/chat/appSandbox'
import { setRequestTransport, setTokenRefreshEnabled } from '@/api/teamContext'
import { setSaveFileHandler } from '@/utils/saveFile'
import { PLATFORM_EXPIRED_EVENT } from '../remotePlatform'
import { getCodeHost, resetCodeHost } from '@/code/codeHost'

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
    expect(desktopStudioPath('/api/user/channels')).toBe('/local/v1/remote/channels')
    expect(desktopStudioPath('/api/user/channels/x')).toBeNull()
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
    const seen = vi.fn((e: Event) => scopeOfEvent(e))
    window.addEventListener(SCOPE_MISSING_EVENT, seen)
    const res = await desktopStudioFetch('/api/apps/data', { method: 'POST', body: JSON.stringify({ requestId: 'r7', source: 'static:x' }) })
    window.removeEventListener(SCOPE_MISSING_EVENT, seen)
    expect(engineRequest.mock.calls[0][0]).toBe('/local/v1/remote-apps/data')
    expect(res.status).toBe(200)
    expect(await res.json()).toEqual({ requestId: 'r7', error: APPS_SIGN_IN_TEXT })
    expect(seen).toHaveBeenCalledTimes(1)
    expect(seen.mock.results[0].value).toBe('apps')
  })

  it('a platform-style insufficient_scope on an app data call answers in-band and fires the event', async () => {
    engineRequest.mockResolvedValue(json(403, { error: 'insufficient_scope', scope: 'apps' }))
    const seen = vi.fn((e: Event) => scopeOfEvent(e))
    window.addEventListener(SCOPE_MISSING_EVENT, seen)
    const res = await desktopStudioFetch('/api/apps/data', { method: 'POST', body: JSON.stringify({ requestId: 'r8', source: 'static:x' }) })
    window.removeEventListener(SCOPE_MISSING_EVENT, seen)
    expect(res.status).toBe(200)
    expect(await res.json()).toEqual({ requestId: 'r8', error: 'Sign in again to use Apps' })
    expect(seen).toHaveBeenCalledTimes(1)
    expect(seen.mock.results[0].value).toBe('apps')
  })

  it('a missing apps scope on the list stays a 403 (and fires the event)', async () => {
    engineRequest.mockResolvedValue(json(403, { code: 'missing_scope', scope: 'apps', error: 'Sign in again to use Apps' }))
    const seen = vi.fn((e: Event) => scopeOfEvent(e))
    window.addEventListener(SCOPE_MISSING_EVENT, seen)
    const res = await desktopStudioFetch('/api/apps')
    window.removeEventListener(SCOPE_MISSING_EVENT, seen)
    expect(res.status).toBe(403)
    expect((await res.json()).code).toBe('missing_scope')
    expect(seen).toHaveBeenCalledTimes(1)
    expect(seen.mock.results[0].value).toBe('apps')
  })

  it('other 403s on Apps routes fire no event', async () => {
    engineRequest.mockResolvedValue(json(403, { error: 'forbidden' }))
    const seen = vi.fn((e: Event) => scopeOfEvent(e))
    window.addEventListener(SCOPE_MISSING_EVENT, seen)
    const res = await desktopStudioFetch('/api/apps/data', { method: 'POST', body: '{}' })
    window.removeEventListener(SCOPE_MISSING_EVENT, seen)
    expect(res.status).toBe(403)
    expect(seen).not.toHaveBeenCalled()
  })

  it('maps the Bots routes to the bots gateway, keeping the query', () => {
    expect(desktopStudioPath('/api/studio/bots')).toBe('/local/v1/remote-bots/')
    expect(desktopStudioPath('/api/studio/bots/')).toBe('/local/v1/remote-bots/')
    expect(desktopStudioPath('/api/studio/bots/b1')).toBe('/local/v1/remote-bots/b1')
    expect(desktopStudioPath('/api/studio/bots/b1/files/content?path=a%2Fb.md')).toBe('/local/v1/remote-bots/b1/files/content?path=a%2Fb.md')
    expect(desktopStudioPath('/api/studio/bots/b1/routines/r1/test')).toBe('/local/v1/remote-bots/b1/routines/r1/test')
    expect(desktopStudioPath('/api/studio/botsx')).toBe('/local/v1/remote/botsx')
  })

  it('a missing bots scope stays a 403 and fires the event with scope bots', async () => {
    engineRequest.mockResolvedValue(json(403, { code: 'missing_scope', scope: 'bots', error: 'Sign in again to use Bots' }))
    const seen = vi.fn((e: Event) => scopeOfEvent(e))
    window.addEventListener(SCOPE_MISSING_EVENT, seen)
    const res = await desktopStudioFetch('/api/studio/bots/b1/pause', { method: 'POST' })
    window.removeEventListener(SCOPE_MISSING_EVENT, seen)
    expect(engineRequest.mock.calls[0][0]).toBe('/local/v1/remote-bots/b1/pause')
    expect(res.status).toBe(403)
    expect((await res.json()).code).toBe('missing_scope')
    expect(seen).toHaveBeenCalledTimes(1)
    expect(seen.mock.results[0].value).toBe('bots')
  })

  it('a platform-style insufficient_scope for bots fires the bots event; one for apps on a Bots route does not', async () => {
    const seen = vi.fn((e: Event) => scopeOfEvent(e))
    window.addEventListener(SCOPE_MISSING_EVENT, seen)
    engineRequest.mockResolvedValueOnce(json(403, { error: 'insufficient_scope', scope: 'bots' }))
    expect((await desktopStudioFetch('/api/studio/bots')).status).toBe(403)
    engineRequest.mockResolvedValueOnce(json(403, { error: 'insufficient_scope', scope: 'apps' }))
    expect((await desktopStudioFetch('/api/studio/bots')).status).toBe(403)
    window.removeEventListener(SCOPE_MISSING_EVENT, seen)
    expect(seen).toHaveBeenCalledTimes(1)
    expect(seen.mock.results[0].value).toBe('bots')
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

describe('Code Cloud routes', () => {
  afterEach(() => engineRequest.mockReset())

  it('maps /api/code to the code gateway, keeping the query', () => {
    expect(desktopStudioPath('/api/code/sessions')).toBe('/local/v1/remote-code/sessions')
    expect(desktopStudioPath('/api/code/sessions/s1/files/content?path=a%2Fb.md')).toBe('/local/v1/remote-code/sessions/s1/files/content?path=a%2Fb.md')
    expect(desktopStudioPath('/api/code/projects/p1/secrets')).toBe('/local/v1/remote-code/projects/p1/secrets')
    expect(desktopStudioPath('/api/code')).toBe('/local/v1/remote-code/')
    expect(desktopStudioPath('/api/codex')).toBeNull()
    // The session browser route stays unmapped (Computer needs P6b tickets).
    expect(desktopStudioPath('/api/sessions/s1/browser')).toBeNull()
  })

  it('a missing code scope stays a 403 and fires the event with scope code', async () => {
    engineRequest.mockResolvedValue(json(403, { code: 'missing_scope', scope: 'code', error: CODE_SIGN_IN_TEXT }))
    const seen = vi.fn((e: Event) => scopeOfEvent(e))
    window.addEventListener(SCOPE_MISSING_EVENT, seen)
    const res = await desktopStudioFetch('/api/code/sessions')
    window.removeEventListener(SCOPE_MISSING_EVENT, seen)
    expect(res.status).toBe(403)
    expect(engineRequest.mock.calls[0][0]).toBe('/local/v1/remote-code/sessions')
    expect(seen.mock.results[0].value).toBe('code')
    expect(CODE_SIGN_IN_TEXT).toBe('Sign in again to use Code Cloud')
  })

  it('browser links point at the signed-in platform', () => {
    setDesktopPlatformUrl('')
    expect(desktopBrowserUrl('/code/s/abc')).toBeUndefined()
    setDesktopPlatformUrl('https://p.example/')
    expect(desktopBrowserUrl('/code/s/abc')).toBe('https://p.example/#/code/s/abc')
    expect(desktopBrowserUrl('code')).toBe('https://p.example/#/code')
    setDesktopPlatformUrl(null)
    expect(desktopBrowserUrl('/code')).toBeUndefined()
    setDesktopPlatformUrl('http://127.0.0.1:9393')
    expect(desktopBrowserUrl('/code')).toBe('http://127.0.0.1:9393/#/code')
  })

  it.each([
    'javascript:alert(1)',
    'JavaScript:alert(1)//',
    'data:text/html,<script>alert(1)</script>',
    'file:///etc/passwd',
    'not a url',
  ])('browser links are dropped for a non-http(s) platform URL: %s', url => {
    setDesktopPlatformUrl('https://p.example')
    setDesktopPlatformUrl(url)
    expect(desktopBrowserUrl('/code/s/abc')).toBeUndefined()
  })
})

describe('installDesktopStudio', () => {
  afterEach(() => {
    engineBase.url = 'http://127.0.0.1:4321'
    setAppSandboxResolver(null)
    setRequestTransport(null)
    setTokenRefreshEnabled(true)
    setSaveFileHandler(null)
    setBrowserViewerResolver(null)
    setActiveTeam(null)
    setDesktopPlatformUrl('')
    resetCodeHost()
    setCodeTerminalResolver(null)
    setCodePreviewResolver(null)
    engineRequest.mockReset()
  })

  it('turns the Code Cloud panes on through the engine; credentials stay browser-only', () => {
    installDesktopStudio()
    const h = getCodeHost()
    expect([h.terminal, h.preview, h.computer, h.credentials]).toEqual([true, true, true, false])
    expect(typeof h.openExternal).toBe('function')
    expect(getCodePreviewResolver()).toBe(desktopCodePreview)
    expect(h.browserUrl('/code/s/abc')).toBeUndefined()
    setDesktopPlatformUrl('https://p.example')
    expect(h.browserUrl('/code/s/abc')).toBe('https://p.example/#/code/s/abc')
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

  it('points the Computer view at a ticketed engine URL', async () => {
    expect(await resolveBrowserViewerUrl('/api/browser/vnc/s1/')).toBe(viewerUrlFor('/api/browser/vnc/s1/'))
    engineRequest.mockResolvedValue(json(200, { path: '/local/v1/vnc/tkt123/' }))
    setActiveTeam('design')
    installDesktopStudio()
    const url = await resolveBrowserViewerUrl('/api/browser/vnc/s1/')
    expect(url).toBe('http://127.0.0.1:4321/local/v1/vnc/tkt123/?path=local%2Fv1%2Fvnc%2Ftkt123%2Fwebsockify#resize=scale')
    const [path, init] = engineRequest.mock.calls[0]
    expect(path).toBe('/local/v1/vnc-tickets')
    expect(init.method).toBe('POST')
    expect(JSON.parse(init.body)).toEqual({ sessionId: 's1', scope: 'bots' })
    expect(new Headers(init.headers).get('X-Astonish-Team')).toBe('design')
  })

  it('the ticket resolver fails on a bad proxy_url without a request', async () => {
    await expect(desktopBrowserViewerUrl('/api/sessions/s1/browser')).rejects.toThrow()
    await expect(desktopBrowserViewerUrl('/api/browser/vnc/s1/x')).rejects.toThrow()
    expect(engineRequest).not.toHaveBeenCalled()
  })

  it('a ticket refused for a missing bots scope fires the event and fails', async () => {
    engineRequest.mockResolvedValue(json(403, { code: 'missing_scope', scope: 'bots' }))
    const seen = vi.fn((e: Event) => scopeOfEvent(e))
    window.addEventListener(SCOPE_MISSING_EVENT, seen)
    await expect(desktopBrowserViewerUrl('/api/browser/vnc/s1/')).rejects.toThrow('Sign in again to use Bots')
    window.removeEventListener(SCOPE_MISSING_EVENT, seen)
    expect(seen.mock.results[0].value).toBe('bots')
  })

  it('a Code Cloud computer asks for a code-scoped ticket and maps a missing code scope', async () => {
    engineRequest.mockResolvedValueOnce(json(200, { path: '/local/v1/vnc/tkt9/' }))
    await desktopBrowserViewerUrl('/api/browser/vnc/s1/', BrowserViewerKind.Code)
    expect(JSON.parse(engineRequest.mock.calls[0][1].body)).toEqual({ sessionId: 's1', scope: 'code' })
    engineRequest.mockResolvedValueOnce(json(200, { path: '/local/v1/vnc/tkt9/' }))
    await desktopBrowserViewerUrl('/api/browser/vnc/s1/')
    expect(JSON.parse(engineRequest.mock.calls[1][1].body)).toEqual({ sessionId: 's1', scope: 'bots' })
    engineRequest.mockResolvedValueOnce(json(403, { code: 'missing_scope', scope: 'code' }))
    const seen = vi.fn((e: Event) => scopeOfEvent(e))
    window.addEventListener(SCOPE_MISSING_EVENT, seen)
    await expect(desktopBrowserViewerUrl('/api/browser/vnc/s1/', BrowserViewerKind.Code)).rejects.toThrow(CODE_SIGN_IN_TEXT)
    window.removeEventListener(SCOPE_MISSING_EVENT, seen)
    expect(seen.mock.results[0].value).toBe('code')
  })
})

describe('Code Cloud terminal, preview and links', () => {
  const port: CodePort = { port: 5173, url: 'https://x/', previewUrl: 'https://p/__astonish_preview?t=1' } as CodePort
  afterEach(() => {
    setCodeTerminalResolver(null)
    setCodePreviewResolver(null)
    setActiveTeam(null)
    resetCodeHost()
    engineRequest.mockReset()
    vi.restoreAllMocks()
  })

  it('the terminal resolver returns the ticketed engine WebSocket URL', async () => {
    expect(await resolveCodeTerminalWsUrl('s1')).toBe(codeTerminalWsUrl('s1'))
    engineRequest.mockResolvedValue(json(200, { path: '/local/v1/code-terminal/abc' }))
    setActiveTeam('design')
    installDesktopStudio()
    expect(await resolveCodeTerminalWsUrl('s1')).toBe('ws://127.0.0.1:4321/local/v1/code-terminal/abc')
    const [path, init] = engineRequest.mock.calls[0]
    expect(path).toBe('/local/v1/code-terminal-tickets')
    expect(JSON.parse(init.body)).toEqual({ sessionId: 's1' })
    expect(new Headers(init.headers).get('X-Astonish-Team')).toBe('design')
  })

  it('the terminal resolver refuses an unexpected path, a missing scope and an expired sign-in', async () => {
    engineRequest.mockResolvedValueOnce(json(200, { path: '/local/v1/vnc/abc/' }))
    await expect(desktopCodeTerminalUrl('s1')).rejects.toThrow('unexpected path')
    engineRequest.mockResolvedValueOnce(json(403, { code: 'missing_scope', scope: 'code' }))
    const seen = vi.fn((e: Event) => scopeOfEvent(e))
    window.addEventListener(SCOPE_MISSING_EVENT, seen)
    await expect(desktopCodeTerminalUrl('s1')).rejects.toThrow(CODE_SIGN_IN_TEXT)
    window.removeEventListener(SCOPE_MISSING_EVENT, seen)
    expect(seen.mock.results[0].value).toBe('code')
    engineRequest.mockResolvedValueOnce(json(401, { code: 'platform_expired' }))
    const expired = vi.fn()
    window.addEventListener(PLATFORM_EXPIRED_EVENT, expired)
    await expect(desktopCodeTerminalUrl('s1')).rejects.toThrow()
    window.removeEventListener(PLATFORM_EXPIRED_EVENT, expired)
    expect(expired).toHaveBeenCalledTimes(1)
  })

  it('the preview resolver returns the loopback entry URL and refuses anything else', async () => {
    const entry = `http://127.0.0.1:50123/__astonish/enter?k=${'ab12'.repeat(16)}`
    engineRequest.mockResolvedValueOnce(json(200, { url: entry, origin: 'http://127.0.0.1:50123', port: 50123 }))
    expect(await desktopCodePreview('s1', port)).toEqual({ src: entry, external: entry })
    const [path, init] = engineRequest.mock.calls[0]
    expect(path).toBe('/local/v1/code-previews')
    expect(JSON.parse(init.body)).toEqual({ sessionId: 's1', port: 5173 })
    // A bare loopback origin (the old shape) is no longer an entry URL.
    engineRequest.mockResolvedValueOnce(json(200, { url: 'http://127.0.0.1:50123/', port: 50123 }))
    await expect(desktopCodePreview('s1', port)).rejects.toThrow('unexpected address')
    engineRequest.mockResolvedValueOnce(json(200, { url: `http://evil.example:50123/__astonish/enter?k=${'ab12'.repeat(16)}` }))
    await expect(desktopCodePreview('s1', port)).rejects.toThrow('unexpected address')
    engineRequest.mockResolvedValueOnce(json(200, { url: 'https://evil.example/' }))
    await expect(desktopCodePreview('s1', port)).rejects.toThrow('unexpected address')
    engineRequest.mockResolvedValueOnce(json(200, { url: `http://127.0.0.1:50123/__astonish/enter?k=${'AB12'.repeat(16)}` }))
    await expect(desktopCodePreview('s1', port)).rejects.toThrow('unexpected address')
    engineRequest.mockResolvedValueOnce(json(403, { code: 'missing_scope', scope: 'code' }))
    await expect(desktopCodePreview('s1', port)).rejects.toThrow(CODE_SIGN_IN_TEXT)
    engineRequest.mockResolvedValueOnce(json(404, { error: 'that app is not running' }))
    await expect(desktopCodePreview('s1', port)).rejects.toThrow('that app is not running')
  })

  it('openExternalUrl asks the engine and opens nothing when the engine refuses', async () => {
    const open = vi.spyOn(window, 'open').mockImplementation(() => null)
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {})
    setDesktopPlatformUrl('https://p.example')
    engineRequest.mockResolvedValueOnce(json(200, { opened: 'open' }))
    await openExternalUrl('https://p.example/#/code')
    expect(engineRequest.mock.calls[0][0]).toBe('/local/v1/open-url')
    expect(JSON.parse(engineRequest.mock.calls[0][1].body)).toEqual({ url: 'https://p.example/#/code' })
    expect(open).not.toHaveBeenCalled()
    // A refusal is final, even for a URL the client-side rule would allow.
    engineRequest.mockResolvedValueOnce(json(400, { error: 'no' }))
    await openExternalUrl('https://p.example/#/code')
    engineRequest.mockResolvedValueOnce(json(403, { error: 'no' }))
    await openExternalUrl('https://evil.example/')
    expect(open).not.toHaveBeenCalled()
    expect(warn).toHaveBeenCalled()
    setDesktopPlatformUrl('')
  })

  it('openExternalUrl falls back to a window on a network failure only for an allowed URL', async () => {
    const open = vi.spyOn(window, 'open').mockImplementation(() => null)
    vi.spyOn(console, 'warn').mockImplementation(() => {})
    setDesktopPlatformUrl('https://p.example/')
    engineRequest.mockRejectedValue(new Error('down'))
    await openExternalUrl('https://p.example/#/code')
    expect(open).toHaveBeenLastCalledWith('https://p.example/#/code', '_blank', 'noopener')
    await openExternalUrl('http://127.0.0.1:5173/')
    await openExternalUrl('http://localhost:3000/x')
    await openExternalUrl('http://[::1]:8080/')
    expect(open).toHaveBeenCalledTimes(4)
    for (const foreign of [
      'https://evil.example/',
      'http://p.example/', // another scheme
      'https://p.example:8443/', // another port
      'https://user:pw@p.example/', // credentials
      'https://user@127.0.0.1/',
      'javascript:alert(1)',
      'file:///etc/passwd',
      'not a url',
    ]) {
      await openExternalUrl(foreign)
    }
    expect(open).toHaveBeenCalledTimes(4)
    // Signed out: only loopback stays allowed.
    setDesktopPlatformUrl('')
    await openExternalUrl('https://p.example/')
    expect(open).toHaveBeenCalledTimes(4)
    await openExternalUrl('http://127.0.0.1:5173/')
    expect(open).toHaveBeenCalledTimes(5)
  })
})
