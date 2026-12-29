import { useCallback, useEffect, useState } from 'react'
import { ExternalLink, Globe, Loader2, Lock, RotateCw } from 'lucide-react'

import { fetchCodePorts, type CodePort, type CodePortsResponse } from '@/api/code'
import { cn } from '@/lib/utils'

export interface PreviewPaneProps {
  sessionId: string
  visible: boolean
  /** Changes whenever the agent finishes a turn — triggers an immediate rescan. */
  refreshSignal: number
  /** Lists the running apps (defaults to the Code Cloud ports API). */
  scan?: (sessionId: string) => Promise<CodePortsResponse>
  /** Opens an app outside the pane (defaults to a new browser tab). */
  openExternal?: (port: CodePort) => void
  /** Text under "No app running yet". */
  emptyText?: string
  /** Text shown when the scan fails. */
  scanErrorText?: string
}

const POLL_MS = 3000
const DEFAULT_EMPTY_TEXT = 'When the agent starts a server it appears here automatically.'
const DEFAULT_SCAN_ERROR = 'Could not scan the container for running apps.'

function openInNewTab(port: CodePort) {
  window.open(port.previewUrl, '_blank', 'noopener')
}

export default function PreviewPane({
  sessionId, visible, refreshSignal, scan: scanPorts = fetchCodePorts, openExternal = openInNewTab,
  emptyText = DEFAULT_EMPTY_TEXT, scanErrorText = DEFAULT_SCAN_ERROR,
}: PreviewPaneProps) {
  const [ports, setPorts] = useState<CodePort[]>([])
  const [selected, setSelected] = useState<number | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [loaded, setLoaded] = useState(false)
  const [reloadKey, setReloadKey] = useState(0)
  // The token URL sets the preview cookie once; later reloads use the plain URL.
  const [exchanged, setExchanged] = useState<Record<number, boolean>>({})

  const scan = useCallback(async () => {
    try {
      const res = await scanPorts(sessionId)
      setPorts(res.ports)
      setError(null)
      setSelected(prev => (prev !== null && res.ports.some(p => p.port === prev)) ? prev : (res.ports[0]?.port ?? null))
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setLoaded(true)
    }
  }, [sessionId, scanPorts])

  useEffect(() => {
    if (!visible) return
    void scan()
    const timer = window.setInterval(() => { void scan() }, POLL_MS)
    return () => window.clearInterval(timer)
  }, [visible, scan, refreshSignal])

  const current = ports.find(p => p.port === selected)
  const src = current ? (exchanged[current.port] ? current.url : current.previewUrl) : ''
  // Reload always re-exchanges a fresh token: the preview cookie may have
  // been revoked (pause/resume) or expired while the pane stayed mounted.
  const reload = () => {
    if (current) setExchanged(prev => ({ ...prev, [current.port]: false }))
    setReloadKey(k => k + 1)
  }

  if (!loaded) {
    return <div className="flex h-full items-center justify-center"><Loader2 className="size-5 animate-spin text-primary" aria-label="Scanning ports" /></div>
  }
  if (error && ports.length === 0) {
    return (
      <div className="flex h-full flex-col items-center justify-center gap-2 text-center text-sm text-muted-foreground">
        <p>{scanErrorText}</p>
        <button type="button" className="text-xs font-medium text-primary hover:underline" onClick={() => { void scan() }}>Retry</button>
      </div>
    )
  }
  if (!current) {
    return (
      <div className="flex h-full flex-col items-center justify-center gap-3 px-6 text-center">
        <span className="flex size-12 items-center justify-center rounded-2xl bg-muted text-muted-foreground"><Globe className="size-5" aria-hidden /></span>
        <p className="text-sm font-medium text-foreground">No app running yet</p>
        <p className="max-w-xs text-xs text-muted-foreground">{emptyText}</p>
      </div>
    )
  }

  return (
    <div className="flex h-full min-h-0 flex-col">
      <div className="flex items-center gap-2 border-b border-border px-3 py-2">
        {ports.length > 1 && (
          <div className="flex gap-1" role="tablist" aria-label="Ports">
            {ports.map(p => (
              <button
                key={p.port}
                type="button"
                role="tab"
                aria-selected={p.port === selected}
                onClick={() => setSelected(p.port)}
                className={cn('rounded-full px-2 py-0.5 font-mono text-[11px] transition',
                  p.port === selected ? 'bg-primary/15 text-primary' : 'text-muted-foreground hover:bg-[color:var(--item-hover)]')}
              >
                :{p.port}
              </button>
            ))}
          </div>
        )}
        <div className="flex min-w-0 flex-1 items-center gap-1.5 rounded-lg bg-muted px-2.5 py-1">
          <Lock className="size-3 shrink-0 text-muted-foreground" aria-hidden />
          <span className="truncate font-mono text-[11px] text-muted-foreground" title={current.url}>{current.url}</span>
        </div>
        <button type="button" title="Reload" aria-label="Reload preview" onClick={reload}
          className="rounded-md p-1.5 text-muted-foreground transition hover:bg-[color:var(--item-hover)] hover:text-foreground">
          <RotateCw className="size-3.5" aria-hidden />
        </button>
        <button type="button" title="Open in new tab" aria-label="Open preview in new tab" onClick={() => openExternal(current)}
          className="rounded-md p-1.5 text-muted-foreground transition hover:bg-[color:var(--item-hover)] hover:text-foreground">
          <ExternalLink className="size-3.5" aria-hidden />
        </button>
      </div>
      <iframe
        key={`${current.port}-${reloadKey}`}
        title={`Preview of port ${current.port}`}
        src={src}
        onLoad={() => setExchanged(prev => prev[current.port] ? prev : { ...prev, [current.port]: true })}
        sandbox="allow-scripts allow-same-origin allow-forms allow-popups allow-modals"
        className="h-full w-full flex-1 border-0 bg-white"
      />
    </div>
  )
}
