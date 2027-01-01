// Studio chat inside the desktop app (Desktop P5b). The shared StudioChat
// component calls the Studio API through teamFetch; this module plugs a
// transport into teamFetch that sends those calls through the local engine's
// gateway (/local/v1/remote/*), so the webview never holds a platform token.
// It also plugs the file-save seam into the engine's Downloads route. Apps
// (/api/apps/*), Bots (/api/studio/bots/*) and Code Cloud (/api/code/*) have
// their own scoped gateways.
import { getActiveTeam, setRequestTransport, setTokenRefreshEnabled } from '@/api/teamContext'
import { setSaveFileHandler } from '@/utils/saveFile'
import { setAppSandboxResolver } from '@/components/chat/appSandbox'
import { BrowserViewerKind, setBrowserViewerResolver, type BrowserViewerKindId } from '@/code/browserView'
import { setCodeTerminalResolver, type CodePort } from '@/api/code'
import { setCodePreviewResolver, type PreviewSource } from '@/code/previewSource'
import { setCodeHost } from '@/code/codeHost'
import { engineRequest, engineWsBase, getEngineInfo, saveDownload } from './localEngine'
import { PLATFORM_EXPIRED_EVENT, RemoteErrorCode } from './remotePlatform'
import { APPS_SCOPE, BOTS_SCOPE, CODE_SCOPE } from './localPlatform'

/** Window event with the saved path (detail) after a download was saved. */
export const DOWNLOAD_SAVED_EVENT = 'desktop:download-saved'

const REMOTE = '/local/v1/remote/'
const STUDIO = '/api/studio/'

/**
 * Window event when a call was refused because the sign-in lacks a scope
 * (a CustomEvent; detail.scope is the missing scope, e.g. apps or bots).
 */
export const SCOPE_MISSING_EVENT = 'desktop:scope-missing'
export interface ScopeMissingDetail { scope: string }
/** The engine's error code for a sign-in without a needed scope. */
export const MISSING_SCOPE_CODE = 'missing_scope'
/** What an app preview's data/state/AI call answers without the apps scope. */
export const APPS_SIGN_IN_TEXT = 'Sign in again to use Apps'
/** What a Bots call answers in-band without the bots scope (none do today). */
export const BOTS_SIGN_IN_TEXT = 'Sign in again to use Bots'
/** What Code Cloud shows without the code scope. */
export const CODE_SIGN_IN_TEXT = 'Sign in again to use Code Cloud'

/** A web API family that the engine serves through its own scoped gateway. */
interface RemoteFamily {
  /** The web prefix (matches itself and anything under it). */
  web: string
  /** The engine gateway prefix. */
  remote: string
  /** The OAuth scope the family needs. */
  scope: string
  /** First path segments that stay on the web (answer a local 404). */
  localOnly: ReadonlySet<string>
  /** Paths (relative to web) whose POST answers report errors in-band (200 + error). */
  inBand: ReadonlySet<string>
  /** The in-band error text for a missing scope. */
  missingText: string
}

/** Checked before the generic /api/studio/ mapping (Bots live under it). */
const REMOTE_FAMILIES: readonly RemoteFamily[] = [
  {
    web: '/api/apps', remote: '/local/v1/remote-apps/', scope: APPS_SCOPE,
    localOnly: new Set(['org', 'promote']),
    inBand: new Set(['data', 'action', 'ai', 'state/query', 'state/exec']),
    missingText: APPS_SIGN_IN_TEXT,
  },
  {
    web: '/api/studio/bots', remote: '/local/v1/remote-bots/', scope: BOTS_SCOPE,
    localOnly: new Set(), inBand: new Set(), missingText: BOTS_SIGN_IN_TEXT,
  },
  {
    web: '/api/code', remote: '/local/v1/remote-code/', scope: CODE_SCOPE,
    localOnly: new Set(), inBand: new Set(), missingText: CODE_SIGN_IN_TEXT,
  },
]

function familyOf(path: string): RemoteFamily | undefined {
  return REMOTE_FAMILIES.find(f => path === f.web || path.startsWith(f.web + '/'))
}

