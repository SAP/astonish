/**
 * API client for Studio Chat
 */

import { teamFetch } from './teamContext'

const API_BASE = '/api/studio'

// --- Types ---

export interface ChatSession {
  id: string
  title: string
  createdAt: string
  updatedAt: string
  messageCount: number
}

export interface SessionHistory {
  id: string
  title: string
  messages: ChatMessage[]
}

export interface ChatMessage {
  role: string
  content: string
  invocationId?: string
  tool_calls?: ToolCall[]
  tool_results?: ToolResult[]
  [key: string]: unknown
}

export interface ToolCall {
  id: string
  name: string
  args: Record<string, unknown>
}

export interface ToolResult {
  tool_call_id: string
  content: string
}

export type SSEEventCallback = (eventType: string, data: Record<string, unknown>) => void
export type ErrorCallback = (error: Error) => void
export type DoneCallback = () => void

export interface AttachmentPayload {
  filename: string
  mimeType: string
  data: string  // base64-encoded content (no data-url prefix)
}


export interface SessionModelStatus {
  pinnedProvider: string
  pinnedModel: string
  effectiveProvider: string
  effectiveModel: string
  credentialsAvailable: boolean
  availableProviders: string[]
  /** Per-mode pins (plan/factory; normal mirrors pinnedProvider/pinnedModel). */
  modes?: Record<string, { pinnedProvider: string; pinnedModel: string }>
}

export interface ConnectChatParams {
  approvedPlanExecution?: boolean
  sessionId?: string
  message?: string
  attachments?: AttachmentPayload[]
  systemContext?: string
  planMode?: boolean
  /** Graph-Optimized Plan mode (Code Cloud only). Suppresses planMode. */
  graphPlanMode?: boolean
  /** Session app name, e.g. 'astonish_cloud'. Omitted for regular Studio chat. */
  appName?: string
  pinnedToolGroups?: string[]
  autoApprove?: boolean
  provider?: string
  model?: string
  /** Code mode the turn runs in (normal|plan|factory); selects that mode's model pin. */
  modelMode?: string
  memoryScope?: 'personal' | 'team'
  debug?: boolean
  onEvent: SSEEventCallback
  onError?: ErrorCallback
  onDone?: DoneCallback
}

// --- API Functions ---

export async function fetchSessions(): Promise<ChatSession[]> {
  const response = await teamFetch(`${API_BASE}/sessions`)
  if (!response.ok) {
    throw new Error(`Failed to fetch sessions: ${response.statusText}`)
  }
  return response.json()
}

export async function fetchSessionHistory(id: string, app?: string): Promise<SessionHistory> {
  const query = app ? `?${new URLSearchParams({ app }).toString()}` : ''
  const response = await teamFetch(`${API_BASE}/sessions/${encodeURIComponent(id)}${query}`)
  if (!response.ok) {
    throw new Error(`Failed to fetch session: ${response.statusText}`)
  }
  return response.json()
}

export async function deleteSession(id: string): Promise<void> {
  const response = await teamFetch(`${API_BASE}/sessions/${encodeURIComponent(id)}`, {
    method: 'DELETE',
  })
  if (!response.ok) {
    throw new Error(`Failed to delete session: ${response.statusText}`)
  }
}

export type CacheHitStatus = 'hit' | 'miss' | 'unknown'

export interface CacheDiagnosticUsage {
  reported: boolean
  cacheReported: boolean
  promptTokens: number
  cachedTokens: number
  candidateTokens: number
  thoughtTokens: number
  toolUseTokens: number
  totalTokens: number
}

export type CacheDiagnosticKind = 'preparation' | 'provider'
export type CacheDiagnosticStatus = 'succeeded' | 'failed'

