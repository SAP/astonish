import { useEffect, useState } from 'react'
import { listOverrides, setOverride, type PluginOverrideDTO } from '@/api/plugins'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Switch } from '@/components/ui/switch'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'

/**
 * Read-only list of platform plugins offered to the current organization,
 * with a per-plugin "Hide in this organization" switch (org override).
 */
export default function InheritedPlatformPlugins() {
  const [items, setItems] = useState<PluginOverrideDTO[] | null>(null)
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    listOverrides()
      .then(setItems)
      .catch((e: unknown) => setError(e instanceof Error ? e.message : String(e)))
  }, [])

  const toggle = async (o: PluginOverrideDTO, hidden: boolean) => {
    setError(null)
    setItems(list => (list ?? []).map(x => (x.key === o.key ? { ...x, hidden } : x)))
    try {
      await setOverride(o.key, hidden)
    } catch (e: unknown) {
      setItems(list => (list ?? []).map(x => (x.key === o.key ? { ...x, hidden: o.hidden } : x)))
      setError(e instanceof Error ? e.message : String(e))
    }
  }

  return (
    <div className="space-y-3">
      {error && (
        <Alert variant="destructive">
          <AlertDescription>{error}</AlertDescription>
        </Alert>
      )}
      {items === null ? (
        error ? null : <p className="text-sm text-muted-foreground">Loading…</p>
      ) : items.length === 0 ? (
        <p className="text-sm text-muted-foreground">No platform plugins are offered to this organization.</p>
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Plugin</TableHead>
              <TableHead>Marketplace</TableHead>
              <TableHead>Category</TableHead>
              <TableHead>Hide in this organization</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {items.map(o => (
              <TableRow key={o.key}>
                <TableCell className="font-medium">{o.display_name || o.key}</TableCell>
                <TableCell className="text-muted-foreground">{o.marketplace}</TableCell>
                <TableCell className="text-muted-foreground">{o.category || '—'}</TableCell>
                <TableCell>
                  <Switch checked={o.hidden} aria-label={`Hide ${o.display_name || o.key}`} onCheckedChange={v => void toggle(o, v)} />
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
    </div>
  )
}
