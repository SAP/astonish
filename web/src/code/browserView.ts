import { CodeApiError } from '@/api/code'
import { getActiveTeam } from '@/api/teamContext'

/**
 * KasmVNC viewer URL for a proxy URL. KasmVNC builds its WebSocket URL from
 * the `path` query parameter; without it the client dials `/websockify` at
 * the site root and never connects (only its background renders). Remote
 * resize is rejected by the fixed sandbox display, so scale locally.
 *
 * An iframe cannot send the team header, so the selected team rides as
 * `?team` on the page and on the WebSocket path; the server keeps it for the
 * viewer's own asset requests in a cookie scoped to the viewer's path.
 */
export function viewerUrlFor(proxyUrl: string, origin = window.location.origin, team: string | null = getActiveTeam()): string {
  const url = new URL(proxyUrl, origin)
  if (team && !url.searchParams.has('team')) url.searchParams.set('team', team)
  if (!url.searchParams.has('path')) {
    const base = url.pathname.replace(/^\/+/, '').replace(/\/?$/, '/')
    url.searchParams.set('path', team ? `${base}websockify?${new URLSearchParams({ team }).toString()}` : `${base}websockify`)
  }
  const settings = new URLSearchParams(url.hash.slice(1))
  settings.set('resize', 'scale')
  url.hash = settings.toString()
  return url.toString()
}

/**
 * Where the Computer pane loads a browser's viewer from. The web loads it
 * from the same host (viewerUrlFor); the desktop app's webview has no such
 * route, so it installs a resolver that asks the local engine for a ticketed
 * viewer URL. Resolved per proxy URL, so it follows an engine restart. The
 * default (same-host) resolver ignores the kind.
 */
export type BrowserViewerResolver = (proxyUrl: string, kind: BrowserViewerKindId) => Promise<string>

/**
 * Whose computer a viewer shows: a Bot session's or a Code Cloud session's.
 * The desktop app asks its engine for a ticket of the matching scope.
 */
export const BrowserViewerKind = { Bot: 'bot', Code: 'code' } as const
export type BrowserViewerKindId = typeof BrowserViewerKind[keyof typeof BrowserViewerKind]

const defaultViewerResolver: BrowserViewerResolver = proxyUrl => Promise.resolve(viewerUrlFor(proxyUrl))

let viewerResolver: BrowserViewerResolver = defaultViewerResolver

/** Override (or, with null, restore) how a browser viewer URL is resolved. */
export function setBrowserViewerResolver(r: BrowserViewerResolver | null) {
  viewerResolver = r || defaultViewerResolver
}

/**
 * The viewer URL for a proxy URL. Without a custom resolver it is the
 * same-host URL (viewerUrlFor). A custom resolver's failure (or empty answer)
 * rejects: there is no same-host fallback where a resolver is installed (the
 * desktop webview cannot load that URL), so the caller shows the error.
 */
export async function resolveBrowserViewerUrl(proxyUrl: string, kind: BrowserViewerKindId = BrowserViewerKind.Bot): Promise<string> {
  const url = await viewerResolver(proxyUrl, kind)
  if (!url) throw new Error('no viewer URL')
  return url
}

/**
 * Message for a status failure that retrying will not fix (the caller may not
 * view this session's browser, or the endpoint rejects the request), or null
 * for a transient failure (network, 5xx) that the poll keeps retrying.
 */
export function persistentStatusError(err: unknown): string | null {
  if (!(err instanceof CodeApiError) || err.status < 400 || err.status >= 500) return null
  if (err.status === 401 || err.status === 403) return "You can't view this browser."
  return err.message || `The browser status is unavailable (HTTP ${err.status}).`
}
