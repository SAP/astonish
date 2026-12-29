import { useCallback, useEffect, useState } from 'react'
import { Loader2, Pencil, Plus, Trash2, Zap } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { Switch } from '@/components/ui/switch'
import { cn } from '@/lib/utils'
import {
  deleteMcpServer, listMcpServers, McpTestStatus, McpTransport, setMcpServerEnabled, testMcpServer,
  type McpServer, type McpTestResult,
} from '../localSettings'
import McpServerForm from './McpServerForm'
import { ConfirmDialog, errorText, NEXT_TURN_NOTE, PaneEmpty, PaneError, PaneLoading } from './paneParts'

export const EMPTY_MCP_TEXT = 'No MCP servers yet.'

export interface McpServersPaneProps {
  onConfigChanged: () => void
}

type FormState = { server?: McpServer } | null

/** Settings → MCP servers: your servers and the built-in ones. */
export default function McpServersPane({ onConfigChanged }: McpServersPaneProps) {
  const [servers, setServers] = useState<McpServer[] | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [form, setForm] = useState<FormState>(null)
  const [results, setResults] = useState<Record<string, McpTestResult | 'testing'>>({})
  const [rowError, setRowError] = useState<Record<string, string>>({})
  const [confirm, setConfirm] = useState<McpServer | null>(null)
  const [deleting, setDeleting] = useState(false)
  const [deleteError, setDeleteError] = useState<string | null>(null)

  const load = useCallback(async () => {
    setError(null)
    try {
      setServers(await listMcpServers())
    } catch (err) {
      setError(errorText(err))
    }
  }, [])
  useEffect(() => { void load() }, [load])

  const changed = () => { void load(); onConfigChanged() }

  const toggle = async (s: McpServer, on: boolean) => {
    setRowError(e => ({ ...e, [s.name]: '' }))
    setServers(list => list?.map(x => (x.name === s.name ? { ...x, enabled: on } : x)) ?? list)
    try {
      await setMcpServerEnabled(s.name, on)
      onConfigChanged()
    } catch (err) {
      setServers(list => list?.map(x => (x.name === s.name ? { ...x, enabled: !on } : x)) ?? list)
      setRowError(e => ({ ...e, [s.name]: errorText(err) }))
    }
  }

  const test = async (name: string) => {
    setResults(r => ({ ...r, [name]: 'testing' }))
    try {
      const res = await testMcpServer(name)
      setResults(r => ({ ...r, [name]: res }))
    } catch (err) {
      setResults(r => ({ ...r, [name]: { status: McpTestStatus.Error, tools: [], error: errorText(err) } }))
    }
  }

  const remove = async () => {
    if (!confirm) return
    setDeleting(true)
    setDeleteError(null)
    try {
      await deleteMcpServer(confirm.name)
      setConfirm(null)
      changed()
    } catch (err) {
      setDeleteError(errorText(err))
    } finally {
      setDeleting(false)
    }
  }

  const row = (s: McpServer) => {
    const r = results[s.name]
    const dot = r === undefined || r === 'testing' ? 'bg-muted-foreground/40' : r.status === McpTestStatus.Healthy ? 'bg-[color:var(--success)]' : 'bg-destructive'
    const target = s.transport === McpTransport.Stdio ? [s.command, ...s.args].filter(Boolean).join(' ') : s.url
    return (
      <li key={s.name} aria-label={`MCP server ${s.name}`} className="space-y-1.5 rounded-xl border border-border bg-card p-3">
        <div className="flex flex-wrap items-center gap-2">
          <span aria-hidden className={cn('size-2 rounded-full', dot)} />
          <span className="text-sm font-medium text-foreground">{s.displayName || s.name}</span>
          <div className="flex-1" />
          <Switch aria-label={`Enable ${s.name}`} checked={s.enabled} onCheckedChange={v => { void toggle(s, v) }} />
          {!s.standard && (
            <>
              <Button size="sm" variant="ghost" onClick={() => { void test(s.name) }} disabled={r === 'testing'}>
                {r === 'testing' ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Zap className="size-3.5" aria-hidden />} Test
              </Button>
              <Button size="sm" variant="ghost" aria-label={`Edit ${s.name}`} onClick={() => setForm({ server: s })}><Pencil className="size-3.5" aria-hidden /> Edit</Button>
              <Button size="sm" variant="ghost" aria-label={`Delete ${s.name}`} onClick={() => { setDeleteError(null); setConfirm(s) }}><Trash2 className="size-3.5" aria-hidden /> Delete</Button>
            </>
          )}
        </div>
        {target && <p className="truncate font-mono text-[11px] text-muted-foreground">{target}</p>}
        {s.envKeys.length > 0 && <p className="text-[11px] text-muted-foreground">Environment: {s.envKeys.join(', ')}</p>}
        {r && r !== 'testing' && (
          r.status === McpTestStatus.Healthy
            ? <p className="text-xs text-[color:var(--success)]">✓ {r.tools.length} {r.tools.length === 1 ? 'tool' : 'tools'}</p>
            : <p role="alert" className="break-words text-xs text-destructive">✕ {r.error}</p>
        )}
        {rowError[s.name] && <p role="alert" className="text-xs text-destructive">{rowError[s.name]}</p>}
      </li>
    )
  }

  const mine = servers?.filter(s => !s.standard) ?? []
  const builtin = servers?.filter(s => s.standard) ?? []

  return (
    <div className="space-y-4">
      <div className="flex items-center justify-between">
        <h2 className="text-lg font-semibold text-foreground">MCP servers</h2>
        <Button size="sm" onClick={() => setForm({})}><Plus className="size-4" aria-hidden /> Add server</Button>
      </div>
      {error && <PaneError message={error} onRetry={() => { void load() }} />}
      {!servers && !error && <PaneLoading />}
      {servers && (
        <>
          <section className="space-y-2">
            <h3 className="text-sm font-medium text-foreground">Your servers</h3>
            {mine.length === 0 ? <PaneEmpty>{EMPTY_MCP_TEXT}</PaneEmpty> : <ul className="space-y-2">{mine.map(row)}</ul>}
          </section>
          {builtin.length > 0 && (
            <section className="space-y-2">
              <h3 className="text-sm font-medium text-foreground">Built-in</h3>
              <ul className="space-y-2">{builtin.map(row)}</ul>
            </section>
          )}
        </>
      )}
      <p className="text-xs text-muted-foreground">{NEXT_TURN_NOTE}</p>
      {form && <McpServerForm server={form.server} onClose={() => setForm(null)} onSaved={() => { setForm(null); changed() }} />}
      <ConfirmDialog open={!!confirm} title={`Delete ${confirm?.name ?? ''}?`} description="The server and its stored environment values are removed."
        confirmLabel="Delete" busy={deleting} error={deleteError} onConfirm={() => { void remove() }} onCancel={() => setConfirm(null)} />
    </div>
  )
}
