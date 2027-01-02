import { useCallback, useEffect, useRef, useState } from 'react'

import {
  connectChat,
  connectChatStream,
  fetchSessionHistory,
  fetchSessionStatus,
  stopChat,
  type ConnectChatParams,
} from '@/api/studioChat'
import type { AgentMessage, ChatMsg, ChatQuestionMessage, PlanMessage, PlanSnapshot, UserMessage } from '@/components/chat/chatTypes'
import { isPlanEvent, normalizePlanHistory, planFromSnapshot, reducePlanProgress, upsertPlanSnapshot } from '@/components/chat/planState'
import { interruptActiveDelegations, normalizeDelegationHistory, reduceDelegationProgress } from '@/components/chat/toolActivity'

/** Transcript-producing events that close a streaming text segment (mirrors Studio chat). */
const TEXT_BOUNDARY_EVENTS = new Set([
  'tool_call', 'tool_result', 'approval', 'auto_approved', 'retry',
  'system', 'error', 'error_info', 'done', 'new_session', 'subtask_progress', 'chat_question',
])

/** Normalizes a live or restored ask_user question (Studio's field shapes). */
function toQuestion(m: Record<string, unknown>): ChatQuestionMessage {
  return {
    type: 'chat_question',
    questionId: String(m.questionId || m.QuestionID || ''),
    kind: (m.kind || m.questionKind || m.QuestionKind || 'yesno') as ChatQuestionMessage['kind'],
    prompt: String(m.prompt || m.Prompt || ''),
    allow_custom_answer: m.allow_custom_answer as boolean | undefined,
    options: ((m.options || m.Options || []) as ChatQuestionMessage['options']),
  }
}

export function finalizeStreaming(messages: ChatMsg[]): ChatMsg[] {
  const last = messages[messages.length - 1]
  if (last?.type !== 'agent' || !(last as AgentMessage)._streaming) return messages
  return [...messages.slice(0, -1), { ...(last as AgentMessage), _streaming: false }]
}

/**
 * Pure reducer for one SSE event. Live streaming, reconnect and tests share it,
 * so the transcript has a single ordered source of truth.
 */
export function applyAgentEvent(messages: ChatMsg[], type: string, data: Record<string, unknown>): ChatMsg[] {
  if (type === 'text') {
    const chunk = typeof data.text === 'string' ? data.text : ''
    if (!chunk) return messages
    const last = messages[messages.length - 1]
    if (last?.type === 'agent' && (last as AgentMessage)._streaming) {
      return [...messages.slice(0, -1), { ...(last as AgentMessage), content: (last as AgentMessage).content + chunk }]
    }
    return [...messages, { type: 'agent', content: chunk, _streaming: true, invocationId: data.invocationId as string | undefined }]
  }
  const base = TEXT_BOUNDARY_EVENTS.has(type) ? finalizeStreaming(messages) : messages
  switch (type) {
    case 'tool_call':
      return [...base, { type: 'tool_call', toolName: data.name, toolArgs: data.args }]
    case 'tool_result':
      return [...base, { type: 'tool_result', toolName: data.name, toolResult: data.result }]
    case 'approval':
      return [...base, {
        type: 'approval',
        toolName: data.tool ?? data.name,
        options: data.options,
        ...(typeof data.kind === 'string' ? { kind: data.kind } : {}),
        ...(Array.isArray(data.paths) ? { paths: (data.paths as unknown[]).map(String) } : {}),
        ...(data.sub_agent === true ? { subAgent: true } : {}),
        ...(data.args && typeof data.args === 'object' && !Array.isArray(data.args) ? { args: data.args as Record<string, unknown> } : {}),
      }]
    case 'auto_approved':
      return [...base, { type: 'auto_approved', toolName: data.tool ?? data.name }]
    case 'retry':
      return [...base, { type: 'retry', attempt: data.attempt, maxRetries: data.maxRetries, reason: data.reason }]
    case 'system':
      return data.content ? [...base, { type: 'system', content: String(data.content) }] : base
    case 'error':
      return [...interruptActiveDelegations(base), { type: 'error', content: String(data.error || data.message || 'Unknown error') }]
    case 'error_info':
      return [...base, { type: 'error_info', title: data.title, reason: data.reason, suggestion: data.suggestion, originalError: data.originalError }]
    case 'chat_question':
      return [...base, toQuestion(data)]
    case 'subtask_progress':
      return isPlanEvent(data.event_type) ? reducePlanProgress(base, data) : reduceDelegationProgress(base, data)
    case 'plan':
    case 'plan_snapshot':
      // The local Code engine (desktop) emits plan snapshots as their own
      // events; Studio wraps them in subtask_progress. Same upsert either way.
      return data.snapshot ? upsertPlanSnapshot(base, data.snapshot as PlanSnapshot) : base
    case 'done':
      return interruptActiveDelegations(base)
    default:
      return base
  }
}

