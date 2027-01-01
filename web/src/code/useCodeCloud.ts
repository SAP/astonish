import { useCallback, useEffect, useRef, useState } from 'react'

import {
  CodeApiError, createCodeSession, createProjectSession, getCodeSession, listCodeProjects, listCodeSessions,
  type CodeProject, type CodeSession,
} from '@/api/code'
import { patchSessionModel } from '@/api/studioChat'
import { buildPath } from '@/hooks/useHashRouter'
import type { StartRequest } from './CodeHome'
import { setPendingProcess, setPendingTurn } from './pendingTurn'
import { CodeMode, titleFrom } from './codeModes'

export const POLL_MS = 5000
export const PROJECT_POLL_MS = 3000

function needsPolling(sessions: CodeSession[]): boolean {
  return sessions.some(s => s.status === 'starting' || s.isRunning)
}

export interface UseCodeCloudOptions {
  /** The open session (#/code/s/:id); empty when none. */
  sessionId: string
  /** The open project (#/code/p/:id); empty when none. */
  projectId?: string
  onNavigate: (path: string) => void
  /** False fetches nothing (e.g. signed out on the desktop). Default true. */
  enabled?: boolean
  /** A change clears the lists and loads them again (e.g. team switch). */
  reloadKey?: string | number
}

/** Code Cloud data shared by the web Code app and the desktop Cloud group. */
export interface CodeCloudData {
  sessions: CodeSession[]
  projects: CodeProject[]
  projectsLoading: boolean
  loading: boolean
  listError: string | null
  starting: boolean
  startError: string | null
  /** Repeats the last failed start; undefined before the first start. */
  retryStart?: () => void
  dismissStartError: () => void
  start: (request: StartRequest) => Promise<void>
  newProjectSession: (projectId: string) => Promise<void>
  refresh: () => Promise<void>
  refreshAll: () => void
  refreshProjects: () => Promise<void>
  /** Shows the list loading state and loads the sessions again. */
  retryList: () => void
  /** The open session, from the list or a direct lookup. */
  activeSession?: CodeSession
  /** The open session does not exist (the lookup answered 404). */
  missing: boolean
  /** The direct lookup of the open session failed for another reason
   * (403, 5xx, network); null otherwise. */
  lookupError: string | null
  /** Runs the failed direct lookup again. */
  retryLookup: () => void
}