export interface CacheDiagnosticRound {
  invocationId: string
  kind: CacheDiagnosticKind
  stage: string
  status: CacheDiagnosticStatus
  call: number
  stream: boolean
  provider?: string
  model?: string
  captureLevel: string
  inputHash: string
  stablePrefixElements: number
  stablePrefixBytes: number
  firstDivergence?: string
  startedAt: string
  timeToFirstResponse: number
  duration: number
  responseCount: number
  usage: CacheDiagnosticUsage
  payload?: Record<string, unknown>
  payloadOriginalBytes: number
  payloadCapturedBytes: number
  payloadTruncated: boolean
  binaryElisions: number
  error?: string
}

export interface CacheDiagnosticsResponse {
  sessionId: string
  invocationId: string
  rounds: CacheDiagnosticRound[]
}

export interface KnowledgeDebugResult {
  path: string
  score: number
  category: string
  id?: string
  scope?: string
  created_by?: string
  created_at?: string
  session_id?: string
}

export interface KnowledgeDebugSnapshot {
  text: string
  snippets: Array<KnowledgeDebugResult & { snippet: string }> | null
  capture_bytes: number
  original_bytes: number
  truncated: boolean
  redacted: boolean
}

export type KnowledgeDebugCapture =
  | { version: 1; invocation_id: string; dispatched: boolean; capture_status: 'captured'; snapshot: KnowledgeDebugSnapshot }
  | { version: 1; invocation_id: string; dispatched: boolean; capture_status: 'disabled'; snapshot?: never }
  | { version?: undefined; invocation_id?: string; dispatched?: undefined; capture_status?: 'unavailable'; snapshot?: never }

export interface KnowledgeDebugResponse {
  sessionId: string
  invocationId: string
  knowledge: (KnowledgeDebugCapture & {
    type: string
    query: string
    bm25_query_len: number
    results: KnowledgeDebugResult[]
    result_count: number
    estimated_tokens: number
    token_count_is_estimate?: boolean
  }) | null
  tools: {
    query: string
    results: Array<{ name: string; group: string; score: number }>
    result_count: number
  } | null
}

export interface SubtaskEventItem {
  batch_id?: string
  task_id?: string
  child_session_id?: string
  attempt?: number
  call_id?: string
  sequence?: number
  type: string
  tool_name?: string
  tool_args?: unknown
  tool_result?: unknown
  text?: string
}

export async function fetchCacheDiagnostics(sessionId: string, invocationId: string): Promise<CacheDiagnosticsResponse> {
  const params = new URLSearchParams({ invocationId })
  const response = await teamFetch(`${API_BASE}/sessions/${encodeURIComponent(sessionId)}/cache-diagnostics?${params}`)
  if (!response.ok) {
    const detail = await response.text()
    throw new Error(detail || `Failed to fetch cache diagnostics: ${response.statusText}`)
  }
  return response.json()
}

export async function fetchKnowledgeDebug(sessionId: string, invocationId: string): Promise<KnowledgeDebugResponse> {
  const params = new URLSearchParams({ invocationId })
  const response = await teamFetch(`${API_BASE}/sessions/${encodeURIComponent(sessionId)}/knowledge-debug?${params}`)
  if (!response.ok) {
    const detail = await response.text()
    throw new Error(detail || `Failed to fetch knowledge debug: ${response.statusText}`)
  }
  return response.json()
}

export interface SubtaskSelector {
  child_session_id?: string
  batch_id?: string
  task_id?: string
  attempt?: number
  task_name?: string
}

export class SubtaskDetailError extends Error {
  constructor(message: string, public status: number) { super(message) }
}

export async function fetchSubtaskEvents(sessionId: string, selector: SubtaskSelector | string, signal?: AbortSignal): Promise<SubtaskEventItem[]> {
  const fields = typeof selector === 'string' ? { task_name: selector } : selector
  const params = new URLSearchParams()
  Object.entries(fields).forEach(([key, value]) => { if (value != null) params.set(key, String(value)) })
  const response = await teamFetch(`${API_BASE}/sessions/${encodeURIComponent(sessionId)}/subtask-events?${params}`, { signal })
  if (!response.ok) throw new SubtaskDetailError(response.status === 409 ? 'Ambiguous task identity. Choose a specific attempt.' : `Unable to load execution detail (${response.status})`, response.status)
  const data = await response.json()
  if (!Array.isArray(data.events)) throw new SubtaskDetailError('Invalid execution detail response', 502)
  return data.events
}

