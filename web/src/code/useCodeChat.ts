import { useCallback, useMemo } from 'react'

import { CODE_CLOUD_APP } from '@/api/code'
import useAgentChat, {
  AGENT_WATCH_POLL_MS,
  applyAgentEvent,
  historyToAgentMessages,
  type AgentChatTransport,
  type AgentRequestFlags,
} from '@/agents/useAgentChat'
import type { AttachmentPayload } from '@/api/studioChat'
import type { ChatMsg } from '@/components/chat/chatTypes'
import { CodeMode, modeRequestFlags, type CodeModeId } from './codeModes'
import { hasPendingTurn, takePendingTurn } from './pendingTurn'

/** Same text the `astonish code` TUI sends when a plan is approved. */
export const PLAN_APPROVAL_MESSAGE = 'I approve this plan. Please start implementing it now, phase by phase.'

/** Pure reducer for one SSE event (the shared agent reducer). */
export const applyCodeEvent: (messages: ChatMsg[], type: string, data: Record<string, unknown>) => ChatMsg[] = applyAgentEvent

/** Maps restored session history into transcript messages (same shapes as live). */
export const historyToCodeMessages: (history: Array<Record<string, unknown>>) => ChatMsg[] = historyToAgentMessages

export interface SendOptions {
  mode: CodeModeId
  autoApprove: boolean
  approvedPlanExecution?: boolean
  /** Images pasted into the composer (base64, no data-url prefix). */
  attachments?: AttachmentPayload[]
  /** Explicit model for the first turn (chosen on the home before the session existed). */
  provider?: string
  model?: string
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
  /** Reloads the history when it changes (e.g. the delivery summary the server posts). */
  reloadKey?: string
  /** Where the session's turns go (defaults to the Studio APIs). */
  transport?: AgentChatTransport
  /** Session app name (defaults to Code Cloud's). */
  appName?: string
}

/** Status poll interval while watching for server-started turns. */
export const CODE_WATCH_POLL_MS = AGENT_WATCH_POLL_MS

/** Code modes → request flags. */
function codeRequestFlags(opts: SendOptions): AgentRequestFlags {
  return {
    autoApprove: opts.autoApprove,
    ...modeRequestFlags(opts.mode),
    modelMode: opts.mode,
    ...(opts.provider && opts.model ? { provider: opts.provider, model: opts.model } : {}),
    ...(opts.approvedPlanExecution ? { approvedPlanExecution: true } : {}),
    ...(opts.attachments?.length ? { attachments: opts.attachments } : {}),
  }
}

function takeCodePendingTurn(sessionId: string) {
  const pending = takePendingTurn(sessionId)
  return pending
    ? {
        text: pending.text,
        opts: {
          mode: pending.mode,
          autoApprove: pending.autoApprove,
          attachments: pending.attachments,
          ...(pending.provider && pending.model ? { provider: pending.provider, model: pending.model } : {}),
        },
      }
    : undefined
}

/** A Code Cloud session transcript: the shared agent chat with Code modes. */
export default function useCodeChat(sessionId: string, onTurnDone?: () => void, opts?: UseCodeChatOptions): CodeChat {
  const chat = useAgentChat<SendOptions>(sessionId, {
    appName: opts?.appName ?? CODE_CLOUD_APP,
    transport: opts?.transport,
    ready: opts?.ready,
    watch: opts?.watch,
    readOnly: opts?.readOnly,
    reloadKey: opts?.reloadKey,
    onTurnDone,
    requestFlags: codeRequestFlags,
    hasPendingTurn,
    takePendingTurn: takeCodePendingTurn,
  })
  const { send, answerQuestion: answer } = chat

  const approvePlan = useCallback((autoApprove: boolean) => {
    send(PLAN_APPROVAL_MESSAGE, { mode: CodeMode.Normal, autoApprove, approvedPlanExecution: true })
  }, [send])

  const respondApproval = useCallback((option: string, autoApprove: boolean) => {
    send(option, { mode: CodeMode.Normal, autoApprove })
  }, [send])

  const answerQuestion = useCallback((questionId: string, text: string, mode: CodeModeId, autoApprove: boolean) => {
    answer(questionId, text, { mode, autoApprove })
  }, [answer])

  return useMemo(() => ({
    messages: chat.messages, isStreaming: chat.isStreaming, loading: chat.loading, error: chat.error, lastUserText: chat.lastUserText,
    send, stop: chat.stop, approvePlan, respondApproval, answerQuestion,
  }), [chat.messages, chat.isStreaming, chat.loading, chat.error, chat.lastUserText, send, chat.stop, approvePlan, respondApproval, answerQuestion])
}
