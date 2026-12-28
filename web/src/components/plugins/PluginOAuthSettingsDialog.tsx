import { useEffect, useState } from 'react'
import { Check, Copy, Loader2 } from 'lucide-react'
import {
  getPluginOAuthConfig,
  setPluginOAuthConfig,
  type PluginOAuthConfigInput,
  type PluginOAuthMode,
  type PluginOAuthServerConfig,
  type PluginScope,
} from '@/api/plugins'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Separator } from '@/components/ui/separator'

interface PluginOAuthSettingsDialogProps {
  scope: PluginScope
  pluginKey: string
  /** Shown in the title. */
  pluginName?: string
  open: boolean
  onOpenChange: (open: boolean) => void
}

/** Editable form state for one server. The client secret is write-only and never pre-filled. */
interface ServerForm {
  mode: PluginOAuthMode
  clientId: string
  secret: string
  clearSecret: boolean
  authorizeUrl: string
  tokenUrl: string
  scopes: string
}

function toForm(s: PluginOAuthServerConfig): ServerForm {
  return {
    mode: s.mode === 'static' ? 'static' : 'dynamic',
    clientId: s.client_id ?? '',
    secret: '',
    clearSecret: false,
    authorizeUrl: s.authorize_url ?? '',
    tokenUrl: s.token_url ?? '',
    scopes: (s.scopes ?? []).join(' '),
  }
}

function toBody(f: ServerForm): PluginOAuthConfigInput {
  const scopes = f.scopes.split(/[\s,]+/).map(s => s.trim()).filter(Boolean)
  const body: PluginOAuthConfigInput = { mode: f.mode, client_id: f.mode === 'static' ? f.clientId.trim() : '' }
  if (scopes.length > 0) body.scopes = scopes
  if (f.mode === 'static') {
    if (f.authorizeUrl.trim()) body.authorize_url = f.authorizeUrl.trim()
    if (f.tokenUrl.trim()) body.token_url = f.tokenUrl.trim()
    if (f.clearSecret) body.clear_secret = true
    else if (f.secret) body.client_secret = f.secret
  }
  return body
}

function ServerSection({
  server,
  form,
  saving,
  saved,
  error,
  onChange,
  onSave,
}: {
  server: PluginOAuthServerConfig
  form: ServerForm
  saving: boolean
  saved: boolean
  error: string | null
  onChange: (patch: Partial<ServerForm>) => void
  onSave: () => void
}) {
  const id = (field: string) => `plugin-oauth-${server.server}-${field}`
  const isStatic = form.mode === 'static'
  return (
    <section className="space-y-3" data-testid={`oauth-server-${server.server}`}>
      <div className="space-y-0.5">
        <h3 className="text-sm font-medium text-foreground">{server.server}</h3>
        <p className="break-all text-xs text-muted-foreground">{server.url}</p>
        {server.declared_scopes.length > 0 && (
          <p className="text-xs text-muted-foreground">Declared scopes: {server.declared_scopes.join(' ')}</p>
        )}
      </div>
      <div className="space-y-1">
        <Label htmlFor={id('mode')}>Client</Label>
        <Select value={form.mode} onValueChange={v => onChange({ mode: v as PluginOAuthMode })}>
          <SelectTrigger id={id('mode')} className="w-full" aria-label={`Client for ${server.server}`}>
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="dynamic">Automatic (dynamic registration)</SelectItem>
            <SelectItem value="static">Use this client</SelectItem>
          </SelectContent>
        </Select>
      </div>
      {isStatic && (
        <>
          <div className="space-y-1">
            <Label htmlFor={id('client-id')}>Client ID</Label>
            <Input id={id('client-id')} autoComplete="off" value={form.clientId} onChange={e => onChange({ clientId: e.target.value })} />
          </div>
          <div className="space-y-1">
            <Label htmlFor={id('secret')}>Client secret</Label>
            <Input
              id={id('secret')}
              type="password"
              autoComplete="new-password"
              placeholder={server.has_secret ? '•••• saved' : 'Optional'}
              value={form.secret}
              disabled={form.clearSecret}
              onChange={e => onChange({ secret: e.target.value })}
            />
            {server.has_secret && (
              <div className="flex items-center gap-2 pt-1">
                <Checkbox
                  id={id('clear-secret')}
                  checked={form.clearSecret}
                  onCheckedChange={v => onChange({ clearSecret: v === true, secret: '' })}
                />
                <Label htmlFor={id('clear-secret')} className="font-normal">Remove saved secret</Label>
              </div>
            )}
          </div>
          <div className="space-y-1">
            <Label htmlFor={id('authorize-url')}>Authorization URL</Label>
            <Input id={id('authorize-url')} placeholder="Discovered automatically" value={form.authorizeUrl} onChange={e => onChange({ authorizeUrl: e.target.value })} />
          </div>
          <div className="space-y-1">
            <Label htmlFor={id('token-url')}>Token URL</Label>
            <Input id={id('token-url')} placeholder="Discovered automatically" value={form.tokenUrl} onChange={e => onChange({ tokenUrl: e.target.value })} />
          </div>
        </>
      )}
      <div className="space-y-1">
        <Label htmlFor={id('scopes')}>Scopes</Label>
        <Input
          id={id('scopes')}
          placeholder={server.declared_scopes.length > 0 ? server.declared_scopes.join(' ') : 'Space-separated'}
          value={form.scopes}
          onChange={e => onChange({ scopes: e.target.value })}
        />
      </div>
      {error && (
        <Alert variant="destructive">
          <AlertDescription>{error}</AlertDescription>
        </Alert>
      )}
      <div className="flex items-center justify-end gap-2">
        {saved && <span className="text-xs text-muted-foreground" role="status">Saved</span>}
        <Button size="sm" disabled={saving || (isStatic && !form.clientId.trim())} onClick={onSave}>
          {saving && <Loader2 className="animate-spin" />}
          Save
        </Button>
      </div>
    </section>
  )
}

