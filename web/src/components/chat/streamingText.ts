import type { AgentMessage, ChatMsg } from './chatTypes'

/** Streamed agent text: chunks of one invocation join one message. */
/** An RFC 3339 delivery timestamp, or undefined. */
export function validAgentTimestamp(value: unknown): string | undefined {
  if (typeof value !== 'string' || !/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/.test(value)) return undefined
  return Number.isFinite(Date.parse(value)) ? value : undefined
}

export function appendStreamingAgentText(messages: ChatMsg[], chunk: string, invocationId?: string, timestamp?: string): ChatMsg[] {
  const last = messages[messages.length - 1]
  const invocationChanged = last?.type === 'agent' && last.invocationId && invocationId && last.invocationId !== invocationId
  if (last?.type === 'agent' && last._streaming && !invocationChanged) {
    // The first chunk owns delivery time; later chunks must not restamp it.
    return [...messages.slice(0, -1), { ...last, content: last.content + chunk, invocationId: invocationId ?? last.invocationId }]
  }
  return [...finalizeStreamingAgentText(messages), { type: 'agent', content: chunk, invocationId, timestamp: validAgentTimestamp(timestamp), _streaming: true }]
}

export function finalizeStreamingAgentText(messages: ChatMsg[]): ChatMsg[] {
  const last = messages[messages.length - 1]
  if (last?.type !== 'agent' || !(last as AgentMessage)._streaming) return messages
  return [...messages.slice(0, -1), { ...last, _streaming: false } as AgentMessage]
}
