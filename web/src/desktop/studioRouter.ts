// Studio chat inside the desktop app (Desktop P5b). The shared StudioChat
// component calls the Studio API through teamFetch; this module plugs a
// transport into teamFetch that sends those calls through the local engine's
// gateway (/local/v1/remote/*), so the webview never holds a platform token.
// It also plugs the file-save seam into the engine's Downloads route.
import { setRequestTransport, setTokenRefreshEnabled } from '@/api/teamContext'
import { setSaveFileHandler } from '@/utils/saveFile'
import { setAppSandboxResolver } from '@/components/chat/appSandbox'
import { engineRequest, getEngineInfo, saveDownload } from './localEngine'
import { PLATFORM_EXPIRED_EVENT, RemoteErrorCode } from './remotePlatform'
import { APPS_SCOPE } from './localPlatform'

/** Window event with the saved path (detail) after a download was saved. */
export const DOWNLOAD_SAVED_EVENT = 'desktop:download-saved'

const REMOTE = '/local/v1/remote/'
const STUDIO = '/api/studio/'
const REMOTE_APPS = '/local/v1/remote-apps/'
const APPS = '/api/apps'

/** Window event when an Apps call was refused because the sign-in lacks the apps scope. */
export const APPS_SCOPE_MISSING_EVENT = 'desktop:apps-scope-missing'
/** The engine's error code for a sign-in without a needed scope. */
export const MISSING_SCOPE_CODE = 'missing_scope'
/** What an app preview's data/state/AI call answers without the apps scope. */
export const APPS_SIGN_IN_TEXT = 'Sign in again to use Apps'
/** First path segments under /api/apps that stay on the web (org administration). */
const APPS_LOCAL_ONLY = new Set(['org', 'promote'])
/** The app preview endpoints that answer errors in-band (200 + error). */
const APPS_INBAND = /^\/api\/apps\/(data|action|ai|state\/query|state\/exec)$/

/**
 * The web paths outside /api/studio that the desktop maps to their
 * /api/studio aliases on the platform. Every other non-Studio path answers a
 * local 404.
 */
export const DESKTOP_STUDIO_ROUTES: ReadonlyArray<{ web: RegExp; remote: (m: RegExpMatchArray) => string }> = [
  { web: /^\/api\/settings\/providers\/effective$/, remote: () => 'providers/effective' },
  { web: /^\/api\/providers\/([^/]+)\/models-metadata$/, remote: m => `providers/${m[1]}/models-metadata` },
  { web: /^\/api\/teams$/, remote: () => 'teams' },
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
  if (path === APPS || path.startsWith(APPS + '/')) {
    const rest = path.slice(APPS.length).replace(/^\//, '')
    if (APPS_LOCAL_ONLY.has(rest.split('/')[0])) return null
    return REMOTE_APPS + rest + u.search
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

async function isMissingScope(res: Response): Promise<boolean> {
  if (res.status !== 403) return false
  try {
    const body = await res.clone().json()
    if (body?.code === MISSING_SCOPE_CODE) return true
    // The platform's own answer, relayed by an older engine.
    return body?.error === 'insufficient_scope' && body?.scope === APPS_SCOPE
  } catch {
    return false
  }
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
  if ((path === APPS || path.startsWith(APPS + '/')) && await isMissingScope(res)) {
    window.dispatchEvent(new Event(APPS_SCOPE_MISSING_EVENT))
    // App previews pass these answers to the app's iframe; they report
    // errors in-band, so the app shows the sign-in hint instead of HTTP 403.
    const method = (init?.method ?? (input instanceof Request ? input.method : 'GET')).toUpperCase()
    if (method === 'POST' && APPS_INBAND.test(path)) {
      return new Response(JSON.stringify({ requestId: requestIdOf(init?.body), error: APPS_SIGN_IN_TEXT }), {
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
}

/** The engine route of the app preview sandbox document. */
export const APP_SANDBOX_PATH = '/local/v1/app-preview/sandbox-full'