export interface SSEFrame {
  event: string
  id: string
  data: string
}

// All three chat transports share framing and reader ownership. Callers retain
// JSON validation and durable cursor policy; an incomplete EOF frame is discarded.
export async function readSSEStream(body: ReadableStream<Uint8Array>, signal: AbortSignal, onFrame: (frame: SSEFrame) => void): Promise<void> {
  const reader = body.getReader()
  const decoder = new TextDecoder()
  let buffer = ''
  let event = 'message', id = ''
  let data: string[] = []
  const cancel = () => { void reader.cancel().catch(() => {}) }
  signal.addEventListener('abort', cancel, { once: true })
  const line = (text: string) => {
    if (text === '') {
      const frame = { event, id, data: data.join('\n') }
      const hasData = data.length > 0
      event = 'message'; id = ''; data = []
      if (hasData && !signal.aborted) onFrame(frame)
      return
    }
    if (text.startsWith(':')) return
    const colon = text.indexOf(':')
    const key = colon < 0 ? text : text.slice(0, colon)
    const value = colon < 0 ? '' : text.slice(colon + 1).replace(/^ /, '')
    if (key === 'event') event = value || 'message'
    else if (key === 'id' && !value.includes('\0')) id = value
    else if (key === 'data') data.push(value)
  }
  const consume = (eof: boolean) => {
    let start = 0
    for (let i = 0; i < buffer.length; i++) {
      if (buffer[i] !== '\n' && buffer[i] !== '\r') continue
      if (buffer[i] === '\r' && i === buffer.length - 1 && !eof) break
      line(buffer.slice(start, i))
      if (buffer[i] === '\r' && buffer[i + 1] === '\n') i++
      start = i + 1
      if (signal.aborted) break
    }
    buffer = buffer.slice(start)
  }
  try {
    while (!signal.aborted) {
      const { value, done } = await reader.read()
      if (signal.aborted) break
      buffer += done ? decoder.decode() : decoder.decode(value, { stream: true })
      consume(done)
      if (done) break
    }
  } finally {
    signal.removeEventListener('abort', cancel)
    await reader.cancel().catch(() => {})
    reader.releaseLock()
  }
}

function dispatchChatFrame(frame: SSEFrame, onEvent: SSEEventCallback): void {
  let data: Record<string, unknown>
  try {
    data = JSON.parse(frame.data)
  } catch {
    console.error('Failed to parse SSE data')
    return
  }
  onEvent(frame.event, data)
}

export function connectChat({ sessionId, message, approvedPlanExecution, attachments, systemContext, planMode, graphPlanMode, appName, pinnedToolGroups, autoApprove, provider, model, modelMode, memoryScope, debug, onEvent, onError, onDone }: ConnectChatParams): AbortController {
  const controller = new AbortController()

  const run = async () => {
    try {
      const body: Record<string, unknown> = {
        sessionId: sessionId || '',
        message: message || '',
        autoApprove: !!autoApprove,
        ...(approvedPlanExecution ? { approvedPlanExecution: true } : {}),
        ...(provider ? { provider } : {}),
        ...(model ? { model } : {}),
        ...(modelMode ? { modelMode } : {}),
        ...(memoryScope ? { memoryScope } : {}),
        ...(debug ? { debug: true } : {}),
      }
      if (attachments && attachments.length > 0) {
        body.attachments = attachments
      }
      if (systemContext) {
        body.systemContext = systemContext
      }
      if (appName) {
        body.appName = appName
      }
      if (graphPlanMode) {
        body.graphPlanMode = true
      } else if (planMode) {
        body.planMode = true
      }
      if (pinnedToolGroups && pinnedToolGroups.length > 0) {
        body.pinnedToolGroups = pinnedToolGroups
      }
      const response = await teamFetch(`${API_BASE}/chat`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        signal: controller.signal,
        body: JSON.stringify(body),
      })

      if (!response.ok) {
        const text = await response.text()
        throw new Error(text || `HTTP ${response.status}`)
      }

      if (!response.body) throw new Error('Chat stream unavailable')
      await readSSEStream(response.body, controller.signal, frame => dispatchChatFrame(frame, onEvent))

      if (onDone) onDone()
    } catch (err) {
      if (err instanceof Error && err.name === 'AbortError') {
        if (onDone) onDone()
      } else {
        if (onError) onError(err instanceof Error ? err : new Error(String(err)))
      }
    }
  }

  run()
  return controller
}

