import { useCallback, useEffect, useRef, useState } from 'react'
import { Loader2 } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { Switch } from '@/components/ui/switch'
import type { Repository } from '../localEngine'
import {
  buildCodegraph, CodegraphStatus, getCodegraphStatus, getCodeIntel, setCodeIntel,
  type CodegraphState, type CodeIntelState,
} from '../localSettings'
import { errorText, NEXT_TURN_NOTE, PaneEmpty, PaneError, PaneLoading } from './paneParts'

export const NPX_MISSING_TEXT = 'Requires Node.js (npx)'
const POLL_MS = 3000

const STATUS_LABEL: Record<string, string> = {
  [CodegraphStatus.None]: 'Not indexed',
  [CodegraphStatus.Building]: 'Indexing…',
  [CodegraphStatus.Ready]: 'Ready',
  [CodegraphStatus.Failed]: 'Failed',
  [CodegraphStatus.Unavailable]: 'Unavailable',
}

export interface CodeIntelPaneProps {
  repositories: Repository[]
  onConfigChanged: () => void
}

/** Settings → Code intelligence: tool toggles and per-repository CodeGraph index. */
export default function CodeIntelPane({ repositories, onConfigChanged }: CodeIntelPaneProps) {
  const [state, setState] = useState<CodeIntelState | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [toggleError, setToggleError] = useState<string | null>(null)
  const [index, setIndex] = useState<Record<string, CodegraphState | { error: string }>>({})
  const [starting, setStarting] = useState<string | null>(null)
  const mounted = useRef(true)
  useEffect(() => () => { mounted.current = false }, [])

  const load = useCallback(async () => {
    setError(null)
    try {
      setState(await getCodeIntel())
    } catch (err) {
      setError(errorText(err))
    }
  }, [])
  useEffect(() => { void load() }, [load])

  const refreshRepo = useCallback(async (id: string) => {
    try {
      const st = await getCodegraphStatus(id)
      if (mounted.current) setIndex(m => ({ ...m, [id]: st }))
    } catch (err) {
      if (mounted.current) setIndex(m => ({ ...m, [id]: { error: errorText(err) } }))
    }
  }, [])

  const repoIds = repositories.filter(r => !r.missing).map(r => r.id).join(',')
  useEffect(() => {
    for (const id of repoIds.split(',').filter(Boolean)) void refreshRepo(id)
  }, [repoIds, refreshRepo])

  const building = Object.entries(index).filter(([, s]) => 'status' in s && s.status === CodegraphStatus.Building).map(([id]) => id).join(',')
  useEffect(() => {
    if (!building) return
    const timer = window.setInterval(() => { for (const id of building.split(',')) void refreshRepo(id) }, POLL_MS)
    return () => window.clearInterval(timer)
  }, [building, refreshRepo])

  const toggle = async (patch: Partial<Pick<CodeIntelState, 'builtinTools' | 'codegraph'>>) => {
    if (!state) return
    const prev = state
    setToggleError(null)
    setState({ ...state, ...patch })
    try {
      setState(await setCodeIntel(patch))
      onConfigChanged()
    } catch (err) {
      setState(prev)
      setToggleError(errorText(err))
    }
  }

  const build = async (id: string) => {
    setStarting(id)
    try {
      await buildCodegraph(id)
      setIndex(m => ({ ...m, [id]: { status: CodegraphStatus.Building } }))
    } catch (err) {
      setIndex(m => ({ ...m, [id]: { error: errorText(err) } }))
    } finally {
      setStarting(null)
    }
  }

  return (
    <div className="space-y-4">
      <h2 className="text-lg font-semibold text-foreground">Code intelligence</h2>
      {error && <PaneError message={error} onRetry={() => { void load() }} />}
      {!state && !error && <PaneLoading />}
      {state && (
        <div className="space-y-2 rounded-xl border border-border bg-card p-3">
          <label className="flex items-center gap-3 text-sm">
            <Switch aria-label="Built-in code tools" checked={state.builtinTools} onCheckedChange={v => { void toggle({ builtinTools: v }) }} />
            <span className="text-foreground">Built-in code tools (repo map, definitions, references)</span>
          </label>
          <label className="flex items-center gap-3 text-sm">
            <Switch aria-label="CodeGraph" checked={state.codegraph} onCheckedChange={v => { void toggle({ codegraph: v }) }} />
            <span className="text-foreground">CodeGraph</span>
          </label>
          {!state.npxAvailable && <p className="text-xs text-[color:var(--warning,#b45309)]">{NPX_MISSING_TEXT}: CodeGraph runs through npx, which was not found on your login PATH.</p>}
          {toggleError && <p role="alert" className="text-xs text-destructive">{toggleError}</p>}
        </div>
      )}
      <section className="space-y-2">
        <h3 className="text-sm font-medium text-foreground">CodeGraph index</h3>
        {repositories.length === 0 ? <PaneEmpty>Add a folder to index it.</PaneEmpty> : (
          <ul className="divide-y divide-border rounded-xl border border-border bg-card">
            {repositories.map(r => {
              const st = index[r.id]
              const status = st && 'status' in st ? st.status : undefined
              const label = r.missing ? 'Folder missing' : st && 'error' in st && !('status' in st) ? 'Error' : status ? STATUS_LABEL[status] : '…'
              const detail = st ? ('status' in st ? st.error : st.error) : undefined
              const disabled = r.missing || status === CodegraphStatus.Building || status === CodegraphStatus.Unavailable || starting === r.id || !status
              return (
                <li key={r.id} aria-label={`Index ${r.name}`} className="flex items-center gap-3 p-3">
                  <div className="min-w-0 flex-1">
                    <p className="truncate text-sm text-foreground">{r.name}</p>
                    <p className="truncate font-mono text-[11px] text-muted-foreground">{r.path}</p>
                  </div>
                  <span className="flex items-center gap-1 text-xs text-muted-foreground" title={detail || undefined}>
                    {status === CodegraphStatus.Building && <Loader2 className="size-3 animate-spin" aria-hidden />}
                    {label}
                  </span>
                  <Button size="sm" variant="outline" disabled={disabled} onClick={() => { void build(r.id) }}>
                    {status === CodegraphStatus.Ready || status === CodegraphStatus.Failed ? 'Rebuild' : 'Build index'}
                  </Button>
                  {status === CodegraphStatus.Failed && detail && <span className="sr-only">{detail}</span>}
                </li>
              )
            })}
          </ul>
        )}
      </section>
      <p className="text-xs text-muted-foreground">{NEXT_TURN_NOTE}</p>
    </div>
  )
}
