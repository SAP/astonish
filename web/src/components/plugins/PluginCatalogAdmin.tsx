import { useCallback, useEffect, useMemo, useState } from 'react'
import {
  approveUpdate,
  listCatalog,
  listMarketplaces,
  setAvailability,
  type CatalogPluginDTO,
  type MarketplaceDTO,
  type PluginAvailability,
  type PluginComponents,
  type PluginScope,
} from '@/api/plugins'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import PluginIcon from './PluginIcon'
import PluginOAuthSettingsDialog from './PluginOAuthSettingsDialog'

const ALL = '__all__'

interface PluginCatalogAdminProps {
  scope: PluginScope
  /** Bumped by the parent to force a reload (e.g. after a sync). */
  refreshKey?: number
}

function componentsLabel(c: PluginComponents): string {
  const parts: string[] = []
  if (c.skills > 0) parts.push(`Skills ${c.skills}`)
  if (c.mcp > 0) parts.push(`MCP ${c.mcp}`)
  if (c.runs_code) parts.push('Runs code')
  return parts.join(' · ') || '—'
}

function StatusBadge({ rec }: { rec: CatalogPluginDTO }) {
  if (rec.pending_digest) return <Badge variant="outline">Update needs review</Badge>
  if (rec.status === 'invalid') {
    return (
      <Tooltip>
        <TooltipTrigger asChild>
          <Badge variant="destructive" tabIndex={0}>Invalid</Badge>
        </TooltipTrigger>
        <TooltipContent className="max-w-xs">{rec.status_error || 'Invalid plugin'}</TooltipContent>
      </Tooltip>
    )
  }
  if (rec.status === 'removed_upstream') return <Badge variant="secondary">No longer in source</Badge>
  return <Badge variant="secondary">OK</Badge>
}

