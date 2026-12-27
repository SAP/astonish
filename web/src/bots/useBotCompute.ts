import { useCallback, useEffect, useMemo, useRef, useState } from 'react'

import { finishBotHandoff, listBotHandoffs, type BotHandoff } from '@/api/bots'
import type { AgentRunView } from '@/agents/types'
import { isBrowserTool } from '@/code/sandboxTabs'
import type { ChatMsg } from '@/components/chat/chatTypes'

/** How often the live handoffs are read while the Bot is open. */
export const BOT_HANDOFF_POLL_MS = 4000

/** A live request from an agent for the user to act in the Bot's browser. */
export interface HumanRequest {
  /** The exact registration Done finishes. */
  id: string
  /** The session of the agent that opened the share (Done ends exactly it). */
  sessionId: string
  reason: string
}

/** Number of browser actions the agents have taken (lead chat + running specialists). */
function browserActivity(messages: ChatMsg[], run: AgentRunView | null | undefined): string {
  const lead = messages.filter(m => m.type === 'tool_call' && isBrowserTool((m as { toolName?: unknown }).toolName)).length
  // Only running handoffs that actually used the browser count: a handoff
  // starting or finishing is not browser activity.
  const roles = (run?.handoffs ?? [])
    .filter(h => h.status === 'running')
    .map(h => ({ h, browser: (h.progress?.actions ?? []).filter(a => a.startsWith('browser_')) }))
    .filter(x => x.browser.length > 0)
    .map(x => `${x.h.id}:${x.h.attempt}:${x.browser.join('|')}`)
    .join(',')
  return `${lead}/${roles}`
}

export interface BotCompute {
  /** Bumped when an agent uses the browser (BrowserPane shows it). */
  signal: number
  /** The newest live handoff, if any (server state, not a guess from history). */
  request: HumanRequest | null
  /** Ends that handoff on the server; resolves once it is acknowledged. */
  finish: () => Promise<void>
  /** Set when the last Done was not acknowledged. */
  finishError: string | null
  finishing: boolean
}

type HandoffApi = {
  list: (botId: string) => Promise<BotHandoff[]>
  finish: (botId: string, handoff: Pick<BotHandoff, 'id' | 'sessionId'>) => Promise<void>
}
const DEFAULT_API: HandoffApi = { list: listBotHandoffs, finish: finishBotHandoff }

/**
 * Drives the Bot's Computer view. Browser activity comes from what the page
 * already has (the Employee's tool calls and the specialists' progress
 * samples; history alone does not count). A human step comes from the
 * server's live handoffs of this Bot, so the card always names a share that
 * exists and Done ends exactly that one.
 */
export default function useBotCompute(botId: string, messages: ChatMsg[], run: AgentRunView | null | undefined, loading: boolean, active = true, api: HandoffApi = DEFAULT_API): BotCompute {
  const activity = useMemo(() => browserActivity(messages, run), [messages, run])
  const seen = useRef<string | null>(null)
  const [signal, setSignal] = useState(0)
  useEffect(() => {
    if (seen.current === null) {
      if (loading) return
      seen.current = activity
      return
    }
    if (activity !== seen.current) {
      seen.current = activity
      setSignal(n => n + 1)
    }
  }, [activity, loading])

  const [handoffs, setHandoffs] = useState<BotHandoff[]>([])
  const reload = useCallback(() => {
    api.list(botId).then(setHandoffs).catch(() => { /* keep the last state; the next poll retries */ })
  }, [api, botId])
  // Read on open, on browser activity, and on a short poll while open.
  useEffect(() => {
    if (!active) return
    reload()
    const timer = window.setInterval(() => { if (!document.hidden) reload() }, BOT_HANDOFF_POLL_MS)
    return () => window.clearInterval(timer)
  }, [active, reload])
  useEffect(() => { if (signal > 0) reload() }, [signal, reload])

  const first = handoffs[0]
  const request = useMemo(
    () => (first ? { id: first.id, sessionId: first.sessionId, reason: first.reason || 'An agent needs you to continue in the browser.' } : null),
    [first],
  )
  const [finishing, setFinishing] = useState(false)
  const [finishError, setFinishError] = useState<string | null>(null)
  const finish = useCallback(async () => {
    if (!request) return
    setFinishing(true)
    setFinishError(null)
    try {
      await api.finish(botId, { id: request.id, sessionId: request.sessionId })
      setHandoffs(list => list.filter(h => h.id !== request.id))
    } catch (err) {
      setFinishError(err instanceof Error ? err.message : String(err))
    } finally {
      setFinishing(false)
      reload()
    }
  }, [api, botId, request, reload])

  return { signal, request, finish, finishError, finishing }
}
