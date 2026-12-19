import { useState } from 'react'
import { Check, Loader2, Play } from 'lucide-react'

import { runMakeTarget } from '@/api/code'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'

export interface PinnedTargetsProps {
  sessionId: string
  pinned: string[]
  disabled?: boolean
  /** Called after a target was started. */
  onRan?: (target: string) => void
}

const VISIBLE = 4

type RunState = { status: 'running' } | { status: 'started' } | { status: 'error'; message: string }

/** Pinned Makefile targets as one-click Run buttons in the session header. */
export default function PinnedTargets({ sessionId, pinned, disabled, onRan }: PinnedTargetsProps) {
  const [expanded, setExpanded] = useState(false)
  const [state, setState] = useState<Record<string, RunState>>({})

  if (pinned.length === 0) return null

  const run = async (target: string) => {
    setState(s => ({ ...s, [target]: { status: 'running' } }))
    try {
      await runMakeTarget(sessionId, target)
      setState(s => ({ ...s, [target]: { status: 'started' } }))
      onRan?.(target)
      window.setTimeout(() => {
        setState(s => {
          if (s[target]?.status !== 'started') return s
          const next = { ...s }
          delete next[target]
          return next
        })
      }, 2000)
    } catch (e) {
      setState(s => ({ ...s, [target]: { status: 'error', message: e instanceof Error ? e.message : String(e) } }))
    }
  }

  const shown = expanded ? pinned : pinned.slice(0, VISIBLE)
  const hidden = pinned.length - VISIBLE
  return (
    <div className="flex flex-wrap items-center gap-1" data-testid="pinned-targets">
      {shown.map(t => {
        const st = state[t]
        return (
          <Button
            key={t}
            size="sm"
            variant="outline"
            aria-label={`Run ${t}`}
            title={st?.status === 'error' ? st.message : `make ${t}`}
            disabled={disabled || st?.status === 'running'}
            onClick={() => void run(t)}
            className="font-mono"
          >
            {st?.status === 'running' ? <Loader2 className="size-3.5 animate-spin" aria-hidden />
              : st?.status === 'started' ? <Check className="size-3.5" aria-hidden />
                : <Play className="size-3.5" aria-hidden />}
            {t}
            {st?.status === 'started' && <span className="font-sans text-[10px] text-muted-foreground">started</span>}
            {st?.status === 'error' && <span className={cn('inline-block size-1.5 rounded-full bg-destructive')} data-testid={`pinned-error-${t}`} aria-label="failed" />}
          </Button>
        )
      })}
      {hidden > 0 && (
        <Button size="sm" variant="ghost" aria-expanded={expanded} onClick={() => setExpanded(e => !e)}>
          {expanded ? 'Less' : `+${hidden}`}
        </Button>
      )}
    </div>
  )
}
