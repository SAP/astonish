import { useCallback, useEffect, useRef, useState } from 'react'

import { getActiveTeam, onTeamRejected, setActiveTeam } from '@/api/teamContext'
import { remoteJSON } from './remotePlatform'

/** One team the signed-in user may switch to. */
export interface PlatformTeam {
  slug: string
  name: string
}

export interface PlatformTeams {
  teams: PlatformTeam[]
  /** The team chats belong to (the chosen one, else the sign-in's). */
  current: string
  select: (slug: string) => void
  /** A chosen team the platform refused (no longer a member), until cleared. */
  rejected: string | null
  clearRejected: () => void
  error: string | null
}

function normalize(data: unknown): { teams: PlatformTeam[]; current: string } {
  const d = (data && typeof data === 'object' ? data : {}) as { teams?: unknown; current?: unknown }
  const teams = Array.isArray(d.teams)
    ? d.teams
      .filter((t): t is Record<string, unknown> => !!t && typeof t === 'object' && typeof (t as { slug?: unknown }).slug === 'string')
      .map(t => ({ slug: t.slug as string, name: typeof t.name === 'string' && t.name ? t.name : (t.slug as string) }))
    : []
  return { teams, current: typeof d.current === 'string' ? d.current : '' }
}

/**
 * The platform teams of the Chat section's team switcher. The choice lives in
 * teamContext (localStorage), so every Studio call and gateway call sends it
 * as X-Astonish-Team; the platform checks membership.
 */
export default function usePlatformTeams(enabled: boolean): PlatformTeams {
  const [teams, setTeams] = useState<PlatformTeam[]>([])
  const [signInTeam, setSignInTeam] = useState('')
  const [chosen, setChosen] = useState<string | null>(() => getActiveTeam())
  const [rejected, setRejected] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    onTeamRejected(team => { setChosen(null); setRejected(team) })
    return () => onTeamRejected(() => {})
  }, [])

  useEffect(() => {
    if (!enabled) {
      setTeams([])
      return
    }
    let cancelled = false
    // The sign-in's own team: ask without the chosen team.
    remoteJSON<unknown>('teams', { headers: { 'X-Astonish-Team': '' } })
      .then(data => {
        if (cancelled) return
        const n = normalize(data)
        setTeams(n.teams)
        setSignInTeam(n.current)
        setError(null)
        // A remembered team the user is no longer in falls back.
        const team = getActiveTeam()
        if (team && n.teams.length > 0 && !n.teams.some(t => t.slug === team)) {
          setActiveTeam(null)
          setChosen(null)
          setRejected(team)
        }
      })
      .catch(err => { if (!cancelled) setError(err instanceof Error ? err.message : String(err)) })
    return () => { cancelled = true }
  }, [enabled])

  // Signing out forgets the chosen team (only on a real connected ->
  // disconnected change: at startup the platform is not known yet).
  const wasEnabled = useRef(enabled)
  useEffect(() => {
    if (wasEnabled.current && !enabled) {
      setActiveTeam(null)
      setChosen(null)
    }
    wasEnabled.current = enabled
  }, [enabled])

  const select = useCallback((slug: string) => {
    const next = slug === signInTeam ? null : slug
    setActiveTeam(next)
    setChosen(next)
    setRejected(null)
  }, [signInTeam])

  return {
    teams,
    current: chosen || signInTeam,
    select,
    rejected,
    clearRejected: useCallback(() => setRejected(null), []),
    error,
  }
}
