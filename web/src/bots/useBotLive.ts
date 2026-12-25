import { useCallback, useEffect, useRef, useState } from 'react'

import { getBot, getBotTeam, type BotTeamView, type BotView } from '@/api/bots'

/** Team poll while the Activity panel is open. */
export const BOT_TEAM_FAST_MS = 3000
/** Team and Bot poll otherwise. */
export const BOT_SLOW_MS = 15000
/** Bot poll while its session starts. */
export const BOT_STARTING_MS = 3000

/** Runs `fn` every `ms` while the page is visible (skips ticks while hidden). */
function useVisibleInterval(fn: () => void, ms: number, enabled = true) {
  const fnRef = useRef(fn)
  useEffect(() => { fnRef.current = fn })
  useEffect(() => {
    if (!enabled) return
    const timer = window.setInterval(() => { if (!document.hidden) fnRef.current() }, ms)
    const onVisible = () => { if (!document.hidden) fnRef.current() }
    document.addEventListener('visibilitychange', onVisible)
    return () => { window.clearInterval(timer); document.removeEventListener('visibilitychange', onVisible) }
  }, [ms, enabled])
}

export interface BotLiveState {
  bot: BotView
  setBot: (bot: BotView) => void
  team: BotTeamView | null
  setTeam: (view: BotTeamView) => void
  teamLoading: boolean
  teamError: string | null
  reloadTeam: () => void
  reloadBot: () => void
}

/**
 * The live Bot and its team view. A failed team load clears the view (no
 * stale badges) and reports the error for the Retry alert.
 */
export default function useBotLive(initial: BotView, activityOpen: boolean, onBotChanged?: (bot: BotView) => void): BotLiveState {
  const [bot, setBotState] = useState(initial)
  useEffect(() => { setBotState(initial) }, [initial])
  const [team, setTeamState] = useState<BotTeamView | null>(null)
  const [teamLoading, setTeamLoading] = useState(true)
  const [teamError, setTeamError] = useState<string | null>(null)
  const changedRef = useRef(onBotChanged)
  useEffect(() => { changedRef.current = onBotChanged })
  const botId = bot.id

  const setBot = useCallback((next: BotView) => {
    setBotState(prev => {
      if (prev.status !== next.status || prev.session?.status !== next.session?.status) changedRef.current?.(next)
      return next
    })
  }, [])
  const setTeam = useCallback((view: BotTeamView) => { setTeamState(view); setTeamError(null) }, [])

  const reloadTeam = useCallback(() => {
    getBotTeam(botId)
      .then(view => { setTeamState(view); setTeamError(null) })
      .catch(err => { setTeamState(null); setTeamError(err instanceof Error ? err.message : String(err)) })
      .finally(() => setTeamLoading(false))
  }, [botId])
  const reloadBot = useCallback(() => {
    getBot(botId).then(setBot).catch(() => { /* keep the last state */ })
  }, [botId, setBot])

  useEffect(() => {
    setTeamState(null)
    setTeamLoading(true)
    setTeamError(null)
    reloadTeam()
  }, [reloadTeam])

  useVisibleInterval(reloadTeam, activityOpen ? BOT_TEAM_FAST_MS : BOT_SLOW_MS)
  useVisibleInterval(reloadBot, bot.session?.status === 'starting' ? BOT_STARTING_MS : BOT_SLOW_MS)

  return { bot, setBot, team, setTeam, teamLoading, teamError, reloadTeam, reloadBot }
}
