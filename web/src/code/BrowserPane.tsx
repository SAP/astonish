import { useEffect, useMemo, useState } from 'react'
import { Monitor } from 'lucide-react'

import { fetchCodeBrowserStatus, type CodeBrowserStatus } from '@/api/code'

export interface BrowserPaneProps {
  sessionId: string
  visible: boolean
}

const POLL_MS = 5000

/** KasmVNC view of the container browser — same viewer settings as BrowserView. */
function viewerUrlFor(proxyUrl: string): string {
  const url = new URL(proxyUrl, window.location.origin)
  const settings = new URLSearchParams(url.hash.slice(1))
  settings.set('resize', 'scale')
  url.hash = settings.toString()
  return url.toString()
}

export default function BrowserPane({ sessionId, visible }: BrowserPaneProps) {
  const [status, setStatus] = useState<CodeBrowserStatus | null>(null)

  useEffect(() => {
    if (!visible) return
    let cancelled = false
    const poll = async () => {
      try {
        const next = await fetchCodeBrowserStatus(sessionId)
        if (!cancelled) setStatus(next)
      } catch {
        if (!cancelled) setStatus(null)
      }
    }
    void poll()
    const timer = window.setInterval(() => { void poll() }, POLL_MS)
    return () => { cancelled = true; window.clearInterval(timer) }
  }, [sessionId, visible])

  const viewer = useMemo(() => (status?.view_available && status.proxy_url ? viewerUrlFor(status.proxy_url) : ''), [status])

  if (!viewer) {
    return (
      <div className="flex h-full flex-col items-center justify-center gap-3 px-6 text-center">
        <span className="flex size-12 items-center justify-center rounded-2xl bg-muted text-muted-foreground"><Monitor className="size-5" aria-hidden /></span>
        <p className="text-sm font-medium text-foreground">Container browser idle</p>
        <p className="max-w-xs text-xs text-muted-foreground">The container browser starts when the agent uses it.</p>
      </div>
    )
  }
  return (
    <div className="flex h-full min-h-0 flex-col">
      <p className="border-b border-border px-3 py-2 text-[11px] text-muted-foreground">Live view of the agent's browser — click inside to take over.</p>
      <iframe title="Container browser" src={viewer} className="h-full w-full flex-1 border-0 bg-black" />
    </div>
  )
}
