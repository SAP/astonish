// Client for the local engine's platform routes: the Astonish platform this
// app is signed in to, and the browser sign-in flow. Tokens never leave the
// engine; these responses carry only display metadata.
import { EngineError, engineFetch } from './localEngine'

const API = '/local/v1/platform'

export const PlatformState = {
  Disconnected: 'disconnected',
  Connected: 'connected',
  Expired: 'expired',
} as const
export type PlatformStateId = typeof PlatformState[keyof typeof PlatformState]

export const ConnectStatus = {
  Pending: 'pending',
  Done: 'done',
  Failed: 'failed',
  Cancelled: 'cancelled',
  Expired: 'expired',
} as const
export type ConnectStatusId = typeof ConnectStatus[keyof typeof ConnectStatus]

export const ConnectErrorCode = {
  InvalidUrl: 'invalid_url',
  Unreachable: 'unreachable',
  NotAstonish: 'not_astonish',
  TooOld: 'too_old',
  Denied: 'denied',
  Timeout: 'timeout',
  Failed: 'failed',
} as const
export type ConnectErrorCodeId = typeof ConnectErrorCode[keyof typeof ConnectErrorCode]

export interface PlatformInfo {
  state: PlatformStateId
  url?: string
  email?: string
  displayName?: string
  org?: string
  team?: string
  serverVersion?: string
  /** Scopes the platform granted to this sign-in; absent when unknown. */
  scopes?: string[]
  /** Scopes the platform offers to the desktop app; absent when unknown. */
  offeredScopes?: string[]
}

/** The OAuth scope that lets the platform's agent run tools in the app's chats. */
export const CHAT_TOOLS_SCOPE = 'chat:tools'
/** The broader scope (MCP access) that also allows it. */
export const TOOL_EXECUTE_SCOPE = 'tool:execute'

/**
 * True when the sign-in is known to lack tool permission (an older sign-in
 * made before the platform granted it): chats work, every tool is refused.
 * Unknown scopes count as allowed.
 */
export function lacksToolScope(p: PlatformInfo | null | undefined): boolean {
  return !!p?.scopes && p.scopes.length > 0 && !p.scopes.includes(CHAT_TOOLS_SCOPE) && !p.scopes.includes(TOOL_EXECUTE_SCOPE)
}

/** The OAuth scope that lets the desktop app use Apps. */
export const APPS_SCOPE = 'apps'

/** The OAuth scope that lets the desktop app use Bots. */
export const BOTS_SCOPE = 'bots'

/** The OAuth scope that lets the desktop app use Code Cloud. */
export const CODE_SCOPE = 'code'

/** Whether this sign-in can use a scoped feature (Apps, Bots, Code Cloud). */
export const ScopeAccess = {
  Available: 'available',
  SignInAgain: 'sign_in_again',
  NotOffered: 'not_offered',
} as const
export type ScopeAccessId = typeof ScopeAccess[keyof typeof ScopeAccess]

/**
 * Access of a sign-in to a feature behind an OAuth scope. Unknown scopes (an
 * older engine) count as available; a sign-in without the scope needs a new
 * sign-in, unless the platform is known not to offer the scope at all.
 */
export function scopeAccess(p: PlatformInfo | null | undefined, scope: string): ScopeAccessId {
  if (!p?.scopes || p.scopes.length === 0 || p.scopes.includes(scope)) return ScopeAccess.Available
  if (p.offeredScopes && p.offeredScopes.length > 0 && !p.offeredScopes.includes(scope)) return ScopeAccess.NotOffered
  return ScopeAccess.SignInAgain
}

/** Whether this sign-in can use Apps. */
export const AppsAccess = ScopeAccess
export type AppsAccessId = ScopeAccessId

/** Apps access of a sign-in (scopeAccess for the apps scope). */
export function appsAccess(p: PlatformInfo | null | undefined): AppsAccessId {
  return scopeAccess(p, APPS_SCOPE)
}

export interface CliLogin {
  url: string
  email: string
}

export interface ConnectStart {
  flowId: string
  authorizeUrl: string
  opened: boolean
}

export interface ConnectPoll {
  status: ConnectStatusId
  code?: string
  error?: string
  platform?: PlatformInfo
}

/** A refused connect (bad URL, unreachable server, not an Astonish platform…). */
export class ConnectError extends Error {
  readonly code: string
  constructor(code: string, message: string) {
    super(message)
    this.name = 'ConnectError'
    this.code = code
  }
}

/** The host of a URL, or the string itself when it is not a URL. */
export function hostOf(url: string): string {
  try {
    return new URL(url).host || url
  } catch {
    return url
  }
}

/** User-facing text for a connect failure code. */
export function connectErrorText(code: string, host: string, message?: string): string {
  switch (code) {
    case ConnectErrorCode.Unreachable: return `Could not reach ${host}.`
    case ConnectErrorCode.NotAstonish: return `${host} is not an Astonish platform.`
    case ConnectErrorCode.TooOld:
      return `${host} runs an older Astonish version that the desktop app cannot use. Ask your administrator to update it.`
    case ConnectErrorCode.Denied: return 'Sign-in was cancelled or denied in the browser.'
    case ConnectErrorCode.Timeout: return 'Sign-in took too long. Try again.'
    case ConnectErrorCode.InvalidUrl: return 'Enter an https:// address (http:// only for this computer).'
    default: return message || 'Sign-in failed.'
  }
}

export async function fetchPlatform(): Promise<PlatformInfo> {
  return (await engineFetch(API)).json()
}

/** The CLI's server and email from remote.yaml, or null when none. */
export async function fetchCliLogin(): Promise<CliLogin | null> {
  const body = (await (await engineFetch(`${API}/cli-login`)).json()) as Partial<CliLogin>
  return body.url ? { url: body.url, email: body.email ?? '' } : null
}

export async function startConnect(url: string): Promise<ConnectStart> {
  try {
    const res = await engineFetch(`${API}/connect`, { method: 'POST', body: JSON.stringify({ url }) })
    return res.json()
  } catch (err) {
    if (err instanceof EngineError && typeof err.body.code === 'string' && err.body.code) {
      throw new ConnectError(err.body.code, err.message)
    }
    throw err
  }
}

export async function pollConnect(flowId: string): Promise<ConnectPoll> {
  return (await engineFetch(`${API}/connect/${encodeURIComponent(flowId)}`)).json()
}

/** Asks the engine to open the flow's sign-in page in the system browser again. */
export async function reopenConnect(flowId: string): Promise<{ opened: boolean }> {
  return (await engineFetch(`${API}/connect/${encodeURIComponent(flowId)}/open`, { method: 'POST' })).json()
}

export async function cancelConnect(flowId: string): Promise<void> {
  await engineFetch(`${API}/connect/${encodeURIComponent(flowId)}`, { method: 'DELETE' })
}

export async function disconnectPlatform(): Promise<PlatformInfo> {
  return (await engineFetch(`${API}/disconnect`, { method: 'POST' })).json()
}
