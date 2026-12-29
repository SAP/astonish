import { useCallback, useEffect, useRef, useState } from 'react'
import { completePluginOAuth, PluginOAuthClientRequiredError, startPluginOAuth } from '@/api/plugins'

/** Outcome of a sign-in attempt for a plugin's OAuth MCP servers. */
export type ConnectOutcome = 'connected' | 'cancelled' | 'unavailable' | 'error'

export const PLUGIN_OAUTH_MESSAGE_TYPE = 'astonish-plugin-oauth'
export const PLUGIN_OAUTH_POPUP_NAME = 'astonish-plugin-oauth'
const POPUP_FEATURES = 'popup,width=520,height=720'
const POLL_MS = 500
const TIMEOUT_MS = 10 * 60 * 1000

export const POPUP_BLOCKED_MESSAGE = 'Allow pop-ups to connect this plugin.'
export const SIGN_IN_UNAVAILABLE_MESSAGE = "Sign-in isn't configured for this plugin. Ask your administrator."

/** Server key used when a sign-in started without naming a server. */
const ANY_SERVER = '*'

export interface RelayMessage {
  type: string
  state: string
  code: string
  error: string
  error_description: string
}

type WaitResult = { kind: 'message'; data: RelayMessage } | { kind: 'closed' } | { kind: 'timeout' } | { kind: 'aborted' }

/** Outcome of waiting for the sign-in popup's relay message. */
export type OAuthRelayResult = WaitResult

export interface ConnectOptions {
  /** A popup already opened synchronously in the click handler (used for the first server). */
  popup?: Window | null
}

export interface UsePluginConnect {
  connect: (key: string, servers: string[], options?: ConnectOptions) => Promise<ConnectOutcome>
  /** Opens the sign-in popup; call synchronously inside a click handler. */
  openPopup: () => Window | null
  connecting: boolean
  error: string | null
  /** Servers whose sign-in isn't configured (start returned 409). `'*'` when no server was named. */
  unavailable: string[]
  clearError: () => void
}

/** Opens the sign-in popup; call synchronously inside a click handler. */
export function openSignInPopup(): Window | null {
  try {
    return window.open('', PLUGIN_OAUTH_POPUP_NAME, POPUP_FEATURES)
  } catch {
    return null
  }
}

export function closeQuietly(w: Window | null | undefined) {
  try {
    if (w && !w.closed) w.close()
  } catch {
    // ignore
  }
}

function isClosed(w: Window): boolean {
  try {
    return w.closed
  } catch {
    return false
  }
}

/** Only https (or http on loopback, for local providers) may be opened in the sign-in popup. */
export function isSafeAuthorizeURL(raw: string): boolean {
  try {
    const u = new URL(raw)
    if (u.protocol === 'https:') return true
    return u.protocol === 'http:' && ['localhost', '127.0.0.1', '[::1]'].includes(u.hostname)
  } catch {
    return false
  }
}

function isRelayMessage(data: unknown): data is RelayMessage {
  if (!data || typeof data !== 'object') return false
  const d = data as Record<string, unknown>
  return d.type === PLUGIN_OAUTH_MESSAGE_TYPE && typeof d.state === 'string'
}

/**
 * Waits for the same-origin relay message from /api/plugins/oauth/callback in popup
 * `w` for `state`. Resolves `closed` when the popup is closed, `timeout` after ten
 * minutes and `aborted` when `signal` aborts.
 */
export function waitForOAuthRelay(w: Window, state: string, signal?: AbortSignal): Promise<WaitResult> {
  return new Promise<WaitResult>(resolve => {
    if (signal?.aborted) {
      resolve({ kind: 'aborted' })
      return
    }
    let done = false
    const finish = (r: WaitResult) => {
      if (done) return
      done = true
      window.removeEventListener('message', onMessage)
      clearInterval(poll)
      clearTimeout(timer)
      signal?.removeEventListener('abort', abort)
      resolve(r)
    }
    const onMessage = (e: MessageEvent) => {
      if (e.origin !== window.location.origin || e.source !== w) return
      if (!isRelayMessage(e.data) || e.data.state !== state) return
      finish({ kind: 'message', data: e.data })
    }
    const abort = () => finish({ kind: 'aborted' })
    window.addEventListener('message', onMessage)
    const poll = setInterval(() => {
      if (isClosed(w)) finish({ kind: 'closed' })
    }, POLL_MS)
    const timer = setTimeout(() => finish({ kind: 'timeout' }), TIMEOUT_MS)
    signal?.addEventListener('abort', abort)
  })
}

