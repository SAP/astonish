// Studio chats on the signed-in platform, reached through the engine gateway
// (Desktop P4c). The chat transport drives the shared useAgentChat hook, so
// live and restored platform transcripts go through the same reducer as
// every other agent chat. No platform token ever reaches this code.
import type { AgentChatAttachParams, AgentChatTransport } from '@/agents/useAgentChat'
import type { ConnectChatParams } from '@/api/studioChat'
import { remoteFetch, remoteJSON, remoteStream } from './remotePlatform'

/** Session app name of Studio chats (the server's default chat app). */
export const PLATFORM_CHAT_APP = 'astonish'

/** One Studio chat in the platform's list. */
export interface PlatformChat {
  id: string
  title: string
  createdAt: string
  updatedAt: string
  messageCount: number
}

const enc = encodeURIComponent

function str(v: unknown): string {
  return typeof v === 'string' ? v : ''
}

/** The user's Studio chats, most recent first (the platform's order). */
export async function listPlatformChats(): Promise<PlatformChat[]> {
  const data = await remoteJSON<unknown>('sessions')
  if (!Array.isArray(data)) return []
  return data
    .filter((item): item is Record<string, unknown> => !!item && typeof item === 'object' && typeof (item as { id?: unknown }).id === 'string')
    .map(item => ({
      id: item.id as string,
      title: str(item.title),
      createdAt: str(item.createdAt),
      updatedAt: str(item.updatedAt),
      messageCount: typeof item.messageCount === 'number' ? item.messageCount : 0,
    }))
}

export async function deletePlatformChat(id: string): Promise<void> {
  await remoteFetch(`sessions/${enc(id)}`, { method: 'DELETE' })
}

/** Cumulative token usage of a chat (the platform sums it per session). */
export interface PlatformChatUsage {
  inputTokens: number
  outputTokens: number
  totalTokens: number
}

function num(v: unknown): number {
  return typeof v === 'number' && Number.isFinite(v) ? v : 0
}

/** A chat's history and its cumulative usage (one read). */
export async function platformChatSession(id: string): Promise<{ messages: Array<Record<string, unknown>>; usage: PlatformChatUsage }> {
  const data = await remoteJSON<{ messages?: unknown; totalUsage?: Record<string, unknown> }>(`sessions/${enc(id)}?app=${PLATFORM_CHAT_APP}`)
  const u = data?.totalUsage ?? {}
  return {
    messages: Array.isArray(data?.messages) ? data.messages as Array<Record<string, unknown>> : [],
    usage: { inputTokens: num(u.inputTokens), outputTokens: num(u.outputTokens), totalTokens: num(u.totalTokens) },
  }
}

export async function platformChatHistory(id: string): Promise<Array<Record<string, unknown>>> {
  return (await platformChatSession(id)).messages
}

/** The model a chat runs with (read only here: picking a model needs routes the gateway does not reach yet). */
export interface PlatformChatModel {
  pinnedProvider: string
  pinnedModel: string
  effectiveProvider: string
  effectiveModel: string
  credentialsAvailable: boolean
}

export async function platformChatModel(id: string): Promise<PlatformChatModel | null> {
  const d = await remoteJSON<Record<string, unknown>>(`sessions/${enc(id)}/model-status`)
  if (!d || typeof d.effectiveProvider !== 'string' || !d.effectiveProvider) return null
  return {
    pinnedProvider: str(d.pinnedProvider),
    pinnedModel: str(d.pinnedModel),
    effectiveProvider: d.effectiveProvider,
    effectiveModel: str(d.effectiveModel),
    credentialsAvailable: d.credentialsAvailable !== false,
  }
}

type OnEvent = (type: string, data: Record<string, unknown>) => void

function parseObj(raw: string): Record<string, unknown> {
  try {
    const v: unknown = JSON.parse(raw)
    return v && typeof v === 'object' && !Array.isArray(v) ? v as Record<string, unknown> : {}
  } catch {
    return {}
  }
}

function stream(path: string, init: RequestInit, p: { onEvent: OnEvent; onError?: (err: Error) => void; onDone?: () => void }): AbortController {
  return remoteStream(path, init, f => p.onEvent(f.event, parseObj(f.data)), p.onDone, p.onError)
}

export interface PlatformTransportOptions {
  /** The memory scope sent with each turn (Studio chat's Team / Personal). */
  memoryScope?: () => 'team' | 'personal'
  /** Live `usage` events (token counts of one model response). */
  onUsage?: (usage: PlatformChatUsage) => void
  /** The cumulative usage read with the history. */
  onHistoryUsage?: (usage: PlatformChatUsage) => void
}

/** The chat transport of platform Studio chats (turns, re-attach, status, stop, history). */
export function makePlatformTransport(opts: PlatformTransportOptions = {}): AgentChatTransport {
  const watch = (p: { onEvent: OnEvent; onError?: (err: Error) => void; onDone?: () => void }) => ({
    ...p,
    onEvent: (type: string, data: Record<string, unknown>) => {
      if (type === 'usage') opts.onUsage?.({ inputTokens: num(data.input_tokens), outputTokens: num(data.output_tokens), totalTokens: num(data.total_tokens) })
      p.onEvent(type, data)
    },
  })
  return {
    // Only the fields a Studio chat uses: plan flags are Code Cloud only.
    connect: (p: ConnectChatParams) => {
      const scope = p.memoryScope ?? opts.memoryScope?.()
      return stream('chat', {
        method: 'POST',
        body: JSON.stringify({
          sessionId: p.sessionId || '',
          message: p.message || '',
          appName: PLATFORM_CHAT_APP,
          autoApprove: !!p.autoApprove,
          ...(p.attachments?.length ? { attachments: p.attachments } : {}),
          ...(scope ? { memoryScope: scope } : {}),
        }),
      }, watch(p))
    },
    attach: (p: AgentChatAttachParams) => stream(`sessions/${enc(p.sessionId)}/stream`, {}, watch(p)),
    status: async id => ({ running: !!(await remoteJSON<{ running?: boolean }>(`sessions/${enc(id)}/status`))?.running }),
    stop: async id => {
      try {
        await remoteFetch(`sessions/${enc(id)}/stop`, { method: 'POST' })
      } catch {
        // Best effort: the turn may already have ended.
      }
    },
    history: async id => {
      const s = await platformChatSession(id)
      opts.onHistoryUsage?.(s.usage)
      return s.messages
    },
  }
}