/**
 * Message types an agent transcript renders. Anything else (artifact receipts,
 * delegation records, images…) is dropped on restore: unknown types are hard
 * breaks for activity folding and would split one tool group into several.
 */
const TRANSCRIPT_TYPES = new Set<string>([
  'user', 'agent', 'tool_call', 'tool_result', 'plan', 'plan_snapshot', 'flow_output',
  'approval', 'auto_approved', 'retry', 'system', 'error', 'error_info', 'chat_question',
])

/** A restored authorization prompt, in the live approval event's shape. */
function approvalFromHistory(m: Record<string, unknown>): ChatMsg {
  const paths = m.approvalPaths ?? m.paths
  const args = m.approvalArgs ?? m.args
  return {
    type: 'approval',
    toolName: m.toolName ?? m.tool,
    options: m.approvalOptions ?? m.options ?? [],
    ...(typeof (m.approvalKind ?? m.kind) === 'string' ? { kind: String(m.approvalKind ?? m.kind) } : {}),
    ...(Array.isArray(paths) ? { paths: (paths as unknown[]).map(String) } : {}),
    ...(args && typeof args === 'object' && !Array.isArray(args) ? { args: args as Record<string, unknown> } : {}),
  } as ChatMsg
}

/** Maps restored session history into transcript messages (same shapes as live). */
export function historyToAgentMessages(history: Array<Record<string, unknown>>): ChatMsg[] {
  const mapped: ChatMsg[] = history.filter(m => TRANSCRIPT_TYPES.has(String(m.type))).map(m => {
    if ((m.type === 'plan' || m.type === 'plan_snapshot') && m.snapshot) return planFromSnapshot(m.snapshot as PlanSnapshot)
    if (m.type === 'plan') {
      return { type: 'plan', goal: String(m.goal || ''), steps: (m.steps as PlanMessage['steps']) ?? [] } as PlanMessage
    }
    if (m.type === 'flow_output') return { type: 'agent', content: String(m.content || '') }
    if (m.type === 'chat_question') return toQuestion(m)
    if (m.type === 'approval') return approvalFromHistory(m)
    return m as unknown as ChatMsg
  })
  return normalizePlanHistory(normalizeDelegationHistory(mapped))
}

/** Status poll interval while watching for server-started turns. */
export const AGENT_WATCH_POLL_MS = 2000

/** Request fields a mode hook may add to a turn. */
export type AgentRequestFlags = Pick<ConnectChatParams, 'planMode' | 'graphPlanMode' | 'approvedPlanExecution' | 'autoApprove' | 'systemContext' | 'pinnedToolGroups' | 'attachments' | 'modelMode' | 'provider' | 'model'>

export interface AgentPendingTurn<O> {
  text: string
  opts: O
}

export interface UseAgentChatOptions<O> {
  /** Session app name sent with turns and history reads (e.g. 'astonish_cloud'). */
  appName: string
  /** False while the session is still starting: the pending first turn waits. */
  ready?: boolean
  /**
   * Attach to turns the server starts (team runs): while not streaming, poll
   * the session status and attach when a runner appears; reload the history
   * once that stream ends.
   */
  watch?: boolean
  /** View only (role sessions): send and the turn actions do nothing. */
  readOnly?: boolean
  /** Called after every turn's `done` event. */
  onTurnDone?: () => void
  /** Maps the caller's send options to request flags (mode hooks). */
  requestFlags?: (opts: O) => AgentRequestFlags
  /** Non-consuming check for a first turn handed over by another view. */
  hasPendingTurn?: (sessionId: string) => boolean
  /** Takes (and clears) that first turn; it is sent once when ready. */
  takePendingTurn?: (sessionId: string) => AgentPendingTurn<O> | undefined
  /** Loads the persisted history (defaults to the Studio sessions API). */
  historyFetcher?: (sessionId: string, appName: string) => Promise<Array<Record<string, unknown>>>
  /**
   * Reloads the persisted history when it changes while no stream is open
   * (e.g. the team run's updatedAt: messages the server persisted without a
   * live runner, like a delivery summary).
   */
  reloadKey?: string
  /** Where turns, streams, status, stop and history go (defaults to the Studio APIs). */
  transport?: AgentChatTransport
}

/** Callbacks of a re-attached stream. */
export interface AgentChatAttachParams {
  sessionId: string
  onEvent: (type: string, data: Record<string, unknown>) => void
  onError?: (err: Error) => void
  onDone?: () => void
}

