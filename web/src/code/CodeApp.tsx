import { useCallback, useEffect, useRef, useState } from 'react'
import { Loader2 } from 'lucide-react'

import { CODE_CLOUD_APP, createCodeSession, getCodeSession, listCodeSessions, type CodeSession } from '@/api/code'
import { buildPath } from '@/hooks/useHashRouter'
import CodeHome, { type StartRequest } from './CodeHome'
import CodeSessionView from './CodeSessionView'
import CodeSidebar from './CodeSidebar'
import { setPendingTurn } from './pendingTurn'
import { titleFrom } from './codeModes'

export interface CodeAppProps {
  theme: 'dark' | 'light'
  sessionId: string
  onNavigate: (path: string) => void
}

const POLL_MS = 5000

function needsPolling(sessions: CodeSession[]): boolean {
  return sessions.some(s => s.status === 'starting' || s.isRunning)
}

/** Shown while a deep-linked session loads, or when it no longer exists. */
export function CodeSessionPlaceholder({ session, missing }: { session?: CodeSession; missing?: boolean }) {
  if (missing) {
    return (
      <div className="flex h-full min-h-0 flex-col items-center justify-center gap-2 px-6 text-center">
        <p className="text-sm font-medium text-foreground">Session not found</p>
        <p className="text-xs text-muted-foreground">It may have been deleted. Start a new one from the sidebar.</p>
      </div>
    )
  }
  return (
    <div className="flex h-full min-h-0 flex-col items-center justify-center gap-3 px-6 text-center">
      <Loader2 className="size-5 animate-spin text-primary" aria-hidden />
      <div>
        <p className="text-sm font-medium text-foreground">{session?.title || 'Code session'}</p>
        <p className="mt-1 text-xs text-muted-foreground">Loading session…</p>
      </div>
    </div>
  )
}

export default function CodeApp({ theme, sessionId, onNavigate }: CodeAppProps) {
  const [sessions, setSessions] = useState<CodeSession[]>([])
  const [loading, setLoading] = useState(true)
  const [listError, setListError] = useState<string | null>(null)
  const [starting, setStarting] = useState(false)
  const [startError, setStartError] = useState<string | null>(null)
  const [lastStart, setLastStart] = useState<StartRequest | null>(null)
  const mounted = useRef(true)

  useEffect(() => {
    mounted.current = true
    return () => { mounted.current = false }
  }, [])

  const refresh = useCallback(async () => {
    try {
      const next = await listCodeSessions()
      if (!mounted.current) return
      setSessions(prev => {
        // Keep optimistic rows that the server does not know about yet.
        const optimistic = prev.filter(p => p.id.startsWith('pending-') && !next.some(n => n.id === p.id))
        return [...optimistic, ...next]
      })
      setListError(null)
    } catch (err) {
      if (mounted.current) setListError(err instanceof Error ? err.message : String(err))
    } finally {
      if (mounted.current) setLoading(false)
    }
  }, [])

  useEffect(() => { void refresh() }, [refresh])

  // Refresh when the active session changes (new session, deep link).
  useEffect(() => {
    if (sessionId) void refresh()
  }, [sessionId, refresh])

  const polling = needsPolling(sessions)
  useEffect(() => {
    if (!polling) return
    const timer = window.setInterval(() => { void refresh() }, POLL_MS)
    return () => window.clearInterval(timer)
  }, [polling, refresh])

  const start = useCallback(async (request: StartRequest) => {
    setLastStart(request)
    setStarting(true)
    setStartError(null)
    const title = titleFrom(request.text)
    const now = new Date().toISOString()
    const optimisticId = `pending-${Date.now()}`
    setSessions(prev => [{ id: optimisticId, title, status: 'starting', createdAt: now, updatedAt: now }, ...prev])
    try {
      const created = await createCodeSession(title)
      if (!mounted.current) return
      setPendingTurn({ sessionId: created.id, text: request.text, mode: request.mode, autoApprove: request.autoApprove })
      setSessions(prev => [created, ...prev.filter(s => s.id !== optimisticId && s.id !== created.id)])
      onNavigate(buildPath('code', { sessionId: created.id }))
    } catch (err) {
      if (!mounted.current) return
      setSessions(prev => prev.filter(s => s.id !== optimisticId))
      setStartError(err instanceof Error ? err.message : String(err))
    } finally {
      if (mounted.current) setStarting(false)
    }
  }, [onNavigate])

  const listed = sessions.find(s => s.id === sessionId)
  const [direct, setDirect] = useState<{ id: string; session?: CodeSession; missing?: boolean } | null>(null)
  useEffect(() => {
    if (!sessionId || listed || loading) return
    let cancelled = false
    getCodeSession(sessionId)
      .then(s => { if (!cancelled) setDirect({ id: sessionId, session: s }) })
      .catch(() => { if (!cancelled) setDirect({ id: sessionId, missing: true }) })
    return () => { cancelled = true }
  }, [sessionId, listed, loading])
  const activeSession = listed ?? (direct?.id === sessionId ? direct.session : undefined)
  const missing = !listed && direct?.id === sessionId && !!direct.missing

  return (
    <div className="flex h-full min-h-0 flex-1 bg-background" data-app={CODE_CLOUD_APP} data-mode={theme}>
      <CodeSidebar
        sessions={sessions}
        loading={loading}
        error={listError}
        activeId={sessionId}
        onNavigate={onNavigate}
        onRetry={() => { setLoading(true); void refresh() }}
      />
      <main className="flex min-w-0 flex-1 flex-col min-h-0">
        {sessionId ? (
          activeSession ? (
            <CodeSessionView
              key={sessionId}
              session={activeSession}
              theme={theme}
              onChanged={() => { void refresh() }}
              onNavigate={onNavigate}
            />
          ) : (
            <CodeSessionPlaceholder key={sessionId} missing={missing} />
          )
        ) : (
          <CodeHome
            onStart={req => { void start(req) }}
            starting={starting}
            error={startError}
            onRetry={lastStart ? () => { void start(lastStart) } : undefined}
            onDismissError={() => setStartError(null)}
          />
        )}
      </main>
    </div>
  )
}