export async function stopChat(sessionId: string): Promise<void> {
  try {
    await teamFetch(`${API_BASE}/sessions/${encodeURIComponent(sessionId)}/stop`, {
      method: 'POST',
    })
  } catch (err) {
    console.warn('Failed to stop chat:', err)
  }
}

/**
 * Check if a session has an active background runner.
 */
export async function fetchSessionStatus(sessionId: string): Promise<{ sessionId: string; running: boolean; eventCount?: number }> {
  const response = await teamFetch(`${API_BASE}/sessions/${encodeURIComponent(sessionId)}/status`)
  if (!response.ok) {
    throw new Error(`Failed to fetch session status: ${response.statusText}`)
  }
  return response.json()
}

/**
 * Reconnect to an active background chat runner via SSE.
 * Returns an AbortController that can be used to disconnect (without stopping the runner).
 */
export function connectChatStream({ sessionId, onEvent, onError, onDone }: {
  sessionId: string
  onEvent: SSEEventCallback
  onError?: ErrorCallback
  onDone?: DoneCallback
}): AbortController {
  const controller = new AbortController()

  const run = async () => {
    try {
      const response = await teamFetch(`${API_BASE}/sessions/${encodeURIComponent(sessionId)}/stream`, {
        method: 'GET',
        signal: controller.signal,
      })

      if (!response.ok) {
        const text = await response.text()
        throw new Error(text || `HTTP ${response.status}`)
      }

      if (!response.body) throw new Error('Chat stream unavailable')
      await readSSEStream(response.body, controller.signal, frame => dispatchChatFrame(frame, onEvent))

      if (onDone) onDone()
    } catch (err) {
      if (err instanceof Error && err.name === 'AbortError') {
        if (onDone) onDone()
      } else {
        if (onError) onError(err instanceof Error ? err : new Error(String(err)))
      }
    }
  }

  run()
  return controller
}

// --- Artifact APIs ---

/** Fetch the raw text content of a file artifact for the in-browser viewer. */
export async function fetchArtifactContent(path: string, sessionId?: string): Promise<string> {
  let url = `${API_BASE}/artifacts/content?path=${encodeURIComponent(path)}`
  if (sessionId) url += `&session=${encodeURIComponent(sessionId)}`
  const resp = await teamFetch(url)
  if (!resp.ok) throw new Error(`Failed to fetch artifact content: ${resp.status}`)
  return resp.text()
}

/**
 * Fetch a binary artifact (e.g. MP4) via the download endpoint.
 * Uses teamFetch so X-Astonish-Team / CSRF headers are applied — a bare
 * `<video src={downloadUrl}>` cannot send those headers.
 */
export async function fetchArtifactBlob(path: string, sessionId?: string): Promise<Blob> {
  let url = `${API_BASE}/artifacts?path=${encodeURIComponent(path)}`
  if (sessionId) url += `&session=${encodeURIComponent(sessionId)}`
  const resp = await teamFetch(url)
  if (!resp.ok) throw new Error(`Failed to fetch artifact: ${resp.status}`)
  return resp.blob()
}

/** Fetch a PDF export with the same auth/team context as other artifact reads. */
export async function fetchArtifactPDFBlob(path: string, sessionId?: string): Promise<Blob> {
  const resp = await teamFetch(getArtifactPDFUrl(path, sessionId))
  if (!resp.ok) throw new Error(`PDF generation failed: ${resp.status}`)
  return resp.blob()
}

