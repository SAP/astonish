import { CodeApiError } from '@/api/code'

/**
 * KasmVNC viewer URL for a proxy URL. KasmVNC builds its WebSocket URL from
 * the `path` query parameter; without it the client dials `/websockify` at
 * the site root and never connects (only its background renders). Remote
 * resize is rejected by the fixed sandbox display, so scale locally.
 */
export function viewerUrlFor(proxyUrl: string, origin = window.location.origin): string {
  const url = new URL(proxyUrl, origin)
  if (!url.searchParams.has('path')) {
    const base = url.pathname.replace(/^\/+/, '').replace(/\/?$/, '/')
    url.searchParams.set('path', `${base}websockify`)
  }
  const settings = new URLSearchParams(url.hash.slice(1))
  settings.set('resize', 'scale')
  url.hash = settings.toString()
  return url.toString()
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