/** Admin table of a scope's plugin catalog with availability policy and update review. */
export default function PluginCatalogAdmin({ scope, refreshKey = 0 }: PluginCatalogAdminProps) {
  const [marketplace, setMarketplace] = useState<string>(ALL)
  const [query, setQuery] = useState('')
  const [items, setItems] = useState<CatalogPluginDTO[] | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [review, setReview] = useState<CatalogPluginDTO | null>(null)
  const [marketplaces, setMarketplaces] = useState<MarketplaceDTO[]>([])
  const [signIn, setSignIn] = useState<CatalogPluginDTO | null>(null)

  useEffect(() => {
    listMarketplaces(scope).then(setMarketplaces).catch(() => setMarketplaces([]))
  }, [scope, refreshKey])

  const load = useCallback(() => {
    listCatalog(scope, marketplace === ALL ? undefined : marketplace)
      .then(setItems)
      .catch((e: unknown) => setError(e instanceof Error ? e.message : String(e)))
  }, [scope, marketplace])

  useEffect(() => {
    load()
  }, [load, refreshKey])

  const visible = useMemo(() => {
    const q = query.trim().toLowerCase()
    if (!items || !q) return items ?? []
    return items.filter(r => `${r.display_name} ${r.name} ${r.category ?? ''}`.toLowerCase().includes(q))
  }, [items, query])

  const changeAvailability = async (rec: CatalogPluginDTO, availability: PluginAvailability) => {
    setError(null)
    const prev = rec.availability
    setItems(list => (list ?? []).map(r => (r.key === rec.key ? { ...r, availability } : r)))
    try {
      await setAvailability(scope, rec.key, availability)
    } catch (e: unknown) {
      setItems(list => (list ?? []).map(r => (r.key === rec.key ? { ...r, availability: prev } : r)))
      setError(e instanceof Error ? e.message : String(e))
    }
  }

  const approve = async () => {
    if (!review) return
    const key = review.key
    setReview(null)
    try {
      const updated = await approveUpdate(scope, key)
      setItems(list => (list ?? []).map(r => (r.key === key ? updated : r)))
    } catch (e: unknown) {
      setError(e instanceof Error ? e.message : String(e))
    }
  }

  const mpName = (name: string) => marketplaces.find(m => m.name === name)?.display_name || name

  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 className="text-base font-medium">Plugins</h3>
        <div className="flex items-center gap-2">
          <Select value={marketplace} onValueChange={setMarketplace}>
            <SelectTrigger size="sm" aria-label="Marketplace">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value={ALL}>All marketplaces</SelectItem>
              {marketplaces.map(m => <SelectItem key={m.name} value={m.name}>{m.display_name || m.name}</SelectItem>)}
            </SelectContent>
          </Select>
          <Input className="h-8 w-48" placeholder="Filter plugins" aria-label="Filter plugins" value={query} onChange={e => setQuery(e.target.value)} />
        </div>
      </div>
      {error && (
        <Alert variant="destructive">
          <AlertDescription>{error}</AlertDescription>
        </Alert>
      )}
      {items === null ? (
        <p className="text-sm text-muted-foreground">Loading…</p>
      ) : visible.length === 0 ? (
        <p className="text-sm text-muted-foreground">No plugins yet. Enable and sync a marketplace to populate the catalog.</p>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Plugin</TableHead>
              <TableHead>Marketplace</TableHead>
              <TableHead>Category</TableHead>
              <TableHead>Includes</TableHead>
              <TableHead>Status</TableHead>
              <TableHead>Availability</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {visible.map(rec => (
              <TableRow key={rec.key} data-testid={`catalog-${rec.key}`}>
                <TableCell>
                  <div className="flex items-center gap-2">
                    <PluginIcon name={rec.display_name || rec.name} iconDataUri={rec.icon_data_uri} brandColor={rec.brand_color} size={28} />
                    <span className="font-medium">{rec.display_name || rec.name}</span>
                  </div>
                </TableCell>
                <TableCell className="text-muted-foreground">{mpName(rec.marketplace)}</TableCell>
                <TableCell className="text-muted-foreground">{rec.category || '—'}</TableCell>
                <TableCell className="text-xs text-muted-foreground">{componentsLabel(rec.components)}</TableCell>
                <TableCell>
                  <div className="flex items-center gap-1">
                    <StatusBadge rec={rec} />
                    {rec.pending_digest && (
                      <Button size="sm" variant="ghost" onClick={() => setReview(rec)}>Review update</Button>
                    )}
                    {(rec.oauth_servers ?? 0) > 0 && (
                      <Button
                        size="sm"
                        variant="ghost"
                        aria-label={`Sign-in settings for ${rec.display_name || rec.name}`}
                        onClick={() => setSignIn(rec)}
                      >
                        Sign-in settings
                      </Button>
                    )}
                  </div>
                </TableCell>
                <TableCell>
                  <Select value={rec.availability} onValueChange={v => void changeAvailability(rec, v as PluginAvailability)}>
                    <SelectTrigger size="sm" aria-label={`Availability for ${rec.display_name || rec.name}`}>
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value="blocked">Blocked</SelectItem>
                      <SelectItem value="available">Available</SelectItem>
                    </SelectContent>
                  </Select>
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}

      {signIn && (
        <PluginOAuthSettingsDialog
          scope={scope}
          pluginKey={signIn.key}
          pluginName={signIn.display_name || signIn.name}
          open={signIn !== null}
          onOpenChange={open => { if (!open) setSignIn(null) }}
        />
      )}

      <Dialog open={review !== null} onOpenChange={open => { if (!open) setReview(null) }}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Review update: {review?.display_name || review?.name}</DialogTitle>
            <DialogDescription>{review?.pending_reason || 'This update changes executable content.'}</DialogDescription>
          </DialogHeader>
          {review && (
            <dl className="grid grid-cols-[auto_1fr_1fr] gap-x-4 gap-y-1 text-sm">
              <dt />
              <dd className="font-medium">Current</dd>
              <dd className="font-medium">Pending</dd>
              <dt className="text-muted-foreground">Version</dt>
              <dd>{review.version || '—'}</dd>
              <dd>{review.pending_version || '—'}</dd>
              <dt className="text-muted-foreground">Includes</dt>
              <dd>{componentsLabel(review.components)}</dd>
              <dd>{review.pending_components ? componentsLabel(review.pending_components) : '—'}</dd>
            </dl>
          )}
          <DialogFooter>
            <Button variant="outline" onClick={() => setReview(null)}>Cancel</Button>
            <Button onClick={() => void approve()}>Approve</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