/** The session API the chat drives: Studio's by default, the desktop engine's locally. */
export interface AgentChatTransport {
  connect: (p: ConnectChatParams) => AbortController
  attach: (p: AgentChatAttachParams) => AbortController
  status: (sessionId: string) => Promise<{ running: boolean }>
  stop: (sessionId: string) => Promise<void>
  history: (sessionId: string, appName: string) => Promise<Array<Record<string, unknown>>>
}

export interface AgentChat<O> {
  messages: ChatMsg[]
  isStreaming: boolean
  loading: boolean
  error: string | null
  lastUserText: string | null
  send: (text: string, opts: O) => void
  stop: () => void
  /** Marks an ask_user question answered and sends the answer as a user turn. */
  answerQuestion: (questionId: string, answer: string, opts: O) => void
}

const defaultHistory = async (sessionId: string, appName: string) =>
  ((await fetchSessionHistory(sessionId, appName)).messages || []) as unknown as Array<Record<string, unknown>>

/** The Studio sessions API (Studio, Bots and Code Cloud). */
export const studioTransport: AgentChatTransport = {
  connect: p => connectChat(p),
  attach: p => connectChatStream(p),
  status: id => fetchSessionStatus(id),
  stop: id => stopChat(id),
  history: defaultHistory,
}

const transportOf = (o: { transport?: AgentChatTransport }): AgentChatTransport => o.transport ?? studioTransport

/**
 * One agent session's transcript: history restore, live SSE, re-attach to an
 * active runner, server-started turn watching, and stream generations so a
 * late callback of a replaced stream is ignored.
 */
