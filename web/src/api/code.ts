/**
 * Code Cloud API client.
 *
 * A Code Cloud session is a Studio chat session (app `astonish_cloud`) plus
 * an isolated sandbox container. These wrappers cover the session lifecycle,
 * preview port discovery and the session-scoped terminal WebSocket.
 */
import { getActiveTeam, teamFetch } from './teamContext'

/** Studio chat app name used for every Code Cloud turn and history fetch. */
export const CODE_CLOUD_APP = 'astonish_cloud'

const CODE_API = '/api/code/sessions'

export type CodeSessionStatus = 'starting' | 'running' | 'paused' | 'error' | 'gone'

export interface CodeSession {
  id: string
  title: string
  status: CodeSessionStatus
  createdAt: string
  updatedAt: string
  container?: string
  workspace?: string
  isRunning?: boolean
  error?: string
}

export interface CodeResumeResponse {
  session: CodeSession
  status: string
  bootstrap: 'ran' | 'absent' | 'failed'
}

export interface CodePort {
  port: number
  url: string
  previewUrl: string
}

export interface CodePortsResponse {
  status: string
  ports: CodePort[]
}

function sessionPath(id: string, suffix = ''): string {
  return `${CODE_API}/${encodeURIComponent(id)}${suffix}`
}

async function errorFrom(response: Response): Promise<Error> {
  let message = ''
  try {
    const text = await response.text()
    if (text) {
      try {
        const parsed = JSON.parse(text) as { error?: unknown }
        message = typeof parsed.error === 'string' ? parsed.error : text
      } catch {
        message = text
      }
    }
  } catch {
    // Body unreadable — fall back to the status text.
  }
  return new Error(message || response.statusText || `HTTP ${response.status}`)
}

async function json<T>(response: Response): Promise<T> {
  if (!response.ok) throw await errorFrom(response)
  return response.json() as Promise<T>
}

export async function listCodeSessions(): Promise<CodeSession[]> {
  const sessions = await json<CodeSession[] | null>(await teamFetch(CODE_API))
  return Array.isArray(sessions) ? sessions : []
}

export async function getCodeSession(id: string): Promise<CodeSession> {
  return json<CodeSession>(await teamFetch(sessionPath(id)))
}

export async function createCodeSession(title?: string): Promise<CodeSession> {
  return json<CodeSession>(await teamFetch(CODE_API, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(title ? { title } : {}),
  }))
}

export async function pauseCodeSession(id: string): Promise<CodeSession> {
  return json<CodeSession>(await teamFetch(sessionPath(id, '/pause'), { method: 'POST' }))
}

export async function resumeCodeSession(id: string): Promise<CodeResumeResponse> {
  return json<CodeResumeResponse>(await teamFetch(sessionPath(id, '/resume'), { method: 'POST' }))
}

export async function deleteCodeSession(id: string): Promise<void> {
  const response = await teamFetch(sessionPath(id), { method: 'DELETE' })
  if (!response.ok) throw await errorFrom(response)
}

export async function fetchCodePorts(id: string): Promise<CodePortsResponse> {
  const data = await json<CodePortsResponse>(await teamFetch(sessionPath(id, '/ports')))
  return { status: data?.status ?? '', ports: Array.isArray(data?.ports) ? data.ports : [] }
}

/** WebSocket URL for the session PTY (WebSocket cannot carry team headers). */
export function codeTerminalWsUrl(id: string): string {
  const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:'
  const team = getActiveTeam()
  const query = team ? `?${new URLSearchParams({ team }).toString()}` : ''
  return `${proto}//${window.location.host}${sessionPath(id, '/terminal')}${query}`
}

export interface CodeFileEntry {
  name: string
  path: string
  dir: boolean
  size: number
}

export interface CodeFileListing {
  path: string
  entries: CodeFileEntry[]
}

/** Lists one directory of the live container workspace ('' = workspace root). */
export async function listCodeFiles(id: string, path = ''): Promise<CodeFileListing> {
  const query = new URLSearchParams({ path }).toString()
  const data = await json<CodeFileListing>(await teamFetch(`${sessionPath(id, '/files')}?${query}`))
  return { path: data?.path ?? path, entries: Array.isArray(data?.entries) ? data.entries : [] }
}

/** Reads a workspace file as text (server caps the size). */
export async function readCodeFile(id: string, path: string): Promise<string> {
  const query = new URLSearchParams({ path }).toString()
  const response = await teamFetch(`${sessionPath(id, '/files/content')}?${query}`)
  if (!response.ok) throw await errorFrom(response)
  return response.text()
}

export interface CodeBrowserStatus {
  state: string
  view_available: boolean
  proxy_url: string
}

/** Container browser (KasmVNC) status — the existing per-session endpoint. */
export async function fetchCodeBrowserStatus(id: string): Promise<CodeBrowserStatus> {
  return json<CodeBrowserStatus>(await teamFetch(`/api/sessions/${encodeURIComponent(id)}/browser`))
}