function familyRest(f: RemoteFamily, path: string): string {
  return path.slice(f.web.length).replace(/^\//, '')
}

/**
 * The web paths outside /api/studio that the desktop maps to their
 * /api/studio aliases on the platform. Every other non-Studio path answers a
 * local 404.
 */
export const DESKTOP_STUDIO_ROUTES: ReadonlyArray<{ web: RegExp; remote: (m: RegExpMatchArray) => string }> = [
  { web: /^\/api\/settings\/providers\/effective$/, remote: () => 'providers/effective' },
  { web: /^\/api\/providers\/([^/]+)\/models-metadata$/, remote: m => `providers/${m[1]}/models-metadata` },
  { web: /^\/api\/teams$/, remote: () => 'teams' },
  { web: /^\/api\/user\/channels$/, remote: () => 'channels' },
]

export const NOT_AVAILABLE = 'not available in the desktop app'

function requestUrl(input: Parameters<typeof fetch>[0]): string {
  if (typeof input === 'string') return input
  if (input instanceof URL) return input.href
  return input.url
}

/** The engine path for a Studio web path, or null when it is not reachable. */
export function desktopStudioPath(url: string): string | null {
  const u = new URL(url, 'http://desktop.invalid')
  const path = u.pathname
  const family = familyOf(path)
  if (family) {
    const rest = familyRest(family, path)
    if (family.localOnly.has(rest.split('/')[0])) return null
    return family.remote + rest + u.search
  }
  if (path.startsWith(STUDIO) && path.length > STUDIO.length) {
    return REMOTE + path.slice(STUDIO.length) + u.search
  }
  for (const r of DESKTOP_STUDIO_ROUTES) {
    const m = path.match(r.web)
    if (m) return REMOTE + r.remote(m) + u.search
  }
  return null
}

async function isExpired(res: Response): Promise<boolean> {
  if (res.status !== 401) return false
  try {
    const body = await res.clone().json()
    return body?.code === RemoteErrorCode.Expired
  } catch {
    return false
  }
}

async function isMissingScope(res: Response, scope: string): Promise<boolean> {
  if (res.status !== 403) return false
  try {
    const body = await res.clone().json()
    if (body?.code === MISSING_SCOPE_CODE) return true
    // The platform's own answer, relayed by an older engine.
    return body?.error === 'insufficient_scope' && body?.scope === scope
  } catch {
    return false
  }
}

/** Announces that the sign-in lacks a scope. */
export function dispatchScopeMissing(scope: string): void {
  window.dispatchEvent(new CustomEvent<ScopeMissingDetail>(SCOPE_MISSING_EVENT, { detail: { scope } }))
}

/** The scope a SCOPE_MISSING_EVENT names ('' when none). */
export function scopeOfEvent(e: Event): string {
  const d = (e as CustomEvent<ScopeMissingDetail | undefined>).detail
  return typeof d?.scope === 'string' ? d.scope : ''
}

function requestIdOf(body: BodyInit | null | undefined): string | undefined {
  if (typeof body !== 'string') return undefined
  try {
    const parsed = JSON.parse(body)
    return typeof parsed?.requestId === 'string' ? parsed.requestId : undefined
  } catch {
    return undefined
  }
}

/** teamFetch's transport in the desktop app. */
export const desktopStudioFetch: typeof fetch = async (input, init) => {
  const url = requestUrl(input)
  const mapped = desktopStudioPath(url)
  if (!mapped) {
    return new Response(JSON.stringify({ error: NOT_AVAILABLE }), { status: 404, headers: { 'Content-Type': 'application/json' } })
  }
  const headers = new Headers(init?.headers ?? (input instanceof Request ? input.headers : undefined))
  headers.delete('Cookie')
  headers.delete('Authorization')
  const res = await engineRequest(mapped, { ...init, headers })
  if (await isExpired(res)) window.dispatchEvent(new Event(PLATFORM_EXPIRED_EVENT))
  const path = new URL(url, 'http://desktop.invalid').pathname
  const family = familyOf(path)
  if (family && await isMissingScope(res, family.scope)) {
    dispatchScopeMissing(family.scope)
    // App previews pass these answers to the app's iframe; they report
    // errors in-band, so the app shows the sign-in hint instead of HTTP 403.
    const method = (init?.method ?? (input instanceof Request ? input.method : 'GET')).toUpperCase()
    if (method === 'POST' && family.inBand.has(familyRest(family, path))) {
      return new Response(JSON.stringify({ requestId: requestIdOf(init?.body), error: family.missingText }), {
        status: 200, headers: { 'Content-Type': 'application/json' },
      })
    }
  }
  return res
}

/** Saves through the engine and announces the saved path. */
export async function saveToDownloads(blob: Blob, name: string): Promise<void> {
  const saved = await saveDownload(blob, name)
  window.dispatchEvent(new CustomEvent(DOWNLOAD_SAVED_EVENT, { detail: saved.path }))
}

// The signed-in platform's address: credential screens (browser-only) link
// to the same page on the platform's web app.
let platformUrl = ''

/** Records the signed-in platform's URL ('' when signed out). Only an
 * http: or https: URL is kept: anything else (javascript:, data:, a URL that
 * does not parse) records '' so no browser link renders. */
export function setDesktopPlatformUrl(url: string | null | undefined): void {
  platformUrl = ''
  const raw = (url ?? '').trim()
  if (!raw) return
  let parsed: URL
  try {
    parsed = new URL(raw)
  } catch {
    return
  }
  if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') return
  platformUrl = raw.replace(/\/+$/, '')
}

/** The platform web address of a Code route, or undefined when signed out. */
export function desktopBrowserUrl(route: string): string | undefined {
  if (!platformUrl) return undefined
  return `${platformUrl}/#${route.startsWith('/') ? route : `/${route}`}`
}

/** Routes Studio API calls and file saves through the engine (once, at startup). */
export function installDesktopStudio(): void {
  setRequestTransport(desktopStudioFetch)
  // The engine owns the platform sign-in; the webview has nothing to refresh.
  setTokenRefreshEnabled(false)
  setSaveFileHandler(saveToDownloads)
  // App previews load the sandbox document from the engine (the webview's own
  // origin has no /api/app-preview route). Each preview resolves the URL when
  // it mounts; getEngineInfo is cached and the cache is cleared on restart, so
  // the URL follows an engine that restarted on a new port or started late.
  setAppSandboxResolver(async () => `${(await getEngineInfo()).baseUrl}${APP_SANDBOX_PATH}`)
  // The Computer pane loads a Bot's browser through an engine ticket (an
  // iframe cannot send the engine token).
  setBrowserViewerResolver(desktopBrowserViewerUrl)
  // Code Cloud: the Terminal, Preview and Computer panes connect through the
  // engine (a terminal ticket, a loopback preview listener, a code-scoped VNC
  // ticket), so the webview never holds a platform token or a preview cookie.
  // Credentials stay browser-only; links to the platform's pages open in the
  // system browser through the engine.
  setCodeTerminalResolver(desktopCodeTerminalUrl)
  setCodePreviewResolver(desktopCodePreview)
  setCodeHost({
    terminal: true, preview: true, computer: true, credentials: false,
    browserUrl: desktopBrowserUrl, openExternal: (url) => { void openExternalUrl(url) },
  })
}

/** Posts a ticket-style request to the engine with the active team. */
async function engineTeamPost(path: string, body: unknown): Promise<Response> {
  return engineRequest(path, {
    method: 'POST',
    body: JSON.stringify(body),
    headers: { 'Content-Type': 'application/json', 'X-Astonish-Team': getActiveTeam() ?? '' },
  })
}

/** Maps the engine's expired and missing-scope answers; throws on any error. */
async function checkEngineAnswer(res: Response, scope: string, signInText: string, what: string): Promise<void> {
  if (await isExpired(res)) window.dispatchEvent(new Event(PLATFORM_EXPIRED_EVENT))
  if (await isMissingScope(res, scope)) {
    dispatchScopeMissing(scope)
    throw new Error(signInText)
  }
  if (!res.ok) {
    let msg = `${what} failed (HTTP ${res.status})`
    try {
      const body = await res.clone().json()
      if (typeof body?.error === 'string' && body.error) msg = body.error
    } catch { /* non-JSON */ }
    throw new Error(msg)
  }
}

/** The engine route that issues Code Cloud terminal tickets. */
export const CODE_TERMINAL_TICKETS_PATH = '/local/v1/code-terminal-tickets'
const CODE_TERMINAL_PREFIX = '/local/v1/code-terminal/'

/** The engine's ticketed WebSocket URL for a Code Cloud session's terminal. */
export async function desktopCodeTerminalUrl(sessionId: string): Promise<string> {
  const res = await engineTeamPost(CODE_TERMINAL_TICKETS_PATH, { sessionId })
  await checkEngineAnswer(res, CODE_SCOPE, CODE_SIGN_IN_TEXT, 'Terminal ticket')
  const body = await res.json() as { path?: unknown }
  const path = typeof body?.path === 'string' ? body.path : ''
  if (!path.startsWith(CODE_TERMINAL_PREFIX)) throw new Error('Terminal ticket: unexpected path')
  return `${(await engineWsBase()).base}${path}`
}

/** The engine route that opens Code Cloud previews on loopback listeners. */
export const CODE_PREVIEWS_PATH = '/local/v1/code-previews'
// The engine answers a one-time entry URL on its loopback preview listener:
// the listener swaps the key for its own cookie and redirects to the app.
const LOCAL_PREVIEW_URL = /^http:\/\/127\.0\.0\.1:\d+\/__astonish\/enter\?k=[0-9a-f]{64}$/

/** The engine's loopback preview entry URL for a Code Cloud session's port. */
export async function desktopCodePreview(sessionId: string, port: CodePort): Promise<PreviewSource> {
  const res = await engineTeamPost(CODE_PREVIEWS_PATH, { sessionId, port: port.port })
  await checkEngineAnswer(res, CODE_SCOPE, CODE_SIGN_IN_TEXT, 'Preview')
  const body = await res.json() as { url?: unknown }
  const url = typeof body?.url === 'string' ? body.url : ''
  if (!LOCAL_PREVIEW_URL.test(url)) throw new Error('Preview: unexpected address')
  return { src: url, external: url }
}

/** The engine route that opens a URL in the system browser. */
export const OPEN_URL_PATH = '/local/v1/open-url'

const LOOPBACK_HOSTS = new Set(['127.0.0.1', 'localhost', '[::1]'])

/**
 * The engine's open-url rule, mirrored for the offline fallback: an http(s)
 * URL without credentials whose host is loopback or whose origin is exactly
 * the signed-in platform's (same scheme, host and port).
 */
export function isAllowedExternalUrl(url: string): boolean {
  let u: URL
  try {
    u = new URL(url)
  } catch {
    return false
  }
  if (u.protocol !== 'http:' && u.protocol !== 'https:') return false
  if (u.username || u.password) return false
  if (LOOPBACK_HOSTS.has(u.hostname)) return true
  if (!platformUrl) return false
  try {
    return new URL(platformUrl).origin === u.origin
  } catch {
    return false
  }
}

/**
 * Opens a URL in the system browser through the engine, whose allowlist (the
 * signed-in platform's pages and loopback addresses) is the security
 * boundary: a refusal opens nothing. Only when the engine is unreachable does
 * it fall back to a new webview window, and then only for a URL the engine's
 * rule would accept.
 */
export async function openExternalUrl(url: string): Promise<void> {
  let res: Response
  try {
    res = await engineRequest(OPEN_URL_PATH, { method: 'POST', body: JSON.stringify({ url }) })
  } catch (err) {
    console.warn('open-url failed', err)
    if (isAllowedExternalUrl(url)) window.open(url, '_blank', 'noopener')
    return
  }
  if (!res.ok) console.warn(`open-url refused (HTTP ${res.status})`)
}

/** The platform's VNC viewer path of a browser status proxy_url. */
const VNC_PROXY = /^\/api\/browser\/vnc\/([^/]+)\/$/
/** The engine route that issues VNC viewer tickets. */
export const VNC_TICKETS_PATH = '/local/v1/vnc-tickets'

/**
 * The engine's ticketed viewer URL for a browser status proxy_url
 * (/api/browser/vnc/<session>/). The ticket path carries no engine token;
 * the ticket itself, bound to the session, is the credential.
 */
export async function desktopBrowserViewerUrl(proxyUrl: string, kind: BrowserViewerKindId = BrowserViewerKind.Bot): Promise<string> {
  const m = new URL(proxyUrl, 'http://desktop.invalid').pathname.match(VNC_PROXY)
  if (!m) throw new Error(`unexpected browser proxy URL: ${proxyUrl}`)
  const sessionId = decodeURIComponent(m[1])
  const code = kind === BrowserViewerKind.Code
  const scope = code ? CODE_SCOPE : BOTS_SCOPE
  const res = await engineTeamPost(VNC_TICKETS_PATH, { sessionId, scope })
  if (await isExpired(res)) window.dispatchEvent(new Event(PLATFORM_EXPIRED_EVENT))
  if (await isMissingScope(res, scope)) {
    dispatchScopeMissing(scope)
    throw new Error(code ? CODE_SIGN_IN_TEXT : BOTS_SIGN_IN_TEXT)
  }
  if (!res.ok) throw new Error(`VNC ticket failed (HTTP ${res.status})`)
  const body = await res.json() as { path?: unknown }
  const path = typeof body?.path === 'string' ? body.path : ''
  if (!path.startsWith('/local/v1/vnc/')) throw new Error('VNC ticket: unexpected path')
  return `${(await getEngineInfo()).baseUrl}${path}?path=${encodeURIComponent(path.slice(1) + 'websockify')}#resize=scale`
}

/** The engine route of the app preview sandbox document. */
export const APP_SANDBOX_PATH = '/local/v1/app-preview/sandbox-full'
