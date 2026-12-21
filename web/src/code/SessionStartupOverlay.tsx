import { useState } from 'react'
import { AlertCircle, Check, Circle, Loader2, RotateCcw, X } from 'lucide-react'

import type { CodeSession, CodeStartupStep } from '@/api/code'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'

export interface SessionStartupOverlayProps {
  session: CodeSession
  onRetry: () => Promise<void>
}

/** True while the session view should show the startup overlay. */
export function startupVisible(session: CodeSession): boolean {
  if (session.status === 'starting') return true
  return session.status === 'error' && !!session.startup && !session.startup.done
}

function StepIcon({ step }: { step: CodeStartupStep }) {
  switch (step.status) {
    case 'done':
      return <Check className="size-3.5 text-[color:var(--success)]" aria-hidden />
    case 'running':
      return <Loader2 className="size-3.5 animate-spin text-primary" aria-hidden />
    case 'failed':
      return <X className="size-3.5 text-destructive" aria-hidden />
    default:
      return <Circle className="size-2 fill-current text-muted-foreground/50" aria-hidden />
  }
}

/**
 * Card shown over the transcript while a session starts: the startup steps
 * from the server (one source of truth with the sidebar status), or the
 * failing step with its error and Retry.
 */
export default function SessionStartupOverlay({ session, onRetry }: SessionStartupOverlayProps) {
  const [retrying, setRetrying] = useState(false)
  const [retryError, setRetryError] = useState<string | null>(null)
  if (!startupVisible(session)) return null
  const startup = session.startup
  const failed = session.status === 'error' && !!startup?.error

  const retry = async () => {
    setRetrying(true)
    setRetryError(null)
    try {
      await onRetry()
    } catch (err) {
      setRetryError(err instanceof Error ? err.message : String(err))
    } finally {
      setRetrying(false)
    }
  }

  const failedLabel = failed ? startup?.steps.find(s => s.id === startup.failedStep)?.label : undefined

  return (
    <div className="absolute inset-0 z-20 flex items-center justify-center bg-background/70 p-6 backdrop-blur-[1px]" data-testid="session-startup-overlay">
      <div className="w-full max-w-sm rounded-2xl border border-border bg-card p-5 shadow-lg" role="status" aria-live="polite">
        <div className="flex items-center gap-2">
          {failed ? <AlertCircle className="size-4 text-destructive" aria-hidden /> : <Loader2 className="size-4 animate-spin text-primary" aria-hidden />}
          <h2 className="text-sm font-semibold text-foreground">{failed ? 'Session did not start' : 'Starting your session'}</h2>
        </div>
        {startup ? (
          <ol className="mt-4 space-y-2" aria-label="Startup steps">
            {startup.steps.map(step => (
              <li key={step.id} className={cn('flex items-center gap-2.5 text-[13px]', step.status === 'skipped' && 'opacity-50', step.status === 'pending' ? 'text-muted-foreground' : 'text-foreground')} data-status={step.status}>
                <span className="flex size-4 shrink-0 items-center justify-center"><StepIcon step={step} /></span>
                <span>{step.label}</span>
              </li>
            ))}
          </ol>
        ) : (
          <p className="mt-4 text-[13px] text-muted-foreground">Starting container…</p>
        )}
        {failed ? (
          <div className="mt-4 space-y-3">
            <p className="break-words rounded-lg bg-destructive/10 px-3 py-2 text-xs text-destructive" role="alert">
              {failedLabel ? `${failedLabel}: ` : ''}{startup?.error}
            </p>
            {retryError && <p className="text-xs text-destructive">{retryError}</p>}
            <Button size="sm" onClick={() => { void retry() }} disabled={retrying}>
              {retrying ? <Loader2 className="animate-spin" aria-hidden /> : <RotateCcw aria-hidden />} Retry
            </Button>
          </div>
        ) : (
          <p className="mt-4 text-[11px] leading-relaxed text-muted-foreground">Nothing is built or run on start — use Services to run Makefile targets.</p>
        )}
      </div>
    </div>
  )
}
