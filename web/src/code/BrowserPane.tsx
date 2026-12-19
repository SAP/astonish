import { useEffect, useMemo, useState } from 'react'
import { Loader2, Monitor, RotateCcw } from 'lucide-react'

import { fetchCodeBrowserStatus, startCodeBrowser, type CodeBrowserStatus } from '@/api/code'
import { Button } from '@/components/ui/button'

export interface BrowserPaneProps {
  sessionId: string
  visible: boolean
  /** The session container is running (a paused session has no browser). */
  running?: boolean
  /** Injectable for tests. */
  api?: { status: (id: string) => Promise<CodeBrowserStatus>; start: (id: string) => Promise<CodeBrowserStatus> }
}

const DEFAULT_API = { status: fetchCodeBrowserStatus, start: startCodeBrowser }
const POLL_MS = 5000

/** KasmVNC view of the container browser — same viewer settings as BrowserView. */
function viewerUrlFor(proxyUrl: string): string {
  const url = new URL(proxyUrl, window.location.origin)
  const settings = new URLSearchParams(url.hash.slice(1))
  settings.set('resize', 'scale')
  url.hash = settings.toString()
  return url.toString()
}

/**
 * The session's container browser. Opening the tab starts it when it is not
 * running, so the user can test inside the container without a tool call;
 * the agent's browser tools drive the same browser, so their actions show
 * here live.
 */
export default function BrowserPane({ sessionId, visible, running = true, api = DEFAULT_API }: BrowserPaneProps) {
  const [status, setStatus] = useState<CodeBrowserStatus | null>(null)
  const [starting, setStarting] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [attempt, setAttempt] = useState(0)

  // Wake the browser when the tab becomes visible.
  useEffect(() => {
    if (!visible || !running) return
    let cancelled = false
    setStarting(true)
    setError(null)
    api.start(sessionId)
      .then(next => { if (!cancelled) setStatus(next) })
      .catch(err => { if (!cancelled) setError(err instanceof Error ? err.message : String(err)) })
      .finally(() => { if (!cancelled) setStarting(false) })
    return () => { cancelled = true }
  }, [api, sessionId, visible, running, attempt])

  // Follow the browser while the tab is visible (idle release, agent restarts).
  useEffect(() => {
    if (!visible) return
    let cancelled = false
    const poll = async () => {
      try {
        const next = await api.status(sessionId)
        if (!cancelled) setStatus(next)
      } catch {
        /* keep the last state */
      }
    }
    const timer = window.setInterval(() => { void poll() }, POLL_MS)
    return () => { cancelled = true; window.clearInterval(timer) }
  }, [api, sessionId, visible])

  const viewer = useMemo(() => (status?.view_available && status.proxy_url ? viewerUrlFor(status.proxy_url) : ''), [status])

  if (viewer) {
    return (
      <div className="flex h-full min-h-0 flex-col">
        <p className="border-b border-border px-3 py-2 text-[11px] text-muted-foreground">Container browser — the agent's browser tools use this same window. Click inside to use it.</p>
        <iframe title="Container browser" src={viewer} className="h-full w-full flex-1 border-0 bg-black" />
      </div>
    )
  }

  return (
    <div className="flex h-full flex-col items-center justify-center gap-3 px-6 text-center" data-testid="browser-pane-idle">
      <span className="flex size-12 items-center justify-center rounded-2xl bg-muted text-muted-foreground">
        {starting ? <Loader2 className="size-5 animate-spin" aria-hidden /> : <Monitor className="size-5" aria-hidden />}
      </span>
      {!running ? (
        <>
          <p className="text-sm font-medium text-foreground">Session paused</p>
          <p className="max-w-xs text-xs text-muted-foreground">Resume the session to use its browser.</p>
        </>
      ) : error ? (
        <>
          <p className="text-sm font-medium text-foreground">The container browser did not start</p>
          <p className="max-w-sm break-words text-xs text-destructive" role="alert">{error}</p>
          <Button size="sm" variant="outline" onClick={() => setAttempt(n => n + 1)}><RotateCcw aria-hidden /> Try again</Button>
        </>
      ) : (
        <p className="text-sm font-medium text-foreground">Starting the container browser…</p>
      )}
    </div>
  )
}
