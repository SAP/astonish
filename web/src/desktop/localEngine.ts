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

export async function engineFetch(path: string, init: RequestInit = {}): Promise<Response> {
  const info = await getEngineInfo()
  const headers = new Headers(init.headers)
  headers.set('Authorization', `Bearer ${info.token}`)
  if (init.body && !headers.has('Content-Type')) headers.set('Content-Type', 'application/json')
  const res = await fetch(`${info.baseUrl}${path}`, { ...init, headers })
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
