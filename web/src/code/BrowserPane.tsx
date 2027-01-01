import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { ExternalLink, Loader2, Monitor, MonitorOff, Play, RotateCcw } from 'lucide-react'

import { fetchCodeBrowserStatus, startCodeBrowser, type CodeBrowserStatus } from '@/api/code'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'
import { BrowserViewerKind, persistentStatusError, resolveBrowserViewerUrl, type BrowserViewerKindId } from './browserView'

export interface BrowserPaneProps {
  sessionId: string
  visible: boolean
  /** The session container is running (a paused session has no browser). */
  running?: boolean
  /**
   * Bumped when the agent uses a browser tool: the pane launches the browser
   * (if needed) and shows it, so the agent's actions are visible live.
   */
  activitySignal?: number
  /**
   * Set while an agent asks the user to act in the browser (browser_request_human):
   * the reason shows above the viewer, which opens, and Done reports back.
   */
  humanRequest?: string
  /** The user finished the requested step. */
  onHumanDone?: () => void
  /** Done is being acknowledged by the server. */
  humanDoneBusy?: boolean
  /** Done was not acknowledged (the request stays). */
  humanDoneError?: string | null
  /** Shown under the toolbar: a limit of human steps on this deployment. */
  humanNotice?: string | null
  /** Whose computer this is (selects the desktop engine ticket scope); defaults to Bot. */
  viewerKind?: BrowserViewerKindId
  /** Injectable for tests. */
  api?: { status: (id: string) => Promise<CodeBrowserStatus>; start: (id: string) => Promise<CodeBrowserStatus> }
}

const DEFAULT_API = { status: fetchCodeBrowserStatus, start: startCodeBrowser }
const POLL_MS = 5000

const isRunning = (s: CodeBrowserStatus | null) => !!s && s.state === 'running' && s.view_available

/**
 * Computer pane: the session container's desktop. The browser in it is the
 * same one the agent's browser tools drive, so their actions show here live.
 * The user can launch it without a tool call to test inside the container.
 */
