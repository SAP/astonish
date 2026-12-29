import { useCallback, useEffect, useMemo, useRef, useState } from 'react'

import { finishBotHandoff, listBotHandoffsState, type BotHandoff, type BotHandoffsState } from '@/api/bots'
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
  /** The server keeps handoffs per API process with several replicas. */
  processLocal: boolean
  /** Set when the last Done was not acknowledged. */
  finishError: string | null
  finishing: boolean
}

type HandoffApi = {
  list: (botId: string, opts?: { signal?: AbortSignal }) => Promise<BotHandoff[] | BotHandoffsState>
  finish: (botId: string, handoff: Pick<BotHandoff, 'id' | 'sessionId'>, opts?: { signal?: AbortSignal }) => Promise<void>
}
/** A handoff list request gives up after this long (the next poll retries). */
export const BOT_HANDOFF_LIST_TIMEOUT_MS = 10_000

/** Done gives up (and the list is re-read) after this long. */
export const BOT_HANDOFF_DONE_TIMEOUT_MS = 15_000

const DEFAULT_API: HandoffApi = { list: listBotHandoffsState, finish: finishBotHandoff }

/**
 * Drives the Bot's Computer view. Browser activity comes from what the page
 * already has (the Lead's tool calls and the specialists' progress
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
  const [processLocal, setProcessLocal] = useState(false)
  // One list request owns the slot at a time (a tick while it is held is
  // skipped), so each reply applies however slow the connection is. Every
  // request gets a token; only the current owner's reply applies and only
  // it frees the slot. Done takes the slot over (its refresh gets a new
  // token), so a reply to any poll started before or during Done is
  // dropped and can never overwrite the list read after it.
  const owner = useRef(0)
  const busy = useRef(false)
  // Registrations the user finished: never shown again, even by a response
  // that was already in flight (a replacement has a new id).
  const finished = useRef(new Set<string>())
  const load = useCallback((force: boolean) => {
    if (busy.current && !force) return
    const token = ++owner.current
    busy.current = true
    // A list request has its own deadline: a stalled one is aborted and
    // frees the slot, so the next tick polls again.
    const abort = new AbortController()
    const timer = window.setTimeout(() => abort.abort(), BOT_HANDOFF_LIST_TIMEOUT_MS)
    api.list(botId, { signal: abort.signal })
      .then(res => {
        if (token !== owner.current) return
        const list = Array.isArray(res) ? res : res.handoffs
        if (!Array.isArray(res)) setProcessLocal(res.processLocal)
        setHandoffs(list.filter(h => !finished.current.has(h.id)))
      })
      .catch(() => { /* keep the last state; the next poll retries */ })
      .finally(() => {
        window.clearTimeout(timer)
        if (token === owner.current) busy.current = false
      })
  }, [api, botId])
  const reload = useCallback(() => load(false), [load])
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
    // Take the slot: no poll started from here until the refresh below
    // owns it, and a reply to one started before is dropped.
    const doneToken = ++owner.current
    busy.current = true
    // Done has a deadline: a stalled request is aborted, so it never holds
    // the polling slot; the refresh below then shows the real state.
    const abort = new AbortController()
    const timer = window.setTimeout(() => abort.abort(), BOT_HANDOFF_DONE_TIMEOUT_MS)
    try {
      await api.finish(botId, { id: target, sessionId: request.sessionId }, { signal: abort.signal })
      finished.current.add(target)
      setHandoffs(list => list.filter(h => h.id !== target))
    } catch (err) {
      const message = abort.signal.aborted ? 'The server did not answer in time; check whether the step is still shown.' : err instanceof Error ? err.message : String(err)
      setFailure({ id: target, message })
    } finally {
      window.clearTimeout(timer)
      setFinishing(cur => (cur === target ? null : cur))
      // Read the state after Done, unless something newer already owns
      // the slot.
      if (owner.current === doneToken) load(true)
    }
  }, [api, botId, request, load])
  const finishError = failure && request && failure.id === request.id ? failure.message : null

  return { signal, request, finish, finishError, finishing: !!request && finishing === request.id, processLocal }
}
