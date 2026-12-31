// Calls to the signed-in platform's Studio API through the local engine's
// gateway (Desktop P4b). The webview never holds a platform token: the
// engine adds it. Paths are relative to /api/studio on the platform, e.g.
// remoteJSON('sessions') reads <platform>/api/studio/sessions.
import { readSSEStream, type SSEFrame } from '@/api/studioChat'
import { getActiveTeam } from '@/api/teamContext'
import { EngineError, engineFetch } from './localEngine'

/** Window event fired when the platform rejected the stored sign-in. */
export const PLATFORM_EXPIRED_EVENT = 'desktop:platform-expired'

/** Error codes of the engine gateway (mirror engine GatewayError). */
export const RemoteErrorCode = {
  NotConnected: 'not_connected',
  Expired: 'platform_expired',
  Unreachable: 'platform_unreachable',
  BadPath: 'bad_path',
  TooLarge: 'too_large',
  Redirect: 'upstream_redirect',
  /** A large streamed request was refused before the token refresh; send it again. */
  Retry: 'retry',
} as const
export type RemoteErrorCodeId = typeof RemoteErrorCode[keyof typeof RemoteErrorCode]

/** The platform sign-in expired or was revoked: the user must sign in again. */
export class PlatformExpiredError extends Error {
  constructor(message = 'The platform sign-in expired; sign in again') {
    super(message)
    this.name = 'PlatformExpiredError'
  }
}

const REMOTE = '/local/v1/remote/'

/** The engine path of a Studio API path ("sessions?app=x" -> /local/v1/remote/sessions?app=x). */
export function remotePath(path: string): string {
  const p = path.replace(/^\/+/, '')
  const pathname = p.split(/[?#]/, 1)[0]
  if (!pathname || pathname.split('/').some(seg => seg === '..' || seg === '.')) {
    throw new Error(`invalid platform path: ${path}`)
  }
  return REMOTE + p
}

function expired(err: unknown): boolean {
  return err instanceof EngineError && err.status === 401 && err.body.code === RemoteErrorCode.Expired
}

/**
 * fetch through the gateway. A platform_expired answer fires
 * PLATFORM_EXPIRED_EVENT (the title bar switches to Sign in again) and
 * throws PlatformExpiredError; other errors are rethrown unchanged.
 */
export async function remoteFetch(path: string, init: RequestInit = {}): Promise<Response> {
  // The team chosen in the Chat sidebar (the platform checks membership).
  const team = getActiveTeam()
  if (team) {
    const headers = new Headers(init.headers)
    if (!headers.has('X-Astonish-Team')) headers.set('X-Astonish-Team', team)
    init = { ...init, headers }
  }
  try {
    return await engineFetch(remotePath(path), init)
  } catch (err) {
    if (expired(err)) {
      window.dispatchEvent(new Event(PLATFORM_EXPIRED_EVENT))
      throw new PlatformExpiredError((err as EngineError).message)
    }
    throw err
  }
}

export async function remoteJSON<T>(path: string, init: RequestInit = {}): Promise<T> {
  return (await remoteFetch(path, init)).json() as Promise<T>
}

/**
 * Streams an SSE answer through the gateway. Frames arrive in order through
 * onFrame; onDone runs when the stream ends or is aborted, onError on any
 * other failure (onDone when onError is not given).
 */
export function remoteStream(
  path: string,
  init: RequestInit,
  onFrame: (frame: SSEFrame) => void,
  onDone?: () => void,
  onError?: (err: Error) => void,
): AbortController {
  const controller = new AbortController()
  void (async () => {
    try {
      const res = await remoteFetch(path, { ...init, signal: controller.signal })
      if (res.status !== 204 && res.body) await readSSEStream(res.body, controller.signal, onFrame)
      onDone?.()
    } catch (err) {
      if (controller.signal.aborted || (err instanceof Error && err.name === 'AbortError')) {
        onDone?.()
        return
      }
      if (onError) onError(err instanceof Error ? err : new Error(String(err)))
      else onDone?.()
    }
  })()
  return controller
}
