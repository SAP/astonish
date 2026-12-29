import { useCallback, useEffect, useRef, useState } from 'react'

import { deleteSession, listSessions, renameSession, type LocalSession, type Repository } from './localEngine'

/** Sessions list refresh interval (sidebar rows, working spinners). */
export const SESSIONS_POLL_MS = 3000

export interface LocalSessions {
  /** Sessions per repository id, newest first. */
  byRepo: Record<string, LocalSession[]>
  /** Repository ids whose sessions were listed at least once. */
  loaded: Set<string>
  /** Adds (or moves to the top) a session the UI just created. */
  add: (repoId: string, session: LocalSession) => void
  /** Renames a session optimistically; rolls back and rethrows on error. */
  rename: (repoId: string, id: string, title: string) => Promise<void>
  /** Deletes a session; the row disappears once the engine confirms. */
  remove: (repoId: string, id: string) => Promise<void>
  refresh: () => Promise<void>
}

function newestFirst(list: LocalSession[]): LocalSession[] {
  return [...list].sort((a, b) => b.updatedAt.localeCompare(a.updatedAt))
}

/**
 * Lists every present repository's local sessions and keeps them fresh while
 * the app is open. One source for the sidebar rows, the working spinners and
 * the session view's title.
 */
export default function useLocalSessions(repositories: Repository[], onError: (err: unknown) => void): LocalSessions {
  const [byRepo, setByRepo] = useState<Record<string, LocalSession[]>>({})
  const [loaded, setLoaded] = useState<Set<string>>(() => new Set())
  const reposRef = useRef(repositories)
  useEffect(() => { reposRef.current = repositories }, [repositories])
  const errorRef = useRef(onError)
  useEffect(() => { errorRef.current = onError }, [onError])

  // Bumped when a rename or delete starts and when it ends: a poll that was
  // in flight across a mutation carries stale rows and is dropped (the next
  // poll is current), so it can neither resurrect a deleted row nor revert a
  // rename.
  const mutationGen = useRef(0)

  const refresh = useCallback(async () => {
    const repos = reposRef.current.filter(r => !r.missing)
    const gen = mutationGen.current
    const results = await Promise.allSettled(repos.map(r => listSessions(r.id)))
    if (gen !== mutationGen.current) return
    const next: Record<string, LocalSession[]> = {}
    let failure: unknown = null
    results.forEach((res, i) => {
      if (res.status === 'fulfilled') next[repos[i].id] = newestFirst(res.value)
      else failure = failure ?? res.reason
    })
    setByRepo(prev => {
      // Keep a just-created session that the engine does not list yet
      // (it has no messages until its first turn is stored).
      const merged = { ...prev }
      for (const [id, list] of Object.entries(next)) {
        const pending = (prev[id] ?? []).filter(s => s.messageCount === 0 && !list.some(x => x.id === s.id))
        merged[id] = [...pending, ...list]
      }
      return merged
    })
    setLoaded(prev => new Set([...prev, ...Object.keys(next)]))
    if (failure) errorRef.current(failure)
  }, [])

  useEffect(() => {
    if (repositories.length === 0) return
    void refresh()
    const timer = window.setInterval(() => { void refresh() }, SESSIONS_POLL_MS)
    return () => window.clearInterval(timer)
  }, [repositories, refresh])

  const add = useCallback((repoId: string, session: LocalSession) => {
    setByRepo(prev => ({ ...prev, [repoId]: [session, ...(prev[repoId] ?? []).filter(s => s.id !== session.id)] }))
  }, [])

  const byRepoRef = useRef(byRepo)
  useEffect(() => { byRepoRef.current = byRepo }, [byRepo])

  const rename = useCallback(async (repoId: string, id: string, title: string) => {
    const trimmed = title.trim()
    const previous = (byRepoRef.current[repoId] ?? []).find(s => s.id === id)?.title
    const setTitle = (t: string) => setByRepo(prev => ({
      ...prev,
      [repoId]: (prev[repoId] ?? []).map(s => (s.id === id ? { ...s, title: t } : s)),
    }))
    setTitle(trimmed)
    mutationGen.current++
    try {
      await renameSession(repoId, id, trimmed)
    } catch (err) {
      if (previous !== undefined) setTitle(previous)
      throw err
    } finally {
      mutationGen.current++
    }
  }, [])

  const remove = useCallback(async (repoId: string, id: string) => {
    mutationGen.current++
    try {
      await deleteSession(repoId, id)
      setByRepo(prev => ({ ...prev, [repoId]: (prev[repoId] ?? []).filter(s => s.id !== id) }))
    } finally {
      mutationGen.current++
    }
  }, [])

  return { byRepo, loaded, add, rename, remove, refresh }
}