/** Admin dialog for the OAuth client used when users sign in to a plugin's MCP servers. */
export default function PluginOAuthSettingsDialog({ scope, pluginKey, pluginName, open, onOpenChange }: PluginOAuthSettingsDialogProps) {
  const [redirectUri, setRedirectUri] = useState('')
  const [servers, setServers] = useState<PluginOAuthServerConfig[] | null>(null)
  const [forms, setForms] = useState<Record<string, ServerForm>>({})
  const [loadError, setLoadError] = useState<string | null>(null)
  const [saving, setSaving] = useState<string | null>(null)
  const [saved, setSaved] = useState<Record<string, boolean>>({})
  const [errors, setErrors] = useState<Record<string, string | null>>({})
  const [copied, setCopied] = useState(false)

  useEffect(() => {
    if (!open) return
    let cancelled = false
    setServers(null)
    setLoadError(null)
    setErrors({})
    setSaved({})
    getPluginOAuthConfig(scope, pluginKey)
      .then(cfg => {
        if (cancelled) return
        setRedirectUri(cfg.redirect_uri)
        setServers(cfg.servers)
        setForms(Object.fromEntries(cfg.servers.map(s => [s.server, toForm(s)])))
      })
      .catch((e: unknown) => {
        if (!cancelled) setLoadError(e instanceof Error ? e.message : String(e))
      })
    return () => {
      cancelled = true
    }
  }, [open, scope, pluginKey])

  const update = (server: string, patch: Partial<ServerForm>) => {
    setForms(prev => ({ ...prev, [server]: { ...prev[server], ...patch } }))
    setSaved(prev => ({ ...prev, [server]: false }))
  }

  const save = async (server: string) => {
    const form = forms[server]
    if (!form) return
    setSaving(server)
    setErrors(prev => ({ ...prev, [server]: null }))
    try {
      const updated = await setPluginOAuthConfig(scope, pluginKey, server, toBody(form))
      const merged = { ...updated, declared_scopes: updated.declared_scopes ?? [], scopes: updated.scopes ?? [] }
      setServers(list => (list ?? []).map(s => (s.server === server ? merged : s)))
      setForms(prev => ({ ...prev, [server]: toForm(merged) }))
      setSaved(prev => ({ ...prev, [server]: true }))
    } catch (e: unknown) {
      setErrors(prev => ({ ...prev, [server]: e instanceof Error ? e.message : String(e) }))
    } finally {
      setSaving(null)
    }
  }

  const copy = async () => {
    try {
      await navigator.clipboard.writeText(redirectUri)
      setCopied(true)
      setTimeout(() => setCopied(false), 1500)
    } catch {
      setCopied(false)
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[85vh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>Sign-in settings{pluginName ? `: ${pluginName}` : ''}</DialogTitle>
          <DialogDescription>
            Choose how users sign in to this plugin's services. Use a specific client when the service doesn't support automatic registration.
          </DialogDescription>
        </DialogHeader>
        {loadError && (
          <Alert variant="destructive">
            <AlertDescription>{loadError}</AlertDescription>
          </Alert>
        )}
        {!loadError && servers === null && <p className="text-sm text-muted-foreground">Loading…</p>}
        {servers !== null && (
          <div className="space-y-4">
            <div className="space-y-1">
              <Label htmlFor="plugin-oauth-redirect-uri">Redirect URL</Label>
              <div className="flex items-center gap-2">
                <Input id="plugin-oauth-redirect-uri" readOnly value={redirectUri} className="font-mono text-xs" />
                <Button variant="outline" size="icon-sm" aria-label="Copy redirect URL" onClick={() => void copy()}>
                  {copied ? <Check /> : <Copy />}
                </Button>
              </div>
              <p className="text-xs text-muted-foreground">Register this URL with the provider when you create a client.</p>
            </div>
            {servers.length === 0 && <p className="text-sm text-muted-foreground">This plugin has no services that need sign-in.</p>}
            {servers.map((s, i) => (
              <div key={s.server} className="space-y-4">
                {i > 0 && <Separator />}
                <ServerSection
                  server={s}
                  form={forms[s.server] ?? toForm(s)}
                  saving={saving === s.server}
                  saved={!!saved[s.server]}
                  error={errors[s.server] ?? null}
                  onChange={patch => update(s.server, patch)}
                  onSave={() => void save(s.server)}
                />
              </div>
            ))}
          </div>
        )}
        <DialogFooter>
          <Button variant="outline" onClick={() => onOpenChange(false)}>Close</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
