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
  // Polls run one at a time (a tick while one is in flight is skipped), so
  // each reply applies however slow the connection is. A Done bumps the
  // epoch: a reply to a poll that started before it is dropped, and the
  // next poll reads the state after Done.
  const inFlight = useRef(false)
  const doneEpoch = useRef(0)
  // Registrations the user finished: never shown again, even by a response
  // that was already in flight (a replacement has a new id).
  const finished = useRef(new Set<string>())
  const reload = useCallback(() => {
    if (inFlight.current) return
    inFlight.current = true
    const epoch = doneEpoch.current
    api.list(botId)
      .then(list => {
        if (epoch !== doneEpoch.current) return
        setHandoffs(list.filter(h => !finished.current.has(h.id)))
      })
      .catch(() => { /* keep the last state; the next poll retries */ })
      .finally(() => { inFlight.current = false })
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
  // Pending and error state belong to one registration: a new card starts
  // clean.
  const [finishing, setFinishing] = useState<string | null>(null)
  const [failure, setFailure] = useState<{ id: string; message: string } | null>(null)
  const finish = useCallback(async () => {
    if (!request) return
    const target = request.id
    setFinishing(target)
    setFailure(null)
    // A poll started before Done must not apply after it.
    doneEpoch.current++
    try {
      await api.finish(botId, { id: target, sessionId: request.sessionId })
      finished.current.add(target)
      setHandoffs(list => list.filter(h => h.id !== target))
    } catch (err) {
      setFailure({ id: target, message: err instanceof Error ? err.message : String(err) })
    } finally {
      setFinishing(cur => (cur === target ? null : cur))
      // Read the state after Done (a poll still in flight is from before
      // it and is dropped, so do not wait for it).
      inFlight.current = false
      reload()
    }
  }, [api, botId, request, reload])
  const finishError = failure && request && failure.id === request.id ? failure.message : null

  return { signal, request, finish, finishError, finishing: !!request && finishing === request.id }
}
