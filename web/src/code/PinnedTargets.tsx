import { useEffect, useState } from 'react'
import { Check, ChevronDown, Loader2, Play } from 'lucide-react'

import { runMakeTarget } from '@/api/code'
import { Button } from '@/components/ui/button'
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuSeparator, DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { cn } from '@/lib/utils'

export interface PinnedTargetsProps {
  sessionId: string
  /** Remembers the selected target per project. */
  projectId?: string
  pinned: string[]
  disabled?: boolean
  /** Called after a target was started. */
  onRan?: (target: string) => void
}

type RunState = { status: 'running' } | { status: 'started' } | { status: 'error'; message: string }

const selectedKey = (projectId?: string) => `astonish-code-pinned-target:${projectId ?? ''}`

function loadSelected(projectId?: string): string | null {
  try { return window.localStorage.getItem(selectedKey(projectId)) } catch { return null }
}

/**
 * Pinned Makefile targets as one compact header control: the button runs
 * the selected target, the menu lists every pin (choosing one runs it and
 * makes it the selected one).
 */
export default function PinnedTargets({ sessionId, projectId, pinned, disabled, onRan }: PinnedTargetsProps) {
  const [state, setState] = useState<Record<string, RunState>>({})
  const [selected, setSelected] = useState<string | null>(() => loadSelected(projectId))
  useEffect(() => { setSelected(loadSelected(projectId)) }, [projectId])

  if (pinned.length === 0) return null
  const current = selected && pinned.includes(selected) ? selected : pinned[0]

  const choose = (target: string) => {
    setSelected(target)
    try { window.localStorage.setItem(selectedKey(projectId), target) } catch { /* storage unavailable */ }
  }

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

  const icon = (t: string) => {
    const st = state[t]
    if (st?.status === 'running') return <Loader2 className="size-3.5 animate-spin" aria-hidden />
    if (st?.status === 'started') return <Check className="size-3.5" aria-hidden />
    return <Play className="size-3.5" aria-hidden />
  }
  const st = state[current]

  return (
    <div className="inline-flex items-center" data-testid="pinned-targets">
      <Button
        size="sm"
        variant="outline"
        aria-label={`Run ${current}`}
        title={st?.status === 'error' ? st.message : `make ${current}`}
        disabled={disabled || st?.status === 'running'}
        onClick={() => void run(current)}
        className={cn('max-w-[11rem] font-mono', pinned.length > 1 && 'rounded-r-none border-r-0')}
      >
        {icon(current)}
        <span className="truncate">{current}</span>
        {st?.status === 'started' && <span className="font-sans text-[10px] text-muted-foreground">started</span>}
        {st?.status === 'error' && <span className="inline-block size-1.5 shrink-0 rounded-full bg-destructive" data-testid={`pinned-error-${current}`} aria-label="failed" />}
      </Button>
      {pinned.length > 1 && (
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button size="sm" variant="outline" className="rounded-l-none px-1.5" aria-label="Pinned targets" title="Pinned Makefile targets" disabled={disabled}>
              <ChevronDown className="size-3.5" aria-hidden />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end" className="max-h-72 w-56 overflow-auto">
            <DropdownMenuLabel>Pinned targets</DropdownMenuLabel>
            <DropdownMenuSeparator />
            {pinned.map(t => {
              const s = state[t]
              return (
                <DropdownMenuItem
                  key={t}
                  aria-label={`Run ${t} from menu`}
                  disabled={s?.status === 'running'}
                  onSelect={() => { choose(t); void run(t) }}
                  title={s?.status === 'error' ? s.message : `make ${t}`}
                >
                  {icon(t)}
                  <span className="truncate font-mono text-xs">{t}</span>
                  {t === current && <span className="ml-auto text-[10px] text-muted-foreground">selected</span>}
                  {s?.status === 'error' && <span className="ml-auto inline-block size-1.5 rounded-full bg-destructive" aria-label="failed" />}
                </DropdownMenuItem>
              )
            })}
          </DropdownMenuContent>
        </DropdownMenu>
      )}
    </div>
  )
}
