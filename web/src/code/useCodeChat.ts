import { useCallback, useEffect, useRef, useState } from 'react'

import { CODE_CLOUD_APP } from '@/api/code'
import {
  connectChat,
  connectChatStream,
  fetchSessionHistory,
  fetchSessionStatus,
  stopChat,
} from '@/api/studioChat'
import type { AgentMessage, ChatMsg, ChatQuestionMessage, PlanMessage, PlanSnapshot } from '@/components/chat/chatTypes'
import { isPlanEvent, normalizePlanHistory, planFromSnapshot, reducePlanProgress } from '@/components/chat/planState'
import { interruptActiveDelegations, normalizeDelegationHistory, reduceDelegationProgress } from '@/components/chat/toolActivity'
import { CodeMode, modeRequestFlags, type CodeModeId } from './codeModes'
import { hasPendingTurn, takePendingTurn } from './pendingTurn'

/** Same text the `astonish code` TUI sends when a plan is approved. */
export const PLAN_APPROVAL_MESSAGE = 'I approve this plan. Please start implementing it now, phase by phase.'

/** Transcript-producing events that close a streaming text segment (mirrors Studio chat). */
const CODE_TEXT_BOUNDARY_EVENTS = new Set([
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

function finalizeStreaming(messages: ChatMsg[]): ChatMsg[] {
  const last = messages[messages.length - 1]
  if (last?.type !== 'agent' || !(last as AgentMessage)._streaming) return messages
  return [...messages.slice(0, -1), { ...(last as AgentMessage), _streaming: false }]
}

/**
 * Pure reducer for one SSE event. Live streaming, reconnect and tests share it,
 * so the transcript has a single ordered source of truth.
 */
export function applyCodeEvent(messages: ChatMsg[], type: string, data: Record<string, unknown>): ChatMsg[] {
  if (type === 'text') {
    const chunk = typeof data.text === 'string' ? data.text : ''
    if (!chunk) return messages
    const last = messages[messages.length - 1]
    if (last?.type === 'agent' && (last as AgentMessage)._streaming) {
      return [...messages.slice(0, -1), { ...(last as AgentMessage), content: (last as AgentMessage).content + chunk }]
    }
    return [...messages, { type: 'agent', content: chunk, _streaming: true, invocationId: data.invocationId as string | undefined }]
  }
  const base = CODE_TEXT_BOUNDARY_EVENTS.has(type) ? finalizeStreaming(messages) : messages
  switch (type) {
    case 'tool_call':
      return [...base, { type: 'tool_call', toolName: data.name, toolArgs: data.args }]
    case 'tool_result':
      return [...base, { type: 'tool_result', toolName: data.name, toolResult: data.result }]
    case 'approval':
      return [...base, { type: 'approval', toolName: data.tool ?? data.name, options: data.options }]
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
    case 'done':
      return interruptActiveDelegations(base)
    default:
      return base
  }
}

/**
 * Message types the Code transcript renders. Anything else (artifact receipts,
 * delegation records, images…) is dropped on restore: unknown types are hard
 * breaks for activity folding and would split one tool group into several.
 */
const CODE_TRANSCRIPT_TYPES = new Set<string>([
  'user', 'agent', 'tool_call', 'tool_result', 'plan', 'plan_snapshot', 'flow_output',
  'approval', 'auto_approved', 'retry', 'system', 'error', 'error_info', 'chat_question',
])

/** Maps restored session history into transcript messages (same shapes as live). */
export function historyToCodeMessages(history: Array<Record<string, unknown>>): ChatMsg[] {
  const mapped: ChatMsg[] = history.filter(m => CODE_TRANSCRIPT_TYPES.has(String(m.type))).map(m => {
    if ((m.type === 'plan' || m.type === 'plan_snapshot') && m.snapshot) return planFromSnapshot(m.snapshot as PlanSnapshot)
    if (m.type === 'plan') {
      return { type: 'plan', goal: String(m.goal || ''), steps: (m.steps as PlanMessage['steps']) ?? [] } as PlanMessage
    }
    if (m.type === 'flow_output') return { type: 'agent', content: String(m.content || '') }
    if (m.type === 'chat_question') return toQuestion(m)
    return m as unknown as ChatMsg
  })
  return normalizePlanHistory(normalizeDelegationHistory(mapped))
}

export interface SendOptions {
  mode: CodeModeId
  autoApprove: boolean
  approvedPlanExecution?: boolean
}

export interface CodeChat {
  messages: ChatMsg[]
  isStreaming: boolean
  loading: boolean
  error: string | null
  lastUserText: string | null
  send: (text: string, opts: SendOptions) => void
  stop: () => void
  approvePlan: (autoApprove: boolean) => void
  respondApproval: (option: string, autoApprove: boolean) => void
  answerQuestion: (questionId: string, answer: string, mode: CodeModeId, autoApprove: boolean) => void
}

export interface UseCodeChatOptions {
  /** False while the session is still starting: the pending first turn waits. */
  ready?: boolean
  /**
   * Attach to turns the server starts (process runs): while not streaming,
   * poll the session status and attach when a runner appears; reload the
   * history once that stream ends.
   */
  watch?: boolean
  /** View only (role sessions): send and the turn actions do nothing. */
  readOnly?: boolean
}

/** Status poll interval while watching for server-started turns. */
export const CODE_WATCH_POLL_MS = 2000

export default function useCodeChat(sessionId: string, onTurnDone?: () => void, opts?: UseCodeChatOptions): CodeChat {
  const ready = opts?.ready !== false
  const watch = !!opts?.watch
  const readOnly = !!opts?.readOnly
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
  const onDoneRef = useRef(onTurnDone)
  useEffect(() => { onDoneRef.current = onTurnDone }, [onTurnDone])

  const onEvent = useCallback((type: string, data: Record<string, unknown>) => {
    setMessages(prev => applyCodeEvent(prev, type, data))
    if (type === 'done') {
      setIsStreaming(false)
      onDoneRef.current?.()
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

  const send = useCallback((text: string, opts: SendOptions) => {
    const message = text.trim()
    if (!message || readOnly || !sessionId) return
    controllerRef.current?.abort()
    setError(null)
    setLastUserText(message)
    setMessages(prev => [...finalizeStreaming(prev), { type: 'user', content: message }])
    setIsStreaming(true)
    const cb = nextStream()
    controllerRef.current = connectChat({
      sessionId,
      message,
      appName: CODE_CLOUD_APP,
      autoApprove: opts.autoApprove,
      ...modeRequestFlags(opts.mode),
      ...(opts.approvedPlanExecution ? { approvedPlanExecution: true } : {}),
      onEvent,
      onError: cb.onError,
      onDone: cb.onDone,
    })
  }, [sessionId, readOnly, onEvent, nextStream])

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
      if (hasPendingTurn(sessionId)) {
        // The first turn is sent by the effect below once the session is ready.
        setLoading(false)
        return
      }
      try {
        const history = await fetchSessionHistory(sessionId, CODE_CLOUD_APP)
        if (cancelled) return
        setMessages(historyToCodeMessages((history.messages || []) as Array<Record<string, unknown>>))
      } catch {
        // A brand-new session has no history yet.
      }
      try {
        const status = await fetchSessionStatus(sessionId)
        if (cancelled || !status.running) return
        setIsStreaming(true)
        const cb = nextStream()
        controllerRef.current = connectChatStream({ sessionId, onEvent, onError: cb.onError, onDone: cb.onDone })
      } catch {
        // Status is best-effort.
      } finally {
        if (!cancelled) setLoading(false)
      }
    }
    void run()
    return () => {
      cancelled = true
      genRef.current++
      controllerRef.current?.abort()
      controllerRef.current = null
    }
    // send is stable for a session; re-run only when the session changes.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sessionId])

  // A watched stream ended: reload the persisted history (the same source
  // a page reload would show).
  useEffect(() => {
    if (!reloadSignal || !sessionId) return
    let cancelled = false
    fetchSessionHistory(sessionId, CODE_CLOUD_APP)
      .then(history => { if (!cancelled) setMessages(historyToCodeMessages((history.messages || []) as Array<Record<string, unknown>>)) })
      .catch(() => { /* keep the live transcript */ })
    return () => { cancelled = true }
  }, [reloadSignal, sessionId])

  // Watch for server-started turns and attach to them live.
  useEffect(() => {
    if (!watch || !sessionId) return
    let cancelled = false
    const tick = async () => {
      if (streamingRef.current || controllerRef.current) return
      try {
        const status = await fetchSessionStatus(sessionId)
        if (cancelled || !status.running || streamingRef.current || controllerRef.current) return
        watchedRef.current = true
        streamingRef.current = true
        setIsStreaming(true)
        const cb = nextStream()
        controllerRef.current = connectChatStream({ sessionId, onEvent, onError: cb.onError, onDone: cb.onDone })
      } catch {
        // Best-effort: the next tick retries.
      }
    }
    const timer = window.setInterval(() => { void tick() }, CODE_WATCH_POLL_MS)
    return () => { cancelled = true; window.clearInterval(timer) }
  }, [watch, sessionId, onEvent, nextStream])

  // Send the pending first turn exactly once, when the session is ready.
  useEffect(() => {
    if (!ready || readOnly || !sessionId) return
    const pending = takePendingTurn(sessionId)
    if (pending) send(pending.text, { mode: pending.mode, autoApprove: pending.autoApprove })
  }, [sessionId, ready, readOnly, send])

  const stop = useCallback(() => {
    if (readOnly) return
    void stopChat(sessionId)
    controllerRef.current?.abort()
    finish()
    // The aborted stream's own onDone (if it still fires) is now stale.
    genRef.current++
  }, [sessionId, readOnly, finish])

  const approvePlan = useCallback((autoApprove: boolean) => {
    send(PLAN_APPROVAL_MESSAGE, { mode: CodeMode.Normal, autoApprove, approvedPlanExecution: true })
  }, [send])

  const respondApproval = useCallback((option: string, autoApprove: boolean) => {
    send(option, { mode: CodeMode.Normal, autoApprove })
  }, [send])

  // An ask_user answer is an ordinary user turn (same as Studio chat); the
  // question is marked answered first so the picker unmounts immediately.
  const answerQuestion = useCallback((questionId: string, answer: string, mode: CodeModeId, autoApprove: boolean) => {
    setMessages(prev => prev.map(m => (m.type === 'chat_question' && (m as ChatQuestionMessage).questionId === questionId
      ? { ...(m as ChatQuestionMessage), answered: true, answer } : m)))
    send(answer, { mode, autoApprove })
  }, [send])

  return { messages, isStreaming, loading, error, lastUserText, send, stop, approvePlan, respondApproval, answerQuestion }
}
