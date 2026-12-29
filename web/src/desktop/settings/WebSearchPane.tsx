import { useCallback, useEffect, useState } from 'react'
import { Check, KeyRound, Loader2 } from 'lucide-react'

import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import {
  clearWebSearch, configurePerplexity, getPerplexityOptions, getWebSearch, installWebSearch,
  type PerplexityOption, type WebSearchProvider, type WebSearchState,
} from '../localSettings'
import { errorText, NEXT_TURN_NOTE, PaneEmpty, PaneError, PaneLoading } from './paneParts'

export interface WebSearchPaneProps {
  onConfigChanged: () => void
}

const PERPLEXITY_ID = 'perplexity'

/** Settings → Web search: the providers of the TUI's /websearch. Keys are write-only. */
export default function WebSearchPane({ onConfigChanged }: WebSearchPaneProps) {
  const [state, setState] = useState<WebSearchState | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [keyFor, setKeyFor] = useState<string | null>(null)
  const [key, setKey] = useState('')
  const [busy, setBusy] = useState<string | null>(null)
  const [actionError, setActionError] = useState<string | null>(null)
  const [pxProvider, setPxProvider] = useState('')
  const [pxModel, setPxModel] = useState('')
  // Sonar options are loaded separately: listing them queries every provider.
  const [pxOptions, setPxOptions] = useState<PerplexityOption[] | null>(null)
  const [pxError, setPxError] = useState<string | null>(null)

  const load = useCallback(async () => {
    setError(null)
    try {
      setState(await getWebSearch())
    } catch (err) {
      setError(errorText(err))
    }
  }, [])
  useEffect(() => { void load() }, [load])

  const loadPerplexity = useCallback(async () => {
    setPxError(null)
    setPxOptions(null)
    try {
      setPxOptions(await getPerplexityOptions())
    } catch (err) {
      setPxError(errorText(err))
    }
  }, [])
  useEffect(() => { void loadPerplexity() }, [loadPerplexity])

  const run = async (id: string, fn: () => Promise<void>) => {
    setBusy(id)
    setActionError(null)
    try {
      await fn()
      setKeyFor(null)
      setKey('')
      onConfigChanged()
      await load()
    } catch (err) {
      setActionError(errorText(err))
    } finally {
      setBusy(null)
    }
  }

  if (error) return <div className="space-y-4"><Title /><PaneError message={error} onRetry={() => { void load() }} /></div>
  if (!state) return <div className="space-y-4"><Title /><PaneLoading /></div>

  const pxModels = pxOptions?.find(o => o.provider === pxProvider)?.models ?? []
  const row = (p: WebSearchProvider) => {
    const isPx = p.id === PERPLEXITY_ID
    return (
      <li key={p.id} aria-label={`Web search ${p.displayName}`} className="space-y-2 rounded-xl border border-border bg-card p-3">
        <div className="flex flex-wrap items-center gap-2">
          <span className="text-sm font-medium text-foreground">{p.displayName}</span>
          {p.active && <Badge variant="secondary">Active</Badge>}
          {p.requiresKey && p.installed && <span className="text-[11px] text-muted-foreground">API key set</span>}
          <div className="flex-1" />
          {p.requiresKey && p.installed && !p.active && (
            <Button size="sm" variant="ghost" disabled={busy !== null} onClick={() => { void run(p.id, () => installWebSearch(p.id, '')) }}>
              {busy === p.id ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Check className="size-3.5" aria-hidden />} Use
            </Button>
          )}
          {p.requiresKey && (
            <Button size="sm" variant="ghost" disabled={busy !== null} onClick={() => { setKeyFor(p.id); setKey(''); setActionError(null) }}>
              <KeyRound className="size-3.5" aria-hidden /> {p.installed ? 'Replace key' : 'Set up'}
            </Button>
          )}
        </div>
        <p className="text-xs text-muted-foreground">{p.description}</p>
        {keyFor === p.id && (
          <form className="flex items-center gap-2" onSubmit={e => { e.preventDefault(); void run(p.id, () => installWebSearch(p.id, key)) }}>
            <Input type="password" autoComplete="off" aria-label={`${p.displayName} API key`} placeholder="API key"
              value={key} onChange={e => setKey(e.target.value)} className="h-8 text-xs" />
            <Button size="sm" type="submit" disabled={!key.trim() || busy !== null}>
              {busy === p.id && <Loader2 className="size-3.5 animate-spin" aria-hidden />} Save
            </Button>
            <Button size="sm" variant="ghost" type="button" onClick={() => setKeyFor(null)}>Cancel</Button>
          </form>
        )}
        {isPx && state.perplexityProvider && state.perplexityModel && (
          <p className="text-xs text-muted-foreground">Uses <span className="font-mono">{state.perplexityProvider} · {state.perplexityModel}</span></p>
        )}
        {isPx && (
          pxError ? (
            <p role="alert" className="text-xs text-destructive">Could not list Sonar models: {pxError} <button type="button" className="underline" onClick={() => { void loadPerplexity() }}>Retry</button></p>
          ) : pxOptions === null ? (
            <p className="flex items-center gap-1.5 text-xs text-muted-foreground"><Loader2 className="size-3 animate-spin" aria-hidden /> Looking for Sonar models in your providers…</p>
          ) : pxOptions.length === 0 ? (
            <p className="text-xs text-muted-foreground">No configured provider offers Perplexity or Sonar models.</p>
          ) : (
            <div className="flex flex-wrap items-center gap-2">
              <Select value={pxProvider} onValueChange={v => { setPxProvider(v); setPxModel('') }}>
                <SelectTrigger aria-label="Perplexity provider" className="h-8 w-44 text-xs"><SelectValue placeholder="Provider" /></SelectTrigger>
                <SelectContent>{pxOptions.map(o => <SelectItem key={o.provider} value={o.provider}>{o.provider}</SelectItem>)}</SelectContent>
              </Select>
              <Select value={pxModel} onValueChange={setPxModel} disabled={!pxProvider}>
                <SelectTrigger aria-label="Perplexity model" className="h-8 w-56 text-xs"><SelectValue placeholder="Model" /></SelectTrigger>
                <SelectContent>{pxModels.map(m => <SelectItem key={m} value={m}>{m}</SelectItem>)}</SelectContent>
              </Select>
              <Button size="sm" disabled={!pxProvider || !pxModel || busy !== null}
                onClick={() => { void run(p.id, () => configurePerplexity(pxProvider, pxModel)) }}>
                {busy === p.id && <Loader2 className="size-3.5 animate-spin" aria-hidden />} Use
              </Button>
            </div>
          )
        )}
      </li>
    )
  }

  return (
    <div className="space-y-4">
      <div className="flex items-center justify-between">
        <Title />
        {state.active && (
          <Button size="sm" variant="outline" disabled={busy !== null} onClick={() => { void run('clear', clearWebSearch) }}>
            {busy === 'clear' && <Loader2 className="size-3.5 animate-spin" aria-hidden />} Turn off web search
          </Button>
        )}
      </div>
      {actionError && <PaneError message={actionError} />}
      {state.providers.length === 0 ? <PaneEmpty>No web search providers are available.</PaneEmpty> : <ul className="space-y-2">{state.providers.map(row)}</ul>}
      <p className="text-xs text-muted-foreground">{NEXT_TURN_NOTE}</p>
    </div>
  )
}

function Title() {
  return <h2 className="text-lg font-semibold text-foreground">Web search</h2>
}