export default function useCodeCloud({ sessionId, projectId = '', onNavigate, enabled = true, reloadKey }: UseCodeCloudOptions): CodeCloudData {
  const [sessions, setSessions] = useState<CodeSession[]>([])
  const [projects, setProjects] = useState<CodeProject[]>([])
  const [projectsLoading, setProjectsLoading] = useState(enabled)
  const [loading, setLoading] = useState(enabled)
  const [listError, setListError] = useState<string | null>(null)
  const [starting, setStarting] = useState(false)
  const [startError, setStartError] = useState<string | null>(null)
  const [lastStart, setLastStart] = useState<StartRequest | null>(null)
  const [direct, setDirect] = useState<{ id: string; session?: CodeSession; missing?: boolean; error?: string } | null>(null)
  // Bumped by retryLookup to run the direct lookup again.
  const [lookupAttempt, setLookupAttempt] = useState(0)
  const mounted = useRef(true)
  // Bumped when reloadKey/enabled change so answers for the old key are dropped.
  const generation = useRef(0)
  const loadedKey = useRef<{ enabled: boolean; reloadKey?: string | number }>({ enabled, reloadKey })

  useEffect(() => {
    mounted.current = true
    return () => { mounted.current = false }
  }, [])

  useEffect(() => {
    if (loadedKey.current.enabled === enabled && loadedKey.current.reloadKey === reloadKey) return
    loadedKey.current = { enabled, reloadKey }
    generation.current += 1
    setSessions([])
    setProjects([])
    setDirect(null)
    setListError(null)
    setStartError(null)
    setLoading(enabled)
    setProjectsLoading(enabled)
  }, [reloadKey, enabled])

  const refresh = useCallback(async () => {
    const gen = generation.current
    const current = () => mounted.current && gen === generation.current
    try {
      const next = await listCodeSessions()
      if (!current()) return
      setSessions(prev => {
        // Keep optimistic rows that the server does not know about yet.
        const optimistic = prev.filter(p => p.id.startsWith('pending-') && !next.some(n => n.id === p.id))
        return [...optimistic, ...next]
      })
      setListError(null)
    } catch (err) {
      if (current()) setListError(err instanceof Error ? err.message : String(err))
    } finally {
      if (current()) setLoading(false)
    }
  }, [])

  const refreshProjects = useCallback(async () => {
    const gen = generation.current
    const current = () => mounted.current && gen === generation.current
    try {
      const next = await listCodeProjects()
      if (current()) setProjects(next)
    } catch {
      // Projects are optional (personal installs without a team store); keep the last list.
    } finally {
      if (current()) setProjectsLoading(false)
    }
  }, [])

  const refreshAll = useCallback(() => {
    void refresh()
    void refreshProjects()
  }, [refresh, refreshProjects])

  useEffect(() => { if (enabled) void refresh() }, [refresh, enabled, reloadKey])
  useEffect(() => { if (enabled) void refreshProjects() }, [refreshProjects, enabled, reloadKey])
  useEffect(() => {
    if (enabled && projectId) void refreshProjects()
  }, [projectId, refreshProjects, enabled])

  const projectsPublishing = projects.some(p => p.status === 'publishing')
  useEffect(() => {
    if (!enabled || !projectsPublishing) return
    const timer = window.setInterval(() => { void refreshProjects() }, PROJECT_POLL_MS)
    return () => window.clearInterval(timer)
  }, [projectsPublishing, refreshProjects, enabled])

  // Refresh when the active session changes (new session, deep link).
  useEffect(() => {
    if (enabled && sessionId) void refresh()
  }, [sessionId, refresh, enabled])

  const polling = needsPolling(sessions)
  useEffect(() => {
    if (!enabled || !polling) return
    const timer = window.setInterval(() => { void refresh() }, POLL_MS)
    return () => window.clearInterval(timer)
  }, [polling, refresh, enabled])

  const start = useCallback(async (request: StartRequest) => {
    setLastStart(request)
    setStarting(true)
    setStartError(null)
    const title = titleFrom(request.text)
    const now = new Date().toISOString()
    const optimisticId = `pending-${Date.now()}`
    setSessions(prev => [{ id: optimisticId, title, status: 'starting', createdAt: now, updatedAt: now, ...(request.projectId ? { projectId: request.projectId } : {}) }, ...prev])
    try {
      const created = request.projectId
        ? await createProjectSession(request.projectId, title)
        : await createCodeSession(title)
      if (!mounted.current) return
      if (request.projectId) void refreshProjects()
      const picked = request.provider && request.model ? { provider: request.provider, model: request.model } : {}
      if (request.mode === CodeMode.Factory) {
        setPendingProcess({ sessionId: created.id, request: request.text, ...(request.track ? { track: request.track } : {}), ...(request.packId ? { packId: request.packId } : {}), ...picked })
      } else {
        if (request.provider && request.model) {
          // Pin the pick on the new session for the chosen mode, so every
          // later turn keeps it (the first turn also carries it). On failure
          // the first turn still uses the pick and the chip shows the pin.
          try {
            await patchSessionModel(created.id, request.provider, request.model, request.mode)
          } catch (err) {
            console.warn('pin the model picked on the home', err)
          }
          if (!mounted.current) return
        }
        setPendingTurn({ sessionId: created.id, text: request.text, mode: request.mode, autoApprove: request.autoApprove, ...picked })
      }
      setSessions(prev => [created, ...prev.filter(s => s.id !== optimisticId && s.id !== created.id)])
      onNavigate(buildPath('code', { sessionId: created.id }))
    } catch (err) {
      if (!mounted.current) return
      setSessions(prev => prev.filter(s => s.id !== optimisticId))
      setStartError(err instanceof Error ? err.message : String(err))
    } finally {
      if (mounted.current) setStarting(false)
    }
  }, [onNavigate, refreshProjects])

  const newProjectSession = useCallback(async (id: string) => {
    // Show the session in the sidebar right away; the server returns a
    // "starting" session and the session view shows its startup steps.
    const now = new Date().toISOString()
    const optimisticId = `pending-${Date.now()}`
    const name = projects.find(p => p.id === id)?.name ?? 'New session'
    setSessions(prev => [{ id: optimisticId, title: name, status: 'starting', projectId: id, createdAt: now, updatedAt: now }, ...prev])
    try {
      const created = await createProjectSession(id)
      if (!mounted.current) return
      setSessions(prev => [created, ...prev.filter(s => s.id !== created.id && s.id !== optimisticId)])
      refreshAll()
      onNavigate(buildPath('code', { sessionId: created.id }))
    } catch (err) {
      if (!mounted.current) return
      setSessions(prev => prev.filter(s => s.id !== optimisticId))
      setListError(err instanceof Error ? err.message : String(err))
    }
  }, [onNavigate, refreshAll, projects])

  const listed = sessions.find(s => s.id === sessionId)
  useEffect(() => {
    if (!enabled || !sessionId || listed || loading) return
    let cancelled = false
    getCodeSession(sessionId)
      .then(s => { if (!cancelled) setDirect({ id: sessionId, session: s }) })
      .catch((err: unknown) => {
        if (cancelled) return
        // Only a 404 means the session is gone; anything else (a refused
        // scope, a server error, the network) is an error the user can retry.
        if (err instanceof CodeApiError && err.status === 404) setDirect({ id: sessionId, missing: true })
        else setDirect({ id: sessionId, error: err instanceof Error ? err.message : String(err) })
      })
    return () => { cancelled = true }
  }, [sessionId, listed, loading, enabled, lookupAttempt])
  const activeSession = listed ?? (direct?.id === sessionId ? direct.session : undefined)
  const missing = !listed && direct?.id === sessionId && !!direct.missing
  const lookupError = !listed && direct?.id === sessionId && direct.error ? direct.error : null
  const retryLookup = useCallback(() => {
    setDirect(null)
    setLookupAttempt(n => n + 1)
  }, [])

  const retryList = useCallback(() => {
    setLoading(true)
    void refresh()
  }, [refresh])
  const dismissStartError = useCallback(() => setStartError(null), [])
  const retryStart = lastStart ? () => { void start(lastStart) } : undefined

  return {
    sessions, projects, projectsLoading, loading, listError, starting, startError, retryStart, dismissStartError,
    start, newProjectSession, refresh, refreshAll, refreshProjects, retryList, activeSession, missing,
    lookupError, retryLookup,
  }
}
