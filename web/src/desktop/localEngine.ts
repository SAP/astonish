// Typed client for the Astonish desktop local engine (`astonish desktop-engine`).
// Single source of truth for the engine contract on the UI side; mirrors the
// Go JSON in pkg/desktop/engine. The engine URL and per-launch token come from
// the Tauri command `engine_info` (or VITE_ASTONISH_ENGINE_* for browser dev).
import { invoke } from '@tauri-apps/api/core'
import { listen } from '@tauri-apps/api/event'
import { open } from '@tauri-apps/plugin-dialog'

export interface EngineInfo {
  baseUrl: string
  token: string
}

export interface EngineHealth {
  status: string
  version: string
  configDir: string
}

export interface Repository {
  id: string
  name: string
  path: string
  branch: string
  remote: string
  isGit: boolean
  missing: boolean
  addedAt: string
}

export interface ConfigSummary {
  configDir: string
  configFile: string
  configExists: boolean
  defaultProvider: string
  defaultModel: string
  configured: boolean
  providers: string[]
  /** No usable default model: the app opens its guided setup. */
  needsSetup: boolean
  defaultProviderType: string
}

export interface CliStatus {
  onPath: boolean
  pathBinary: string
  pathVersion: string
  isBundledLink: boolean
  bundledBinary: string
  targetPath: string
  targetExists: boolean
  targetIsLink: boolean
  targetIsDir: boolean
  targetBroken: boolean
  bundleTransient: boolean
}

export type AddRepositoryResult =
  | { status: 'added'; repository: Repository }
  | { status: 'duplicate'; repository: Repository }

export class EngineError extends Error {
  readonly status: number
  readonly code: string
  readonly body: Record<string, unknown>
  constructor(status: number, message: string, body: Record<string, unknown> = {}) {
    super(message)
    this.name = 'EngineError'
    this.status = status
    this.code = message
    this.body = body
  }
}

export class EngineUnavailableError extends Error {
  constructor(message = 'Local engine is not available') {
    super(message)
    this.name = 'EngineUnavailableError'
  }
}

export function isTauri(): boolean {
  return typeof window !== 'undefined' && '__TAURI_INTERNALS__' in window
}

let cached: EngineInfo | null = null

export function resetEngineInfo(): void {
  cached = null
}

export async function getEngineInfo(): Promise<EngineInfo> {
  if (cached) return cached
  if (isTauri()) {
    cached = await invoke<EngineInfo>('engine_info')
    return cached
  }
  const env = import.meta.env as Record<string, string | undefined>
  const baseUrl = env.VITE_ASTONISH_ENGINE_URL
  const token = env.VITE_ASTONISH_ENGINE_TOKEN
  if (baseUrl && token) {
    cached = { baseUrl: baseUrl.replace(/\/$/, ''), token }
    return cached
  }
  throw new EngineUnavailableError()
}

/**
 * A request to the engine with its token. Unlike engineFetch it never throws
 * on an error status: the caller gets the engine's Response as is.
 */
export async function engineRequest(path: string, init: RequestInit = {}): Promise<Response> {
  const info = await getEngineInfo()
  const headers = new Headers(init.headers)
  headers.set('Authorization', `Bearer ${info.token}`)
  // JSON is the default only for string bodies: FormData, Blob and stream
  // bodies keep the Content-Type the browser derives (e.g. the multipart
  // boundary).
  if (typeof init.body === 'string' && !headers.has('Content-Type')) headers.set('Content-Type', 'application/json')
  return fetch(`${info.baseUrl}${path}`, { ...init, headers })
}

export async function engineFetch(path: string, init: RequestInit = {}): Promise<Response> {
  const res = await engineRequest(path, init)
  if (!res.ok) {
    let body: Record<string, unknown> = {}
    try {
      body = await res.json()
    } catch {
      /* non-JSON error */
    }
    const message = typeof body.error === 'string' ? body.error : `HTTP ${res.status}`
    throw new EngineError(res.status, message, body)
  }
  return res
}

const API = '/local/v1'

/** A file the engine saved into the Downloads folder. */
export interface SavedDownload {
  path: string
  name: string
}

/** Saves a downloaded file into the user's Downloads folder (never overwrites). */
export async function saveDownload(blob: Blob, name: string): Promise<SavedDownload> {
  const res = await engineFetch(`${API}/downloads?name=${encodeURIComponent(name)}`, { method: 'POST', body: blob })
  return res.json()
}