/** Get the download URL for a raw file artifact. */
export function getArtifactDownloadUrl(path: string, sessionId?: string): string {
  let url = `${API_BASE}/artifacts?path=${encodeURIComponent(path)}`
  if (sessionId) url += `&session=${encodeURIComponent(sessionId)}`
  return url
}

/** Get the download URL for a markdown artifact converted to PDF by the backend. */
export function getArtifactPDFUrl(path: string, sessionId?: string): string {
  let url = `${API_BASE}/artifacts/pdf?path=${encodeURIComponent(path)}`
  if (sessionId) url += `&session=${encodeURIComponent(sessionId)}`
  return url
}

// --- Network Denial APIs ---

export interface NetworkDenial {
  chunk_id?: string
  host: string
  port: number
  binary?: string
  rationale?: string
  security_notes?: string
  broader_pattern?: string
}

export interface NetworkDenialsResponse {
  denials: NetworkDenial[]
  sandbox_name: string
  error?: string
}

/** Fetch pending network denials for a session's sandbox. */
export async function fetchNetworkDenials(sessionId: string): Promise<NetworkDenialsResponse> {
  const resp = await teamFetch(`${API_BASE}/sessions/${encodeURIComponent(sessionId)}/network-denials`)
  if (!resp.ok) throw new Error(`Failed to fetch network denials: ${resp.status}`)
  return resp.json()
}

/** Approve a specific network denial (exact host:port). */
export async function approveNetworkGrant(sessionId: string, chunkId: string, sandboxName: string): Promise<void> {
  const resp = await teamFetch(`${API_BASE}/sessions/${encodeURIComponent(sessionId)}/network-grants/approve`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ chunk_id: chunkId, sandbox_name: sandboxName }),
  })
  if (!resp.ok) throw new Error(`Failed to approve network grant: ${resp.status}`)
}

/** Approve a broader pattern (e.g., **.cloud.sap:443). */
export async function approveNetworkGrantBroader(sessionId: string, host: string, port: number, sandboxName: string): Promise<void> {
  const resp = await teamFetch(`${API_BASE}/sessions/${encodeURIComponent(sessionId)}/network-grants/approve-broader`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ host, port, sandbox_name: sandboxName }),
  })
  if (!resp.ok) throw new Error(`Failed to approve broader network grant: ${resp.status}`)
}

/** Deny a network access request. */
export async function denyNetworkGrant(sessionId: string, chunkId: string, sandboxName: string, reason?: string): Promise<void> {
  const resp = await teamFetch(`${API_BASE}/sessions/${encodeURIComponent(sessionId)}/network-grants/deny`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ chunk_id: chunkId, sandbox_name: sandboxName, reason: reason || '' }),
  })
  if (!resp.ok) throw new Error(`Failed to deny network grant: ${resp.status}`)
}

/** Fetch the model status for a session. */
export async function fetchSessionModelStatus(sessionId: string, mode?: string): Promise<SessionModelStatus> {
  const query = mode ? `?mode=${encodeURIComponent(mode)}` : ''
  const response = await teamFetch(`${API_BASE}/sessions/${encodeURIComponent(sessionId)}/model-status${query}`)
  if (!response.ok) {
    throw new Error(`Failed to fetch session model status: ${response.statusText}`)
  }
  return response.json()
}

/** Update the pinned model for a session. */
export async function patchSessionModel(sessionId: string, provider: string, model: string, mode?: string): Promise<SessionModelStatus> {
  const response = await teamFetch(`${API_BASE}/sessions/${encodeURIComponent(sessionId)}/model`, {
    method: 'PATCH',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(mode ? { provider, model, mode } : { provider, model }),
  })
  if (!response.ok) {
    throw new Error(`Failed to patch session model: ${response.statusText}`)
  }
  return response.json()
}

/** Fetch available provider names (session-less, uses effective config). */
export async function fetchAvailableProviders(): Promise<string[]> {
  const response = await teamFetch('/api/settings/providers/effective')
  if (!response.ok) return []
  const data = await response.json()
  return Object.keys(data.providers || {}).sort()
}