export default function useAgentChat<O>(sessionId: string, options: UseAgentChatOptions<O>): AgentChat<O> {
  const { appName } = options
  const ready = options.ready !== false
  const watch = !!options.watch
  const readOnly = !!options.readOnly
  const [messages, setMessages] = useState<ChatMsg[]>([])
  const [isStreaming, setIsStreaming] = useState(false)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [lastUserText, setLastUserText] = useState<string | null>(null)
  const controllerRef = useRef<AbortController | null>(null)
  const streamingRef = useRef(false)
  useEffect(() => { streamingRef.current = isStreaming }, [isStreaming])
  // Bumped when a watched (server-started) stream ends: history reloads.
  const [reloadSignal, setReloadSignal] = useState(0)
  const watchedRef = useRef(false)
  // Hooks are read through a ref so callers may pass inline functions.
  const optsRef = useRef(options)
  useEffect(() => { optsRef.current = options })
  const loadHistory = useCallback((id: string) => (optsRef.current.historyFetcher ?? transportOf(optsRef.current).history)(id, appName), [appName])

  const onEvent = useCallback((type: string, data: Record<string, unknown>) => {
    setMessages(prev => applyAgentEvent(prev, type, data))
    if (type === 'done') {
      setIsStreaming(false)
      optsRef.current.onTurnDone?.()
    }
  }, [])

  // Each stream gets a generation; callbacks of a stream that was replaced
  // (aborted, then a new send or watch attach) are ignored, so a late
  // onDone never clears the live stream's controller or transcript.
  const genRef = useRef(0)
  const finishGen = useCallback((gen: number) => {
    if (gen !== genRef.current) return
    setIsStreaming(false)
    setMessages(finalizeStreaming)
    controllerRef.current = null
    if (watchedRef.current) {
      watchedRef.current = false
      setReloadSignal(n => n + 1)
    }
  }, [])
  const failGen = useCallback((gen: number, err: Error) => {
    if (gen !== genRef.current) return
    setError(err.message)
    setMessages(prev => [...finalizeStreaming(prev), { type: 'error', content: err.message }])
    finishGen(gen)
  }, [finishGen])
  /** Starts a new stream generation and returns its callbacks. */
  const nextStream = useCallback(() => {
    const gen = ++genRef.current
    return { onDone: () => finishGen(gen), onError: (err: Error) => failGen(gen, err) }
  }, [finishGen, failGen])
  const finish = useCallback(() => finishGen(genRef.current), [finishGen])

  const send = useCallback((text: string, opts: O) => {
    const message = text.trim()
    const flags = optsRef.current.requestFlags?.(opts) ?? {}
    const images = flags.attachments ?? []
    if ((!message && images.length === 0) || readOnly || !sessionId) return
    controllerRef.current?.abort()
    setError(null)
    setLastUserText(message)
    const user: UserMessage = { type: 'user', content: message }
    if (images.length > 0) {
      user.attachments = images.map(a => ({ filename: a.filename, mimeType: a.mimeType, size: Math.floor(a.data.length * 3 / 4), data: a.data }))
    }
    setMessages(prev => [...finalizeStreaming(prev), user])
    setIsStreaming(true)
    const cb = nextStream()
    controllerRef.current = transportOf(optsRef.current).connect({
      sessionId,
      message,
      appName,
      ...flags,
      onEvent,
      onError: cb.onError,
      onDone: cb.onDone,
    })
  }, [sessionId, appName, readOnly, onEvent, nextStream])

  // Load history, re-attach to an active runner, then send the pending first turn once.
  useEffect(() => {
    let cancelled = false
    setMessages([])
    setLoading(true)
    setError(null)
    if (!sessionId) {
      setLoading(false)
      return () => { cancelled = true }
    }
    const run = async () => {
      if (optsRef.current.hasPendingTurn?.(sessionId)) {
        // The first turn is sent by the effect below once the session is ready.
        setLoading(false)
        return
      }
      try {
        const history = await loadHistory(sessionId)
        if (cancelled) return
        setMessages(historyToAgentMessages(history))
      } catch {
        // A brand-new session has no history yet.
      }
      try {
        const t = transportOf(optsRef.current)
        const status = await t.status(sessionId)
        if (cancelled || !status.running) return
        setIsStreaming(true)
        const cb = nextStream()
        controllerRef.current = t.attach({ sessionId, onEvent, onError: cb.onError, onDone: cb.onDone })
      } catch {
        // Status is best-effort.
      } finally {
        if (!cancelled) setLoading(false)
      }
    }
    void run()
    return () => {
      cancelled = true
      // A generation counter, not a DOM ref: bumping it invalidates this
      // session's stream callbacks.
      // eslint-disable-next-line react-hooks/exhaustive-deps
      genRef.current++
      controllerRef.current?.abort()
      controllerRef.current = null
    }
    // Re-run only when the session changes.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sessionId])

  // A watched stream ended: reload the persisted history (the same source
  // a page reload would show).
  useEffect(() => {
    if (!reloadSignal || !sessionId) return
    let cancelled = false
    loadHistory(sessionId)
      .then(history => { if (!cancelled) setMessages(historyToAgentMessages(history)) })
      .catch(() => { /* keep the live transcript */ })
    return () => { cancelled = true }
  }, [reloadSignal, sessionId, loadHistory])

  // The caller's reload key changed: reload unless a stream is open (the
  // stream's own end reloads or carries the messages).
  const reloadKey = options.reloadKey
  const firstKeyRef = useRef(true)
  useEffect(() => {
    if (firstKeyRef.current) { firstKeyRef.current = false; return }
    if (!reloadKey || !sessionId || streamingRef.current || controllerRef.current) return
    let cancelled = false
    loadHistory(sessionId)
      .then(history => { if (!cancelled && !streamingRef.current && !controllerRef.current) setMessages(historyToAgentMessages(history)) })
      .catch(() => { /* keep the transcript */ })
    return () => { cancelled = true }
  }, [reloadKey, sessionId, loadHistory])

  // Watch for server-started turns and attach to them live.
  useEffect(() => {
    if (!watch || !sessionId) return
    let cancelled = false
    const tick = async () => {
      if (streamingRef.current || controllerRef.current) return
      try {
        const t = transportOf(optsRef.current)
        const status = await t.status(sessionId)
        if (cancelled || !status.running || streamingRef.current || controllerRef.current) return
        watchedRef.current = true
        streamingRef.current = true
        setIsStreaming(true)
        const cb = nextStream()
        controllerRef.current = t.attach({ sessionId, onEvent, onError: cb.onError, onDone: cb.onDone })
      } catch {
        // Best-effort: the next tick retries.
      }
    }
    const timer = window.setInterval(() => { void tick() }, AGENT_WATCH_POLL_MS)
    return () => { cancelled = true; window.clearInterval(timer) }
  }, [watch, sessionId, onEvent, nextStream])

  // Send the pending first turn exactly once, when the session is ready.
  useEffect(() => {
    if (!ready || readOnly || !sessionId) return
    const pending = optsRef.current.takePendingTurn?.(sessionId)
    if (pending) send(pending.text, pending.opts)
  }, [sessionId, ready, readOnly, send])

  const stop = useCallback(() => {
    if (readOnly) return
    void transportOf(optsRef.current).stop(sessionId)
    controllerRef.current?.abort()
    finish()
    // The aborted stream's own onDone (if it still fires) is now stale.
    genRef.current++
  }, [sessionId, readOnly, finish])

  // An ask_user answer is an ordinary user turn (same as Studio chat); the
  // question is marked answered first so the picker unmounts immediately.
  const answerQuestion = useCallback((questionId: string, answer: string, opts: O) => {
    setMessages(prev => prev.map(m => (m.type === 'chat_question' && (m as ChatQuestionMessage).questionId === questionId
      ? { ...(m as ChatQuestionMessage), answered: true, answer } : m)))
    send(answer, opts)
  }, [send])

  return { messages, isStreaming, loading, error, lastUserText, send, stop, answerQuestion }
}