export default function BrowserPane({ sessionId, visible, running = true, activitySignal = 0, humanRequest, onHumanDone, humanDoneBusy = false, humanDoneError = null, humanNotice = null, viewerKind = BrowserViewerKind.Bot, api = DEFAULT_API }: BrowserPaneProps) {
  const [status, setStatus] = useState<CodeBrowserStatus | null>(null)
  const [starting, setStarting] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [shown, setShown] = useState(false)
  const [reload, setReload] = useState(0)
  const [statusError, setStatusError] = useState<string | null>(null)
  const [forSession, setForSession] = useState(sessionId)
  /**
   * Request generation: bumped when the session changes and when a launch
   * starts and finishes. A response is applied only while the generation it
   * was issued under is current, so a status poll that overlapped a launch (or
   * a reply for a previous session) cannot overwrite newer state.
   */
  const generation = useRef(0)

  // A different session: drop the previous session's state (render-time reset).
  if (forSession !== sessionId) {
    setForSession(sessionId)
    setStatus(null)
    setError(null)
    setStatusError(null)
    setShown(false)
    setStarting(false)
  }
  useLayoutEffect(() => { generation.current += 1 }, [sessionId])

  const launch = async () => {
    const gen = ++generation.current
    setStarting(true)
    setError(null)
    try {
      const next = await api.start(sessionId)
      if (gen !== generation.current) return
      setStatus(next)
      setStatusError(null)
      setShown(true)
    } catch (err) {
      if (gen !== generation.current) return
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      if (gen === generation.current) {
        generation.current += 1
        setStarting(false)
      }
    }
  }

  /** Reads the status; applies it only if no launch or session change happened meanwhile. */
  const readStatus = (onStatus?: (next: CodeBrowserStatus) => void) => {
    const gen = generation.current
    api.status(sessionId)
      .then(next => {
        if (gen !== generation.current) return
        setStatus(next)
        setStatusError(null)
        onStatus?.(next)
      })
      .catch((err: unknown) => {
        if (gen !== generation.current) return
        // Transient failures keep the last state; the poll retries.
        const message = persistentStatusError(err)
        if (message) setStatusError(message)
      })
  }
  const readStatusRef = useRef(readStatus)
  useLayoutEffect(() => { readStatusRef.current = readStatus })

  // Read the current state when the pane opens (never starts the browser).
  useEffect(() => {
    if (!visible || !running) return
    readStatusRef.current(next => { if (isRunning(next)) setShown(true) })
  }, [api, sessionId, visible, running])

  // The agent used a browser tool: show its browser.
  useEffect(() => {
    if (activitySignal > 0 && running) void launch()
  }, [activitySignal]) // eslint-disable-line react-hooks/exhaustive-deps

  // An agent asks for a human step: show its browser.
  useEffect(() => {
    if (humanRequest && running) void launch()
  }, [humanRequest]) // eslint-disable-line react-hooks/exhaustive-deps

  // Follow the browser while the pane is visible (idle release, agent restarts).
  useEffect(() => {
    if (!visible || !running) return
    const timer = window.setInterval(() => { readStatusRef.current() }, POLL_MS)
    return () => { window.clearInterval(timer) }
  }, [api, sessionId, visible, running])

  const live = isRunning(status)
  const proxyUrl = live ? status?.proxy_url ?? '' : ''
  // The viewer URL resolves asynchronously (the desktop app asks its engine
  // for a ticketed URL); a result for an older proxy URL or an older
  // Reconnect is never used. Reconnect drops the current URL (the iframe
  // unmounts and the resolving state shows) and resolves again (a desktop
  // ticket may have expired), so the old URL is never reloaded.
  const [resolved, setResolved] = useState<{ proxy: string; reload: number; url: string; error?: string } | null>(null)
  useEffect(() => {
    if (!proxyUrl) return
    let cancelled = false
    resolveBrowserViewerUrl(proxyUrl, viewerKind).then(
      url => { if (!cancelled) setResolved({ proxy: proxyUrl, reload, url }) },
      (err: unknown) => { if (!cancelled) setResolved({ proxy: proxyUrl, reload, url: '', error: err instanceof Error ? err.message : String(err) }) },
    )
    return () => { cancelled = true }
  }, [proxyUrl, reload, viewerKind])
  const current = proxyUrl && resolved?.proxy === proxyUrl && resolved.reload === reload ? resolved : null
  const viewer = current?.url ?? ''
  const viewerError = current?.error ?? null
  const resolving = !!proxyUrl && !current
  const stateLabel = !running ? 'paused' : starting ? 'starting' : live ? 'running' : statusError ? 'unavailable' : (status?.state && status.state !== 'running' ? status.state : 'not started')

  return (
    <div className="flex h-full min-h-0 flex-col">
      <div className="flex flex-wrap items-center gap-2 border-b border-border px-3 py-2">
        <span className="inline-flex items-center gap-1.5 text-xs font-medium text-foreground">
          <span className={cn('size-2 rounded-full', live ? 'bg-[color:var(--success)]' : starting ? 'bg-[color:var(--warning)]' : 'bg-muted-foreground/50')} aria-hidden />
          Browser
          <span className="font-normal text-muted-foreground" data-testid="browser-state">· {stateLabel}</span>
        </span>
        <div className="ml-auto flex items-center gap-1">
          {running && !live && !statusError && (
            <Button size="sm" onClick={() => { void launch() }} disabled={starting}>
              {starting ? <Loader2 className="animate-spin" aria-hidden /> : <Play aria-hidden />} Launch browser
            </Button>
          )}
          {running && live && !shown && (
            <Button size="sm" onClick={() => setShown(true)}><Monitor aria-hidden /> Show browser</Button>
          )}
          {running && live && shown && (viewer || viewerError) && (
            <>
              {viewer && <Button size="sm" variant="ghost" onClick={() => setReload(n => n + 1)} title="Reconnect the viewer"><RotateCcw aria-hidden /> Reconnect</Button>}
              <Button size="sm" variant="ghost" onClick={() => setShown(false)} title="Hide the viewer (the browser keeps running)"><MonitorOff aria-hidden /> Hide</Button>
              {viewer && (
                <Button size="sm" variant="ghost" asChild title="Open the viewer in a new window">
                  <a href={viewer} target="_blank" rel="noopener noreferrer"><ExternalLink aria-hidden /> Pop out</a>
                </Button>
              )}
            </>
          )}
        </div>
      </div>

      {humanNotice && running && (
        <div className="border-b border-border px-3 py-1.5 text-xs text-muted-foreground" role="note" data-testid="browser-human-notice">{humanNotice}</div>
      )}

      {humanRequest && running && (
        <div className="flex flex-wrap items-center gap-2 border-b border-border bg-[color:var(--warning-soft,var(--item-hover))] px-3 py-2 text-xs" role="status" data-testid="browser-human-request">
          <span className="min-w-0 flex-1 text-foreground"><span className="font-medium">Your turn:</span> {humanRequest}</span>
          {humanDoneError && <span className="text-destructive" role="alert">{humanDoneError}</span>}
          {onHumanDone && <Button size="sm" onClick={onHumanDone} disabled={humanDoneBusy}>{humanDoneBusy ? <Loader2 className="animate-spin" aria-hidden /> : null} Done</Button>}
        </div>
      )}

      {viewer && shown ? (
        <iframe title="Container browser" src={viewer} className="min-h-0 w-full flex-1 border-0 bg-black" />
      ) : (
        <div className="flex flex-1 flex-col items-center justify-center gap-3 px-6 text-center" data-testid="browser-pane-idle">
          <span className="flex size-12 items-center justify-center rounded-2xl bg-muted text-muted-foreground">
            {starting || (shown && resolving) ? <Loader2 className="size-5 animate-spin" aria-hidden /> : <Monitor className="size-5" aria-hidden />}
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
              <Button size="sm" variant="outline" onClick={() => { void launch() }}><RotateCcw aria-hidden /> Try again</Button>
            </>
          ) : starting ? (
            <p className="text-sm font-medium text-foreground">Starting the container browser…</p>
          ) : statusError && !live ? (
            <>
              <p className="text-sm font-medium text-foreground">Browser unavailable</p>
              <p className="max-w-sm break-words text-xs text-destructive" role="alert" data-testid="browser-status-error">{statusError}</p>
            </>
          ) : live && shown && resolving ? (
            <p className="text-sm font-medium text-foreground" data-testid="browser-resolving">Connecting to the browser…</p>
          ) : live && shown && viewerError ? (
            <>
              <p className="max-w-sm break-words text-sm font-medium text-foreground" role="alert" data-testid="browser-viewer-error">Couldn't connect to the browser: {viewerError}</p>
              <Button size="sm" variant="outline" onClick={() => setReload(n => n + 1)}><RotateCcw aria-hidden /> Reconnect</Button>
            </>
          ) : live ? (
            <>
              <p className="text-sm font-medium text-foreground">The browser is running</p>
              <p className="max-w-xs text-xs text-muted-foreground">Show it to watch the agent or use it yourself.</p>
            </>
          ) : (
            <>
              <p className="text-sm font-medium text-foreground">Browser not running</p>
              <p className="max-w-xs text-xs text-muted-foreground">Launch it to test inside the container. It also starts when the agent uses a browser tool, and you can watch it here.</p>
            </>
          )}
        </div>
      )}
    </div>
  )
}
