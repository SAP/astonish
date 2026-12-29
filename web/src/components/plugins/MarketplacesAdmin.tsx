import { useCallback, useEffect, useState } from 'react'
import { Loader2, Plus, RefreshCw, Trash2 } from 'lucide-react'
import {
  deleteMarketplace,
  listMarketplaces,
  syncMarketplace,
  updateMarketplace,
  type MarketplaceDTO,
  type PluginScope,
} from '@/api/plugins'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Switch } from '@/components/ui/switch'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import AddMarketplaceDialog from './AddMarketplaceDialog'

interface MarketplacesAdminProps {
  scope: PluginScope
  /** Called after a change that may alter the catalog (sync, enable, delete). */
  onChanged?: () => void
}

function relativeTime(iso: string, now: number = Date.now()): string {
  const t = Date.parse(iso)
  if (Number.isNaN(t)) return ''
  const s = Math.max(0, Math.round((now - t) / 1000))
  if (s < 45) return 'just now'
  const m = Math.round(s / 60)
  if (m < 60) return `${m} min ago`
  const h = Math.round(m / 60)
  if (h < 24) return `${h} h ago`
  return `${Math.round(h / 24)} d ago`
}

function StatusCell({ mp, syncing }: { mp: MarketplaceDTO; syncing: boolean }) {
  if (syncing) {
    return (
      <span className="inline-flex items-center gap-1 text-muted-foreground">
        <Loader2 className="size-3 animate-spin" /> Syncing…
      </span>
    )
  }
  if (mp.last_error) {
    return (
      <Tooltip>
        <TooltipTrigger asChild>
          <Badge variant="destructive" tabIndex={0}>Sync failed</Badge>
        </TooltipTrigger>
        <TooltipContent className="max-w-xs">{mp.last_error}</TooltipContent>
      </Tooltip>
    )
  }
  if (!mp.last_sync_at) return <span className="text-muted-foreground">Never synced</span>
  const sha = mp.resolved_sha ? mp.resolved_sha.slice(0, 7) : '—'
  return (
    <span className="text-muted-foreground">
      Synced · <span className="font-mono">{sha}</span> · {mp.plugin_count} plugins · {relativeTime(mp.last_sync_at)}
    </span>
  )
}

/** Admin table of marketplaces for one scope (platform or org). */
export default function MarketplacesAdmin({ scope, onChanged }: MarketplacesAdminProps) {
  const [items, setItems] = useState<MarketplaceDTO[] | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [syncing, setSyncing] = useState<Record<string, boolean>>({})
  const [adding, setAdding] = useState(false)
  const [confirmDelete, setConfirmDelete] = useState<MarketplaceDTO | null>(null)

  const load = useCallback(() => {
    listMarketplaces(scope)
      .then(setItems)
      .catch((e: unknown) => setError(e instanceof Error ? e.message : String(e)))
  }, [scope])

  useEffect(() => {
    load()
  }, [load])

  const replace = (mp: MarketplaceDTO | null | undefined) => {
    if (!mp) return
    setItems(prev => (prev ?? []).map(x => (x.name === mp.name ? mp : x)))
  }

  const doSync = async (name: string) => {
    setSyncing(s => ({ ...s, [name]: true }))
    setError(null)
    try {
      const res = await syncMarketplace(scope, name)
      replace(res.marketplace)
    } catch (e: unknown) {
      setError(e instanceof Error ? e.message : String(e))
      load()
    } finally {
      setSyncing(s => ({ ...s, [name]: false }))
      onChanged?.()
    }
  }

  const toggle = async (mp: MarketplaceDTO, enabled: boolean) => {
    setError(null)
    try {
      replace(await updateMarketplace(scope, mp.name, { enabled }))
      if (enabled) await doSync(mp.name)
      else onChanged?.()
    } catch (e: unknown) {
      setError(e instanceof Error ? e.message : String(e))
    }
  }

  const doDelete = async () => {
    if (!confirmDelete) return
    const name = confirmDelete.name
    setConfirmDelete(null)
    try {
      await deleteMarketplace(scope, name)
      setItems(prev => (prev ?? []).filter(x => x.name !== name))
      onChanged?.()
    } catch (e: unknown) {
      setError(e instanceof Error ? e.message : String(e))
    }
  }

  return (
    <div className="space-y-3">
      <div className="flex items-center justify-between">
        <h3 className="text-base font-medium">Marketplaces</h3>
        <Button size="sm" variant="outline" onClick={() => setAdding(true)}>
          <Plus /> Add marketplace
        </Button>
      </div>
      {error && (
        <Alert variant="destructive">
          <AlertDescription>{error}</AlertDescription>
        </Alert>
      )}
      {items === null ? (
        <p className="text-sm text-muted-foreground">Loading…</p>
      ) : items.length === 0 ? (
        <p className="text-sm text-muted-foreground">
          {scope === 'org' ? 'No organization marketplaces yet.' : 'No marketplaces configured.'}
        </p>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Name</TableHead>
              <TableHead>Repository</TableHead>
              <TableHead>Ref</TableHead>
              <TableHead>Enabled</TableHead>
              <TableHead>Status</TableHead>
              <TableHead className="text-right">Actions</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {items.map(mp => (
              <TableRow key={mp.name} data-testid={`marketplace-${mp.name}`}>
                <TableCell>
                  <div className="flex items-center gap-2">
                    <span className="font-medium">{mp.display_name || mp.name}</span>
                    {mp.builtin && <Badge variant="outline">Built-in</Badge>}
                  </div>
                </TableCell>
                <TableCell>
                  <a href={`https://github.com/${mp.repo}`} target="_blank" rel="noopener noreferrer" className="text-primary hover:underline">
                    {mp.repo}
                  </a>
                </TableCell>
                <TableCell className="font-mono text-xs">{mp.ref || 'default'}</TableCell>
                <TableCell>
                  <Switch
                    checked={mp.enabled}
                    aria-label={`Enable ${mp.display_name || mp.name}`}
                    onCheckedChange={v => void toggle(mp, v)}
                  />
                </TableCell>
                <TableCell className="text-xs">
                  {mp.enabled || mp.last_sync_at ? <StatusCell mp={mp} syncing={!!syncing[mp.name]} /> : <span className="text-muted-foreground">Disabled</span>}
                </TableCell>
                <TableCell className="text-right">
                  <div className="flex justify-end gap-1">
                    <Button size="sm" variant="ghost" disabled={!mp.enabled || !!syncing[mp.name]} onClick={() => void doSync(mp.name)}>
                      <RefreshCw /> Sync now
                    </Button>
                    {!mp.builtin && (
                      <Button size="icon-sm" variant="ghost" aria-label={`Delete ${mp.display_name || mp.name}`} onClick={() => setConfirmDelete(mp)}>
                        <Trash2 />
                      </Button>
                    )}
                  </div>
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}

      {adding && (
        <AddMarketplaceDialog
          scope={scope}
          onClose={() => setAdding(false)}
          onCreated={mp => {
            setAdding(false)
            setItems(prev => [...(prev ?? []), mp])
          }}
        />
      )}

      <Dialog open={confirmDelete !== null} onOpenChange={open => { if (!open) setConfirmDelete(null) }}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Delete marketplace?</DialogTitle>
            <DialogDescription>
              {confirmDelete?.display_name || confirmDelete?.name} and its plugins will be removed. Users who enabled them lose access.
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="outline" onClick={() => setConfirmDelete(null)}>Cancel</Button>
            <Button variant="destructive" onClick={() => void doDelete()}>Delete</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
