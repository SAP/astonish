import { useState } from 'react'
import { Check, Copy, RefreshCw } from 'lucide-react'

import { Button } from '@/components/ui/button'

/** Window event that opens the update dialog (the app menu sends the same). */
export const CHECK_UPDATES_EVENT = 'astonish:check-updates'

export interface AboutPaneProps {
  version: string
  configDir: string
}

/** Settings → About. */
export default function AboutPane({ version, configDir }: AboutPaneProps) {
  const [copied, setCopied] = useState(false)
  return (
    <div className="space-y-4">
      <h2 className="text-lg font-semibold text-foreground">About</h2>
      <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-2 text-sm">
        <dt className="text-muted-foreground">Version</dt>
        <dd className="font-mono text-foreground">{version || 'unknown'}</dd>
        <dt className="text-muted-foreground">Config folder</dt>
        <dd className="flex min-w-0 items-center gap-2">
          <span className="select-all break-all font-mono text-xs text-foreground">{configDir}</span>
          <Button size="sm" variant="ghost" aria-label="Copy config folder"
            onClick={() => { void navigator.clipboard?.writeText(configDir).then(() => setCopied(true)).catch(() => {}) }}>
            {copied ? <Check className="size-3.5" aria-hidden /> : <Copy className="size-3.5" aria-hidden />}
          </Button>
        </dd>
      </dl>
      <p className="text-xs text-muted-foreground">Shared with <code>astonish code</code>: providers, models, MCP servers and skills.</p>
      <Button size="sm" variant="outline" onClick={() => window.dispatchEvent(new CustomEvent(CHECK_UPDATES_EVENT))}>
        <RefreshCw className="size-3.5" aria-hidden /> Check for updates
      </Button>
    </div>
  )
}
