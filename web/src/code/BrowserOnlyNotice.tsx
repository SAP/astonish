import { ExternalLink } from 'lucide-react'

import { useCodeHost } from './codeHost'

export interface BrowserOnlyNoticeProps {
  /** What needs the browser, e.g. "the terminal". */
  what: string
  /** The web route to open (e.g. "/code/s/abc"). */
  route: string
  /** Replaces the default sentence. */
  message?: string
  /** Link label. Default "Open in browser". */
  action?: string
  /** Inline in a form or card instead of filling a pane. */
  inline?: boolean
}

/** Shown in place of a pane or control the host cannot run yet. */
export default function BrowserOnlyNotice({ what, route, message, action = 'Open in browser', inline = false }: BrowserOnlyNoticeProps) {
  const host = useCodeHost()
  const url = host.browserUrl(route)
  return (
    <div
      className={inline ? 'flex flex-wrap items-center gap-2 rounded-lg border border-border px-4 py-3' : 'flex h-full flex-col items-center justify-center gap-2 px-6 py-4 text-center'}
      data-testid="browser-only-notice"
    >
      <p className={inline ? 'text-xs text-muted-foreground' : 'max-w-xs text-xs text-muted-foreground'}>{message ?? `Open in the browser to use ${what} for now.`}</p>
      {url && (
        <a
          href={url}
          target="_blank"
          rel="noreferrer"
          onClick={host.openExternal ? e => { e.preventDefault(); host.openExternal?.(url) } : undefined}
          className="inline-flex items-center gap-1 text-xs font-medium text-primary hover:underline"
        >
          <ExternalLink className="size-3.5" aria-hidden />
          {action}
        </a>
      )}
    </div>
  )
}
