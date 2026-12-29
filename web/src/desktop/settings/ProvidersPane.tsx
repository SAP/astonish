import { useCallback, useEffect, useState } from 'react'
import { Loader2, Pencil, Plus, RotateCcw, Trash2, Zap } from 'lucide-react'

import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Skeleton } from '@/components/ui/skeleton'
import type { ConfigSummary } from '../localEngine'
import {
  deleteProvider, listProvidersWithStatus, ProviderAuth, providerTypes, testProvider,
  type ProviderEntry, type ProviderTestResult, type ProviderType,
} from '../localSettings'
import DefaultModelCard from './DefaultModelCard'
import ProviderForm, { TestResult } from './ProviderForm'

export const EMPTY_PROVIDERS_TEXT = 'No providers yet. Add one to start coding.'

export interface ProvidersPaneProps {
  config: ConfigSummary | null
  onConfigChanged: () => void
}

type FormState = { mode: 'create' } | { mode: 'edit'; entry: ProviderEntry } | null

/** Settings → Models & providers. */
export default function ProvidersPane({ config, onConfigChanged }: ProvidersPaneProps) {
  const [types, setTypes] = useState<ProviderType[]>([])
  const [providers, setProviders] = useState<ProviderEntry[] | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [storeError, setStoreError] = useState<string | null>(null)
  const [form, setForm] = useState<FormState>(null)
  const [results, setResults] = useState<Record<string, ProviderTestResult | 'testing'>>({})
  const [confirm, setConfirm] = useState<ProviderEntry | null>(null)
  const [deleting, setDeleting] = useState(false)
  const [deleteError, setDeleteError] = useState<string | null>(null)

  const load = useCallback(async () => {
    setError(null)
    try {
      const [t, p] = await Promise.all([providerTypes(), listProvidersWithStatus()])
      setTypes(t)
      setProviders(p.providers)
      setStoreError(p.credentialStoreError ?? null)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
  }, [])
  useEffect(() => { void load() }, [load])

  const changed = () => { void load(); onConfigChanged() }

  const test = async (name: string) => {
    setResults(r => ({ ...r, [name]: 'testing' }))
    try {
      const res = await testProvider({ name })
      setResults(r => ({ ...r, [name]: res }))
    } catch (err) {
      setResults(r => ({ ...r, [name]: { ok: false, message: err instanceof Error ? err.message : String(err) } }))
    }
  }

  const remove = async () => {
    if (!confirm) return
    setDeleting(true)
    setDeleteError(null)
    try {
      await deleteProvider(confirm.name)
      setConfirm(null)
      changed()
    } catch (err) {
      setDeleteError(err instanceof Error ? err.message : String(err))
    } finally {
      setDeleting(false)
    }
  }

  const typeName = (id: string) => types.find(t => t.id === id)?.displayName ?? id
  const authOf = (id: string) => types.find(t => t.id === id)?.auth

  return (
    <div className="space-y-4">
      <div className="flex items-center justify-between">
        <h2 className="text-lg font-semibold text-foreground">Models &amp; providers</h2>
        <Button size="sm" onClick={() => setForm({ mode: 'create' })} disabled={types.length === 0}><Plus className="size-4" aria-hidden /> Add provider</Button>
      </div>
      {error && (
        <div role="alert" className="space-y-2 rounded-xl border border-destructive/30 bg-destructive/10 p-3 text-sm text-destructive">
          <p>{error}</p>
          <Button size="sm" variant="outline" onClick={() => { void load() }}><RotateCcw className="size-3.5" aria-hidden /> Retry</Button>
        </div>
      )}
      {storeError && (
        <div role="alert" className="rounded-xl border border-[color:var(--warning,#b45309)]/40 bg-[color:var(--warning,#b45309)]/10 p-3 text-sm text-foreground">
          {storeError}
        </div>
      )}
      {!providers && !error && <div aria-label="Loading" className="space-y-2"><Skeleton className="h-16" /><Skeleton className="h-16" /></div>}
      {providers && providers.length === 0 && (
        <div className="rounded-xl border border-dashed border-border p-6 text-center text-sm text-muted-foreground">
          <p>{EMPTY_PROVIDERS_TEXT}</p>
          <Button className="mt-3" size="sm" onClick={() => setForm({ mode: 'create' })} disabled={types.length === 0}><Plus className="size-4" aria-hidden /> Add provider</Button>
        </div>
      )}
      {providers && providers.length > 0 && (
        <ul className="space-y-2">
          {providers.map(p => {
            const r = results[p.name]
            const hasSecret = Object.values(p.secretsSet).some(Boolean)
            return (
              <li key={p.name} className="space-y-2 rounded-xl border border-border bg-card p-3" aria-label={`Provider ${p.name}`}>
                <div className="flex flex-wrap items-center gap-2">
                  <span className="text-sm font-medium text-foreground">{p.name}</span>
                  <span className="text-xs text-muted-foreground">{typeName(p.type)}</span>
                  {p.isDefault && <Badge variant="secondary">Default</Badge>}
                  {hasSecret && <span className="text-[11px] text-muted-foreground">{authOf(p.type) === ProviderAuth.DeviceCode ? 'Signed in' : 'API key set'}</span>}
                  <div className="flex-1" />
                  <Button size="sm" variant="ghost" onClick={() => { void test(p.name) }} disabled={r === 'testing'}>
                    {r === 'testing' ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Zap className="size-3.5" aria-hidden />} Test
                  </Button>
                  <Button size="sm" variant="ghost" aria-label={`Edit ${p.name}`} onClick={() => setForm({ mode: 'edit', entry: p })}><Pencil className="size-3.5" aria-hidden /> Edit</Button>
                  <Button size="sm" variant="ghost" aria-label={`Delete ${p.name}`} onClick={() => { setDeleteError(null); setConfirm(p) }}><Trash2 className="size-3.5" aria-hidden /> Delete</Button>
                </div>
                {p.fields.base_url && <p className="truncate font-mono text-[11px] text-muted-foreground">{p.fields.base_url}</p>}
                {r && r !== 'testing' && <TestResult result={r} />}
              </li>
            )
          })}
        </ul>
      )}
      {providers && <DefaultModelCard providers={providers} config={config} onChanged={changed} />}
      {form && (
        <ProviderForm open mode={form.mode} types={types} entry={form.mode === 'edit' ? form.entry : undefined}
          onClose={() => setForm(null)} onSaved={() => { setForm(null); changed() }} />
      )}
      <Dialog open={!!confirm} onOpenChange={o => { if (!o && !deleting) setConfirm(null) }}>
        <DialogContent showCloseButton={false}>
          <DialogHeader>
            <DialogTitle>Delete {confirm?.name}?</DialogTitle>
            <DialogDescription>
              Its stored key is removed.{confirm?.isDefault ? ' You will need to choose another default model.' : ''}
            </DialogDescription>
          </DialogHeader>
          {deleteError && <p role="alert" className="text-xs text-destructive">{deleteError}</p>}
          <DialogFooter>
            <Button variant="ghost" onClick={() => setConfirm(null)} disabled={deleting}>Cancel</Button>
            <Button variant="destructive" onClick={() => { void remove() }} disabled={deleting}>Delete</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  )
}
