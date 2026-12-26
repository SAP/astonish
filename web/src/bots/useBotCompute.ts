import { useEffect, useMemo, useRef, useState } from 'react'

import type { AgentRunView } from '@/agents/types'
import { isBrowserTool } from '@/code/sandboxTabs'
import type { ChatMsg } from '@/components/chat/chatTypes'

const REQUEST_HUMAN = 'browser_request_human'

/** A pending request from an agent for the user to act in the Bot's browser. */
export interface HumanRequest {
  key: string
  reason: string
  /** Agent that asked (the Employee or a role id). */
  from: string
}

function reasonOf(args: unknown): string {
  if (args && typeof args === 'object') {
    const r = (args as Record<string, unknown>).reason
    if (typeof r === 'string' && r.trim()) return r.trim()
  }
  return 'An agent needs you to continue in the browser.'
}

/**
 * The Employee's latest browser_request_human that the user has not answered
 * yet (no user message after it), from the main chat.
 */
export function leadHumanRequest(messages: ChatMsg[]): HumanRequest | null {
  for (let i = messages.length - 1; i >= 0; i--) {
    const m = messages[i] as { type?: string; toolName?: unknown; toolArgs?: unknown }
    if (m.type === 'user') return null
    if (m.type === 'tool_call' && m.toolName === REQUEST_HUMAN) {
      return { key: `lead:${i}`, reason: reasonOf(m.toolArgs), from: 'lead' }
    }
  }
  return null
}

/**
 * A running specialist's browser_request_human, from the handoff progress
 * the team view already samples (`<tool>: <first string arg>`).
 */
export function roleHumanRequest(run: AgentRunView | null | undefined): HumanRequest | null {
  for (const h of run?.handoffs ?? []) {
    if (h.status !== 'running') continue
    const actions = h.progress?.actions ?? []
    for (let i = actions.length - 1; i >= 0; i--) {
      const a = actions[i]
      if (a === REQUEST_HUMAN || a.startsWith(REQUEST_HUMAN + ':')) {
        const reason = a.slice(REQUEST_HUMAN.length + 1).trim() || 'An agent needs you to continue in the browser.'
        return { key: `${h.id}:${h.attempt}:${reason}`, reason, from: h.role }
      }
    }
  }
  return null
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
  /** The open human request, if any. */
  request: HumanRequest | null
  /** The user finished the request (it is hidden until a new one arrives). */
  dismiss: () => void
}

/**
 * Drives the Bot's Computer view from what the page already has: the
 * Employee's tool calls and the specialists' progress samples. New activity
 * after the first load bumps `signal`; history alone does not.
 */
export default function useBotCompute(messages: ChatMsg[], run: AgentRunView | null | undefined, loading: boolean): BotCompute {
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

  const pending = useMemo(() => roleHumanRequest(run) ?? leadHumanRequest(messages), [messages, run])
  const [dismissed, setDismissed] = useState<string | null>(null)
  const request = pending && pending.key !== dismissed ? pending : null
  return { signal, request, dismiss: () => { if (pending) setDismissed(pending.key) } }
}
