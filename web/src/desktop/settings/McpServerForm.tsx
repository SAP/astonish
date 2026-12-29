import { useState } from 'react'
import { Loader2, Plus, Trash2 } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Textarea } from '@/components/ui/textarea'
import { cn } from '@/lib/utils'
import { EngineError } from '../localEngine'
import {
  createMcpServer, McpTransport, updateMcpServer,
  type McpEnvInput, type McpServer, type McpServerInput, type McpTransportId,
} from '../localSettings'
import { errorText } from './paneParts'

const NAME_RE = /^[A-Za-z0-9._-]{1,64}$/

const TRANSPORTS: Array<{ id: McpTransportId; label: string }> = [
  { id: McpTransport.Stdio, label: 'Command (stdio)' },
  { id: McpTransport.SSE, label: 'SSE' },
  { id: McpTransport.HTTP, label: 'HTTP' },
]

/** One environment row; stored rows keep their value until replaced. */
interface EnvRow {
  id: number
  key: string
  value: string
  stored: boolean
}

export interface McpServerFormProps {
  /** The server to edit; absent = create. */
  server?: McpServer
  onClose: () => void
  onSaved: () => void
}

let rowSeq = 0

/** Add or edit an MCP server. Environment values are write-only. */
export default function McpServerForm({ server, onClose, onSaved }: McpServerFormProps) {
  const editing = !!server
  const [name, setName] = useState(server?.name ?? '')
  const [transport, setTransport] = useState<McpTransportId>(server?.transport ?? McpTransport.Stdio)
  const [command, setCommand] = useState(server?.command ?? '')
  const [args, setArgs] = useState((server?.args ?? []).join('\n'))
  const [url, setUrl] = useState(server?.url ?? '')
  const [env, setEnv] = useState<EnvRow[]>(() => (server?.envKeys ?? []).map(k => ({ id: ++rowSeq, key: k, value: '', stored: true })))
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState<string | null>(null)

  const stdio = transport === McpTransport.Stdio
  const nameOk = editing || NAME_RE.test(name)
  const valid = nameOk && (stdio ? command.trim() !== '' : /^https?:\/\/\S+$/.test(url.trim())) && env.every(r => r.key.trim() !== '')

  const updateRow = (id: number, patch: Partial<EnvRow>) => setEnv(rows => rows.map(r => (r.id === id ? { ...r, ...patch } : r)))

  const save = async () => {
    setSaving(true)
    setError(null)
    const input: McpServerInput = { transport }
    if (stdio) {
      input.command = command.trim()
      input.args = args.split('\n').map(a => a.trim()).filter(Boolean)
      input.env = env.map<McpEnvInput>(r => (r.stored ? { key: r.key.trim(), keep: true } : { key: r.key.trim(), value: r.value }))
    } else {
      input.url = url.trim()
    }
    if (editing) input.enabled = server.enabled
    try {
      if (editing) await updateMcpServer(server.name, input)
      else await createMcpServer(name, input)
      onSaved()
    } catch (err) {
      setError(err instanceof EngineError && err.status === 409 ? 'An MCP server with this name already exists' : errorText(err))
    } finally {
      setSaving(false)
    }
  }

  return (
    <Dialog open onOpenChange={o => { if (!o && !saving) onClose() }}>
      <DialogContent className="max-w-lg">
        <DialogHeader>
          <DialogTitle>{editing ? `Edit ${server.name}` : 'Add MCP server'}</DialogTitle>
          <DialogDescription>Servers are shared with astonish code.</DialogDescription>
        </DialogHeader>
        <form className="space-y-3" onSubmit={e => { e.preventDefault(); if (valid && !saving) void save() }}>
          {!editing && (
            <div className="space-y-1">
              <Label htmlFor="mcp-name">Name</Label>
              <Input id="mcp-name" value={name} onChange={e => setName(e.target.value)} className="h-8 text-xs" aria-invalid={name !== '' && !nameOk} />
              {name !== '' && !nameOk && <p className="text-[11px] text-destructive">Use 1–64 letters, digits, dots, dashes or underscores.</p>}
            </div>
          )}
          <div role="radiogroup" aria-label="Transport" className="inline-flex rounded-lg border border-border p-0.5">
            {TRANSPORTS.map(t => (
              <button key={t.id} type="button" role="radio" aria-checked={transport === t.id} onClick={() => setTransport(t.id)}
                className={cn('rounded-md px-3 py-1 text-xs font-medium transition', transport === t.id ? 'bg-primary text-primary-foreground' : 'text-muted-foreground hover:text-foreground')}>
                {t.label}
              </button>
            ))}
          </div>
          {stdio ? (
            <>
              <div className="space-y-1">
                <Label htmlFor="mcp-command">Command</Label>
                <Input id="mcp-command" value={command} onChange={e => setCommand(e.target.value)} placeholder="npx" className="h-8 font-mono text-xs" />
              </div>
              <div className="space-y-1">
                <Label htmlFor="mcp-args">Arguments (one per line)</Label>
                <Textarea id="mcp-args" value={args} onChange={e => setArgs(e.target.value)} rows={3} className="font-mono text-xs" />
              </div>
              <div className="space-y-1.5">
                <div className="flex items-center justify-between">
                  <span className="text-sm font-medium text-foreground">Environment</span>
                  <Button type="button" size="sm" variant="ghost" onClick={() => setEnv(rows => [...rows, { id: ++rowSeq, key: '', value: '', stored: false }])}>
                    <Plus className="size-3.5" aria-hidden /> Add variable
                  </Button>
                </div>
                {env.map((r, i) => (
                  <div key={r.id} className="flex items-center gap-2">
                    <Input aria-label={`Variable ${i + 1} name`} value={r.key} disabled={r.stored} onChange={e => updateRow(r.id, { key: e.target.value })} placeholder="NAME" className="h-8 w-40 font-mono text-xs" />
                    {r.stored ? (
                      <>
                        <span className="flex-1 text-xs text-muted-foreground">Stored</span>
                        <Button type="button" size="sm" variant="ghost" onClick={() => updateRow(r.id, { stored: false, value: '' })}>Replace</Button>
                      </>
                    ) : (
                      <Input aria-label={`Variable ${i + 1} value`} type="password" autoComplete="off" value={r.value} onChange={e => updateRow(r.id, { value: e.target.value })} placeholder="value" className="h-8 flex-1 font-mono text-xs" />
                    )}
                    <Button type="button" size="sm" variant="ghost" aria-label={`Remove variable ${i + 1}`} onClick={() => setEnv(rows => rows.filter(x => x.id !== r.id))}>
                      <Trash2 className="size-3.5" aria-hidden />
                    </Button>
                  </div>
                ))}
              </div>
            </>
          ) : (
            <div className="space-y-1">
              <Label htmlFor="mcp-url">URL</Label>
              <Input id="mcp-url" value={url} onChange={e => setUrl(e.target.value)} placeholder="https://example.com/mcp" className="h-8 font-mono text-xs" />
            </div>
          )}
          {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onClose} disabled={saving}>Cancel</Button>
            <Button type="submit" disabled={!valid || saving}>{saving && <Loader2 className="size-3.5 animate-spin" aria-hidden />} Save</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
