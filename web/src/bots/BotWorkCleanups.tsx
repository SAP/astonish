import { useState } from 'react'
import { AlertTriangle, Loader2, X } from 'lucide-react'

import { dismissBotWorkCleanup, type BotTeamView } from '@/api/bots'
import type { AgentWorkCleanupView } from '@/agents/types'
import { Button } from '@/components/ui/button'

export interface BotWorkCleanupsProps {
  botId: string
  cleanups: AgentWorkCleanupView[]
  /** The pack's outputs folder name (default outputs). */
  artifactsDir?: string
  /** Who takes the turns that retry (the Lead's label). */
  leadLabel?: string
  onTeamView: (view: BotTeamView) => void
}

function retryText(c: AgentWorkCleanupView, leadLabel: string): string {
  if (c.blocked) return 'Retrying cannot fix this. Fix it in the Computer tab, then dismiss.'
  if (c.nextAt) {
    const d = new Date(c.nextAt)
    if (!Number.isNaN(d.getTime())) return `Tried again on ${leadLabel}'s next turn after ${d.toLocaleTimeString()}.`
  }
  return `Tried again on ${leadLabel}'s next turn.`
}

/**
 * Deleted works whose files could not be removed yet: why, whether it is
 * retried, and Dismiss to stop waiting (the work's name is released).
 * Shown above the works, also when no work is left.
 */
export default function BotWorkCleanups({ botId, cleanups, artifactsDir, leadLabel = 'the Lead', onTeamView }: BotWorkCleanupsProps) {
  const [busy, setBusy] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)
  if (cleanups.length === 0) return null
  const dir = artifactsDir || 'outputs'
  const dismiss = async (work: string) => {
    setBusy(work)
    setError(null)
    try {
      onTeamView(await dismissBotWorkCleanup(botId, work))
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(null)
    }
  }
  return (
    <div className="space-y-2" data-testid="bot-works-cleanup">
      {cleanups.map(c => (
        <div key={c.work} role="status" data-testid={`bot-work-cleanup-${c.work}`}
          className={c.blocked ? 'flex gap-2 rounded-md border border-destructive/40 bg-destructive/5 px-3 py-2' : 'flex gap-2 rounded-md border border-border bg-muted/40 px-3 py-2'}>
          <AlertTriangle className={c.blocked ? 'mt-0.5 size-3.5 shrink-0 text-destructive' : 'mt-0.5 size-3.5 shrink-0 text-muted-foreground'} aria-hidden />
          <div className="min-w-0 flex-1 space-y-0.5">
            <p className="text-foreground">Files of the deleted work {c.work} ({dir}/{c.work}/) could not be removed yet.</p>
            {c.lastError && <p className="break-words text-muted-foreground">{c.lastError}</p>}
            <p className="text-muted-foreground">{retryText(c, leadLabel)}</p>
          </div>
          <Button size="sm" variant="ghost" className="h-6 shrink-0 px-1.5" disabled={busy === c.work}
            aria-label={`Dismiss file removal of ${c.work}`} onClick={() => { void dismiss(c.work) }}>
            {busy === c.work ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <X className="size-3.5" aria-hidden />} Dismiss
          </Button>
        </div>
      ))}
      {error && <p className="text-destructive" role="alert">{error}</p>}
    </div>
  )
}
