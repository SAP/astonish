import { useCallback, useEffect, useMemo, useState } from 'react'
import { RotateCw, Search } from 'lucide-react'
import { disablePlugin, enablePlugin, getPlugin, listPlugins, type PluginCard as PluginCardData, type PluginListResponse } from '@/api/plugins'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import PluginCard from './PluginCard'
import PluginDetailSheet from './PluginDetailSheet'
import { SIGN_IN_UNAVAILABLE_MESSAGE, usePluginConnect } from './usePluginConnect'

interface PluginsViewProps {
  /** Plugin whose detail sheet is open, if any. */
  pluginKey?: string
  onOpenPlugin: (key: string) => void
  onClosePlugin: () => void
  /** Admin-only link from the empty state to the management view. */
  onOpenManage?: () => void
}

const GRID = 'grid grid-cols-1 gap-2 md:grid-cols-2 lg:grid-cols-3'
const UNCATEGORIZED = 'Other'

function useDebounced<T>(value: T, ms: number): T {
  const [v, setV] = useState(value)
  useEffect(() => {
    const t = setTimeout(() => setV(value), ms)
    return () => clearTimeout(t)
  }, [value, ms])
  return v
}

/** Group plugins by category in the API's category order; uncategorised plugins go last. */
function groupByCategory(plugins: PluginCardData[], categories: string[]): { name: string; items: PluginCardData[] }[] {
  const order = [...categories]
  const groups = new Map<string, PluginCardData[]>()
  for (const p of plugins) {
    const c = p.category || UNCATEGORIZED
    if (!order.includes(c)) order.push(c)
    groups.set(c, [...(groups.get(c) ?? []), p])
  }
  return order.filter(c => groups.has(c)).map(c => ({ name: c, items: groups.get(c) ?? [] }))
}

/** ChatGPT-style plugin catalog (Settings ▸ Personal ▸ Plugins). */
export default function PluginsView({ pluginKey, onOpenPlugin, onClosePlugin, onOpenManage }: PluginsViewProps) {
  const [data, setData] = useState<PluginListResponse | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [query, setQuery] = useState('')
  const debounced = useDebounced(query.trim(), 250)
  const [results, setResults] = useState<PluginCardData[] | null>(null)
  const [busyKey, setBusyKey] = useState<string | null>(null)
  const [actionError, setActionError] = useState<string | null>(null)
  const [actionNote, setActionNote] = useState<string | null>(null)
  const signIn = usePluginConnect()

  const load = useCallback(() => {
    setError(null)
    listPlugins()
      .then(setData)
      .catch((e: unknown) => setError(e instanceof Error ? e.message : String(e)))
  }, [])

  useEffect(() => {
    load()
  }, [load])

  useEffect(() => {
    if (!debounced) {
      setResults(null)
      return
    }
    let cancelled = false
    listPlugins(debounced)
      .then(r => { if (!cancelled) setResults(r.plugins) })
      .catch((e: unknown) => { if (!cancelled) setError(e instanceof Error ? e.message : String(e)) })
    return () => {
      cancelled = true
    }
  }, [debounced, data])

  const openPlugin = onOpenPlugin

  const runAction = async (key: string, fn: () => Promise<unknown>) => {
    setBusyKey(key)
    setActionError(null)
    setActionNote(null)
    try {
      await fn()
      load()
    } catch (e: unknown) {
      setActionError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusyKey(null)
    }
  }

  const handleEnable = (p: PluginCardData) => {
    // Open the sign-in popup synchronously in the click: browsers block
    // popups opened after awaited requests.
    let popup = p.components.sign_in ? signIn.openPopup() : null
    void runAction(p.key, async () => {
      try {
        const detail = await getPlugin(p.key)
        if (detail.variables.some(v => !v.set)) {
          openPlugin(p.key)
          return
        }
        const res = await enablePlugin(p.key, {})
        if ((res.sign_in?.length ?? 0) > 0) {
          const outcome = await signIn.connect(p.key, res.sign_in ?? [], { popup })
          popup = null
          if (outcome === 'cancelled') setActionNote('Sign-in was cancelled. Use Finish setup to connect.')
          if (outcome === 'unavailable') setActionNote(SIGN_IN_UNAVAILABLE_MESSAGE)
        }
      } finally {
        if (popup && !popup.closed) popup.close()
      }
    })
  }

  const handleDisable = (p: PluginCardData) => void runAction(p.key, () => disablePlugin(p.key))

  const isAdmin = !!data && (data.can_manage_platform || data.can_manage_org)
  const offered = useMemo(() => (data?.plugins ?? []).filter(p => p.state !== 'disabled_by_admin'), [data])
  const groups = useMemo(() => groupByCategory(offered, data?.categories ?? []), [offered, data])

  const renderGrid = (items: PluginCardData[]) => (
    <div className={GRID}>
      {items.map(p => (
        <PluginCard key={p.key} plugin={p} busy={busyKey === p.key} onOpen={openPlugin} onEnable={handleEnable} onDisable={handleDisable} />
      ))}
    </div>
  )

  const renderPlugins = () => {
    if (error) {
      return (
        <Alert variant="destructive">
          <AlertDescription className="flex items-center justify-between gap-2">
            <span>{error}</span>
            <Button variant="outline" size="sm" onClick={load}><RotateCw /> Retry</Button>
          </AlertDescription>
        </Alert>
      )
    }
    if (!data) {
      return (
        <div className={GRID} data-testid="plugins-loading">
          {Array.from({ length: 6 }, (_, i) => <Skeleton key={i} className="h-16 rounded-xl" />)}
        </div>
      )
    }
    if (debounced) {
      if (results === null) return <p className="text-sm text-muted-foreground">Searching…</p>
      if (results.length === 0) {
        return <p className="py-12 text-center text-sm text-muted-foreground">No plugins match “{debounced}”.</p>
      }
      return renderGrid(results)
    }
    if (offered.length === 0) {
      return (
        <div className="flex flex-col items-center gap-3 py-16 text-center">
          <p className="max-w-md text-sm text-muted-foreground">
            No plugins are available yet. Ask your administrator to enable a marketplace.
          </p>
          {isAdmin && onOpenManage && (
            <Button variant="outline" onClick={onOpenManage}>Open plugin management</Button>
          )}
        </div>
      )
    }
    return (
      <div className="space-y-8">
        {groups.map(g => (
          <section key={g.name} className="space-y-2">
            <h2 className="text-lg font-medium">{g.name}</h2>
            {renderGrid(g.items)}
          </section>
        ))}
      </div>
    )
  }

  const catalog = (
    <>
      <div className="relative">
        <Search className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted-foreground" />
        <Input className="pl-9" placeholder="Search plugins" aria-label="Search plugins" value={query} onChange={e => setQuery(e.target.value)} />
      </div>
      {(actionError || signIn.error) && (
        <Alert variant="destructive">
          <AlertDescription>{actionError || signIn.error}</AlertDescription>
        </Alert>
      )}
      {actionNote && (
        <Alert>
          <AlertDescription>{actionNote}</AlertDescription>
        </Alert>
      )}
      {renderPlugins()}
    </>
  )

  const sheet = <PluginDetailSheet pluginKey={pluginKey ?? null} onClose={onClosePlugin} onChanged={load} connector={signIn} />

  return (
    <div className="h-full overflow-y-auto">
      <div className="mx-auto max-w-5xl space-y-6 p-6">{catalog}</div>
      {sheet}
    </div>
  )
}