/**
 * Drives plugin sign-in: opens a popup on the provider's consent page, waits for the
 * same-origin relay message from /api/plugins/oauth/callback and completes the exchange
 * server-side. The PKCE verifier and tokens never reach the browser.
 */
export function usePluginConnect(): UsePluginConnect {
  const [connecting, setConnecting] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [unavailable, setUnavailable] = useState<string[]>([])
  const mounted = useRef(true)
  const aborters = useRef(new Set<() => void>())

  useEffect(() => {
    mounted.current = true
    const set = aborters.current
    return () => {
      mounted.current = false
      for (const abort of [...set]) abort()
      set.clear()
    }
  }, [])

  const waitForRelay = useCallback(async (w: Window, state: string): Promise<WaitResult> => {
    const ctrl = new AbortController()
    const abort = () => ctrl.abort()
    aborters.current.add(abort)
    try {
      return await waitForOAuthRelay(w, state, ctrl.signal)
    } finally {
      aborters.current.delete(abort)
    }
  }, [])

  const connect = useCallback(
    async (key: string, servers: string[], options?: ConnectOptions): Promise<ConnectOutcome> => {
      const targets: (string | undefined)[] = servers.length > 0 ? servers : [undefined]
      // Opened synchronously so the browser attributes it to the click.
      let popup: Window | null = options?.popup ?? openSignInPopup()
      setConnecting(true)
      setError(null)
      try {
        for (let i = 0; i < targets.length; i++) {
          const server = targets[i]
          if (i > 0) popup = openSignInPopup()
          if (!popup) {
            if (mounted.current) setError(POPUP_BLOCKED_MESSAGE)
            return 'error'
          }
          const w = popup
          let start
          try {
            start = await startPluginOAuth(key, server)
          } catch (e: unknown) {
            closeQuietly(w)
            if (e instanceof PluginOAuthClientRequiredError) {
              const name = server ?? ANY_SERVER
              if (mounted.current) setUnavailable(prev => (prev.includes(name) ? prev : [...prev, name]))
              return 'unavailable'
            }
            if (mounted.current) setError(e instanceof Error ? e.message : String(e))
            return 'error'
          }
          if (mounted.current) setUnavailable(prev => prev.filter(s => s !== start.server && s !== ANY_SERVER))
          if (!isSafeAuthorizeURL(start.authorize_url)) {
            closeQuietly(w)
            if (mounted.current) setError('The sign-in address of this plugin is not secure.')
            return 'error'
          }
          w.location.href = start.authorize_url
          const result = await waitForRelay(w, start.state)
          if (result.kind !== 'message') {
            closeQuietly(w)
            if (result.kind === 'timeout' && mounted.current) setError('Sign-in timed out. Try again.')
            return result.kind === 'timeout' ? 'error' : 'cancelled'
          }
          closeQuietly(w)
          const msg = result.data
          if (msg.error) {
            // Drop the pending attempt server-side; the provider's description is what the user needs.
            await completePluginOAuth(key, msg.state, '', msg.error, msg.error_description || undefined).catch(() => undefined)
            if (mounted.current) setError(msg.error_description || `Sign-in was not completed: ${msg.error}`)
            return 'error'
          }
          try {
            await completePluginOAuth(key, msg.state, msg.code)
          } catch (e: unknown) {
            if (mounted.current) setError(e instanceof Error ? e.message : String(e))
            return 'error'
          }
        }
        return 'connected'
      } finally {
        if (mounted.current) setConnecting(false)
      }
    },
    [waitForRelay],
  )

  const clearError = useCallback(() => setError(null), [])

  return { connect, openPopup: openSignInPopup, connecting, error, unavailable, clearError }
}