/** The engine's ws:// base URL and token (WebSocket routes take ?token=). */
export async function engineWsBase(): Promise<{ base: string; token: string }> {
  const info = await getEngineInfo()
  return { base: info.baseUrl.replace(/^http(s?):\/\//, 'ws$1://'), token: info.token }
}

export async function fetchHealth(): Promise<EngineHealth> {
  return (await engineFetch(`${API}/health`)).json()
}

export async function fetchConfigSummary(): Promise<ConfigSummary> {
  return (await engineFetch(`${API}/config/summary`)).json()
}

export async function listRepositories(): Promise<Repository[]> {
  const data = await (await engineFetch(`${API}/repositories`)).json()
  return data.repositories ?? []
}

export async function addRepository(path: string): Promise<AddRepositoryResult> {
  try {
    const repository: Repository = await (await engineFetch(`${API}/repositories`, {
      method: 'POST',
      body: JSON.stringify({ path }),
    })).json()
    return { status: 'added', repository }
  } catch (err) {
    if (err instanceof EngineError && err.status === 409 && err.body.repository) {
      return { status: 'duplicate', repository: err.body.repository as Repository }
    }
    throw err
  }
}

export async function removeRepository(id: string): Promise<void> {
  await engineFetch(`${API}/repositories/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

/** Typed CLI install error codes returned by POST /local/v1/cli/install. */
export const CliInstallError = {
  TargetIsFile: 'target_is_file',
  TargetIsForeignLink: 'target_is_foreign_link',
  TargetIsDirectory: 'target_is_directory',
  BundleNotInstalled: 'bundle_not_installed',
  Cancelled: 'cancelled',
  UnsupportedOs: 'unsupported_os',
} as const

export async function fetchCliStatus(): Promise<CliStatus> {
  return (await engineFetch(`${API}/cli/status`)).json()
}

/**
 * Links the astonish command to the bundled binary. Errors surface as
 * EngineError with code target_is_file / target_is_foreign_link /
 * target_is_directory / bundle_not_installed (409), cancelled (400) or
 * unsupported_os (501).
 */
export async function installCli(opts: { replace?: boolean } = {}): Promise<CliStatus> {
  return (await engineFetch(`${API}/cli/install`, {
    method: 'POST',
    body: JSON.stringify({ replace: !!opts.replace }),
  })).json()
}

/** A local Code session of a repository (mirrors engine SessionSummary). */
export interface LocalSession {
  id: string
  title: string
  updatedAt: string
  messageCount: number
  working: boolean
  readOnly: boolean
  /** Set when the session works in a managed workspace. */
  workspace?: LocalSessionWorkspace
}

/** A managed workspace: an isolated checkout on its own astonish/ws-* branch. */
export interface LocalSessionWorkspace {
  id: string
  path: string
  branch: string
  sourceBranch: string
  retained?: boolean
}

/** What a new workspace starts from (mirrors engine WorkspaceCopy). */
export const WorkspaceCopy = {
  Committed: 'committed',
  CurrentWork: 'current-work',
} as const
export type WorkspaceCopyId = typeof WorkspaceCopy[keyof typeof WorkspaceCopy]

/** Options of a new session. */
export interface CreateSessionOptions {
  /** Start in a new managed workspace. */
  workspace?: { copy: WorkspaceCopyId }
}

/** Steps of bringing a workspace back into its branch. */
export const ReintegrateStep = {
  Prepare: 'prepare',
  Finish: 'finish',
  StashPop: 'stash-pop',
} as const
export type ReintegrateStepId = typeof ReintegrateStep[keyof typeof ReintegrateStep]

/** Outcome phases of a reintegration step (mirrors backend.ReintegrationPhase). */
export const ReintegratePhase = {
  Ready: 'ready',
  WorkspaceConflicts: 'workspace-conflicts',
  PopConflicts: 'pop-conflicts',
  Done: 'done',
  NoChanges: 'no-changes',
} as const
export type ReintegratePhaseId = typeof ReintegratePhase[keyof typeof ReintegratePhase]

export interface Reintegration {
  phase: ReintegratePhaseId
  sourceBranch: string
  workspaceBranch: string
  sourceTip?: string
  conflicts?: string[]
  targetDirty?: string[]
  commitSha?: string
  subject?: string
  needsStash?: boolean
}

/** The source branch moved since Prepare; prepare again. */
export class ReintegrateSourceMovedError extends Error {
  constructor() {
    super('source_moved')
    this.name = 'ReintegrateSourceMovedError'
  }
}

/** Typed session error codes returned by the engine. */
export const LocalSessionError = {
  ReadOnly: 'read_only',
  Busy: 'busy',
} as const

/** Engine path of a repository's session (or its list when sid is empty). */
export function sessionPath(rid: string, sid = '', suffix = ''): string {
  let p = `${API}/repositories/${encodeURIComponent(rid)}/sessions`
  if (sid) p += `/${encodeURIComponent(sid)}`
  if (suffix) p += `/${suffix}`
  return p
}

export async function listSessions(rid: string): Promise<LocalSession[]> {
  const data = await (await engineFetch(sessionPath(rid))).json()
  return data.sessions ?? []
}

export async function createSession(rid: string, opts: CreateSessionOptions = {}): Promise<LocalSession> {
  const init: RequestInit = { method: 'POST' }
  if (opts.workspace) init.body = JSON.stringify({ workspace: { mode: 'independent', copy: opts.workspace.copy } })
  const data = await (await engineFetch(sessionPath(rid), init)).json()
  return data.session
}

/** Runs one reintegration step in the session's workspace. */
export async function reintegrate(
  rid: string, sid: string, step: ReintegrateStepId, body: { allowStash?: boolean; expectedSourceTip?: string } = {},
): Promise<Reintegration> {
  try {
    return await (await engineFetch(sessionPath(rid, sid, `reintegrate/${step}`), { method: 'POST', body: JSON.stringify(body) })).json()
  } catch (err) {
    if (err instanceof EngineError && err.status === 409 && err.code === 'source_moved') throw new ReintegrateSourceMovedError()
    throw err
  }
}

/** Answer of the handoff push: the pushed branch, its commit and whether uncommitted work was committed. */
export interface HandoffPushResult {
  branch: string
  head: string
  committed: boolean
}

/**
 * Commits the session folder's uncommitted work and pushes HEAD to `branch`
 * on origin with the user's own git. Errors surface as EngineError with the
 * engine's message (409 git/auth/detached/no origin, 400 invalid branch,
 * 423 read_only).
 */
export async function handoffPush(rid: string, sid: string, branch: string): Promise<HandoffPushResult> {
  return (await engineFetch(sessionPath(rid, sid, 'handoff/push'), { method: 'POST', body: JSON.stringify({ branch }) })).json()
}

/** Typed 409 codes of the handoff summary. */
export const HandoffSummaryCode = {
  NoModel: 'no_model',
  Empty: 'empty',
  Busy: 'busy',
} as const
export type HandoffSummaryCodeId = typeof HandoffSummaryCode[keyof typeof HandoffSummaryCode]

const HANDOFF_SUMMARY_TEXT: Record<HandoffSummaryCodeId, string> = {
  [HandoffSummaryCode.NoModel]: 'No model is configured for this session',
  [HandoffSummaryCode.Empty]: 'This session has no conversation yet',
  [HandoffSummaryCode.Busy]: 'Wait for the agent to finish',
}

/** A handoff summary the session could not write (its code says why). */
export class HandoffSummaryError extends Error {
  readonly code: HandoffSummaryCodeId
  constructor(code: HandoffSummaryCodeId) {
    super(HANDOFF_SUMMARY_TEXT[code])
    this.name = 'HandoffSummaryError'
    this.code = code
  }
}

function isSummaryCode(code: string): code is HandoffSummaryCodeId {
  return (Object.values(HandoffSummaryCode) as string[]).includes(code)
}

/** Has the session's own model write a handoff summary (redacted by the session). */
export async function handoffSummary(rid: string, sid: string, branch: string): Promise<string> {
  try {
    const data = await (await engineFetch(sessionPath(rid, sid, 'handoff-summary'), { method: 'POST', body: JSON.stringify({ branch }) })).json()
    return typeof data?.summary === 'string' ? data.summary : ''
  } catch (err) {
    if (err instanceof EngineError && err.status === 409 && isSummaryCode(err.code)) throw new HandoffSummaryError(err.code)
    throw err
  }
}

/** Renames a session; the title is trimmed by the engine. */
export async function renameSession(rid: string, sid: string, title: string): Promise<{ id: string; title: string }> {
  const data = await (await engineFetch(sessionPath(rid, sid), {
    method: 'PATCH',
    body: JSON.stringify({ title }),
  })).json()
  return data.session
}

/**
 * Deletes a session (and its managed workspace, like `astonish code`).
 * Errors: busy (409, a turn is running or the workspace is in use),
 * read_only (423, open elsewhere), 404 when unknown.
 */
export async function deleteSession(rid: string, sid: string): Promise<void> {
  await engineFetch(sessionPath(rid, sid), { method: 'DELETE' })
}

export async function sessionHistory(rid: string, sid: string): Promise<Array<Record<string, unknown>>> {
  const data = await (await engineFetch(sessionPath(rid, sid, 'history'))).json()
  return Array.isArray(data.messages) ? data.messages : []
}

export async function sessionStatus(rid: string, sid: string): Promise<{ running: boolean }> {
  const data = await (await engineFetch(sessionPath(rid, sid, 'status'))).json()
  return { running: !!data.running }
}

export async function stopSession(rid: string, sid: string): Promise<void> {
  await engineFetch(sessionPath(rid, sid, 'stop'), { method: 'POST' })
}

/** Number of sessions with a running turn (for the quit dialog). */
export async function activeSessions(): Promise<number> {
  const data = await (await engineFetch(`${API}/sessions/active`)).json()
  return typeof data.working === 'number' ? data.working : 0
}

export async function pickFolder(): Promise<string | null> {
  const selected = await open({ directory: true, multiple: false })
  return typeof selected === 'string' ? selected : null
}

export async function engineLogs(): Promise<string[]> {
  if (!isTauri()) return []
  try {
    return await invoke<string[]>('engine_logs')
  } catch {
    return []
  }
}

export async function restartEngine(): Promise<void> {
  resetEngineInfo()
  if (isTauri()) await invoke('restart_engine')
}

/** Tauri event emitted by the supervisor when a running engine exits. */
export const ENGINE_TERMINATED_EVENT = 'engine://terminated'

/**
 * Calls cb when the supervised engine exits unexpectedly. Returns an
 * unsubscribe function; a no-op outside Tauri.
 */
export async function onEngineTerminated(cb: (reason: string) => void): Promise<() => void> {
  if (!isTauri()) return () => {}
  return listen<string>(ENGINE_TERMINATED_EVENT, e => cb(typeof e.payload === 'string' ? e.payload : 'local engine exited'))
}

/**
 * True when err means the engine itself is unreachable (network failure)
 * rather than an HTTP error answer from a live engine.
 */
export function isEngineLost(err: unknown): boolean {
  return !(err instanceof EngineError) && err instanceof TypeError
}

/** A session's model for one mode. */
export interface SessionModelPin {
  provider: string
  model: string
}

/**
 * The model a session uses (or will use when it has no running child) for
 * `mode`. `modes` holds the session's own per-mode pins; a mode without one
 * uses the normal mode's model.
 */
export interface SessionModel {
  provider: string
  model: string
  configured: boolean
  mode?: string
  modes?: Record<string, SessionModelPin>
}

export async function getSessionModel(rid: string, sid: string, mode?: string): Promise<SessionModel> {
  const q = mode ? `?mode=${encodeURIComponent(mode)}` : ''
  return (await engineFetch(sessionPath(rid, sid, 'model') + q)).json()
}

/**
 * Switches the model of this session only, for `mode` (normal when omitted),
 * from its next turn. The configured default model is never changed.
 */
export async function setSessionModel(rid: string, sid: string, provider: string, model: string, mode?: string): Promise<SessionModel> {
  const body = mode ? { mode, provider, model } : { provider, model }
  return (await engineFetch(sessionPath(rid, sid, 'model'), { method: 'PUT', body: JSON.stringify(body) })).json()
}

export const PermissionScope = {
  AllFolders: 'all_folders',
  AllTools: 'all_tools',
  PlanFullAccess: 'plan_full_access',
} as const
export type PermissionScopeId = typeof PermissionScope[keyof typeof PermissionScope]

export const PermissionSource = {
  Current: 'current_approvals',
  Plan: 'plan_full_access',
  Session: 'session_all_folders',
  CLI: 'cli_override',
} as const

export interface SessionPermissions {
  allFolders: boolean
  allTools: boolean
  planFullAccess: boolean
  cliOverride: boolean
  source: string
}

export async function getSessionPermissions(rid: string, sid: string): Promise<SessionPermissions> {
  return (await engineFetch(sessionPath(rid, sid, 'permissions'))).json()
}

export async function setSessionPermission(rid: string, sid: string, scope: PermissionScopeId, allow: boolean): Promise<SessionPermissions> {
  return (await engineFetch(sessionPath(rid, sid, 'permissions'), { method: 'POST', body: JSON.stringify({ scope, allow }) })).json()
}
