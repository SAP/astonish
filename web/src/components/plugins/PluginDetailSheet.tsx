import { useEffect, useState, type ReactNode } from 'react'
import { ExternalLink, Loader2 } from 'lucide-react'
import {
  disablePlugin,
  disconnectPluginOAuth,
  enablePlugin,
  getPlugin,
  REASON_SIGN_IN_REQUIRED,
  type PluginDetail,
  type PluginMCPServer,
} from '@/api/plugins'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Sheet, SheetContent, SheetDescription, SheetFooter, SheetHeader, SheetTitle } from '@/components/ui/sheet'
import { Skeleton } from '@/components/ui/skeleton'
import PluginIcon from './PluginIcon'
import { SIGN_IN_UNAVAILABLE_MESSAGE, usePluginConnect, type ConnectOutcome, type UsePluginConnect } from './usePluginConnect'

interface PluginDetailSheetProps {
  pluginKey: string | null
  onClose: () => void
  onChanged: () => void
  /** Sign-in driver shared with the catalog; the sheet uses its own when omitted. */
  connector?: UsePluginConnect
}

function mcpBadge(server: PluginMCPServer): string {
  switch (server.status) {
    case 'requires_sandbox':
      return 'Requires sandbox'
    case 'needs_sign_in':
      return 'Sign-in required'
    case 'connected':
      return 'Connected'
    case 'needs_oauth':
      return 'Sign-in not supported yet'
    case 'unsupported_headers':
      return 'Custom headers not supported'
    default:
      return server.kind === 'remote' ? `Remote · ${server.host ?? ''}`.replace(/ · $/, '') : 'Runs in sandbox'
  }
}

function Section({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="space-y-2">
      <h3 className="text-sm font-medium text-foreground">{title}</h3>
      {children}
    </section>
  )
}

/** Manifest-supplied links are rendered only for http(s) URLs. */
function safeExternalHref(raw: string | undefined): string | null {
  if (!raw) return null
  try {
    const u = new URL(raw)
    return u.protocol === 'https:' || u.protocol === 'http:' ? u.href : null
  } catch {
    return null
  }
}

function ExtLink({ href, children }: { href: string; children: ReactNode }) {
  const safe = safeExternalHref(href)
  if (!safe) return null
  href = safe
  return (
    <a href={href} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1 text-primary hover:underline">
      {children}
      <ExternalLink className="size-3" />
    </a>
  )
}

/** Right-side detail sheet for one plugin: what it includes, where it comes from, and Enable/Disable. */
export default function PluginDetailSheet({ pluginKey, onClose, onChanged, connector }: PluginDetailSheetProps) {
  const own = usePluginConnect()
  const signIn = connector ?? own
  const [detail, setDetail] = useState<PluginDetail | null>(null)
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const [values, setValues] = useState<Record<string, string>>({})
  const [reload, setReload] = useState(0)
  const [note, setNote] = useState<string | null>(null)
  const [unavailableNotice, setUnavailableNotice] = useState(false)

  useEffect(() => {
    setNote(null)
    setUnavailableNotice(false)
  }, [pluginKey])

  useEffect(() => {
    if (!pluginKey) return
    let cancelled = false
    setLoading(true)
    setError(null)
    getPlugin(pluginKey)
      .then(d => {
        if (cancelled) return
        setDetail(d)
        setValues({})
      })
      .catch((e: unknown) => {
        if (!cancelled) setError(e instanceof Error ? e.message : String(e))
      })
      .finally(() => {
        if (!cancelled) setLoading(false)
      })
    return () => {
      cancelled = true
    }
  }, [pluginKey, reload])

  const d = detail && detail.key === pluginKey ? detail : null
  const name = d ? d.display_name || d.name : ''
  const missingVars = d ? d.variables.filter(v => !v.set && !(values[v.name] ?? '').trim()) : []
  const isOn = d?.state === 'enabled' || d?.state === 'needs_setup' || d?.state === 'disabled_by_admin' || (d?.state === 'unsupported' && !!d.user_enabled)
  const canEnable = d !== null && d.state !== 'disabled_by_admin' && d.state !== 'enabled' && d.state !== 'unsupported'
  const pendingServers = d ? d.mcp_servers.filter(m => m.connectable && m.status === 'needs_sign_in').map(m => m.name) : []
  const needsSignIn = d?.state === 'needs_setup' && d.reason === REASON_SIGN_IN_REQUIRED
  const isUnavailable = (server: string) => signIn.unavailable.includes(server) || signIn.unavailable.includes('*')

  const run = async (fn: () => Promise<unknown>) => {
    setBusy(true)
    setError(null)
    setNote(null)
    try {
      await fn()
      onChanged()
      setReload(n => n + 1)
    } catch (e: unknown) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }

  const afterConnect = (outcome: ConnectOutcome) => {
    if (outcome === 'cancelled') setNote('Sign-in was cancelled.')
    if (outcome === 'unavailable') setUnavailableNotice(true)
  }

  const connectServers = (servers: string[], popup?: Window | null) => {
    if (!d) return
    const key = d.key
    void run(async () => {
      const outcome = await signIn.connect(key, servers, { popup })
      afterConnect(outcome)
    })
  }

  const handleEnable = () => {
    if (!d) return
    const vars: Record<string, string> = {}
    for (const v of d.variables) {
      const val = (values[v.name] ?? '').trim()
      if (val) vars[v.name] = val
    }
    const key = d.key
    // Open the popup inside the click so the browser doesn't block it.
    let popup = pendingServers.length > 0 && missingVars.length === 0 ? signIn.openPopup() : null
    void run(async () => {
      try {
        const res = await enablePlugin(key, vars)
        if ((res.sign_in?.length ?? 0) > 0) {
          const outcome = await signIn.connect(key, res.sign_in ?? [], { popup })
          popup = null
          afterConnect(outcome)
        }
      } finally {
        if (popup && !popup.closed) popup.close()
      }
    })
  }

  return (
    <Sheet open={pluginKey !== null} onOpenChange={open => { if (!open) onClose() }}>
      <SheetContent side="right" className="w-full overflow-y-auto sm:max-w-md">
        <SheetHeader className="pr-10">
          <div className="flex items-center gap-3">
            {d && <PluginIcon name={name} iconDataUri={d.icon_data_uri} brandColor={d.brand_color} size={48} />}
            <div className="min-w-0">
              <SheetTitle className="truncate text-lg">{name || 'Plugin'}</SheetTitle>
              <SheetDescription>{d?.developer ?? d?.short_description ?? ''}</SheetDescription>
            </div>
          </div>
          {d && (d.category || (d.capabilities?.length ?? 0) > 0) && (
            <div className="flex flex-wrap gap-1 pt-1">
              {d.category && <Badge variant="outline">{d.category}</Badge>}
              {d.capabilities?.map(c => <Badge key={c} variant="secondary">{c}</Badge>)}
            </div>
          )}
        </SheetHeader>

        <div className="flex-1 space-y-5 px-4 text-sm">
          {loading && !d && (
            <div className="space-y-2" data-testid="plugin-detail-loading">
              <Skeleton className="h-4 w-3/4" />
              <Skeleton className="h-4 w-1/2" />
              <Skeleton className="h-20 w-full" />
            </div>
          )}
          {d && (
            <>
              {(d.long_description || d.short_description) && (
                <p className="whitespace-pre-line text-muted-foreground">{d.long_description || d.short_description}</p>
              )}
              {(d.default_prompts?.length ?? 0) > 0 && (
                <div className="flex flex-wrap gap-1">
                  {d.default_prompts?.map(p => <Badge key={p} variant="outline" className="whitespace-normal text-left">{p}</Badge>)}
                </div>
              )}

              <Section title="Includes">
                {d.skills.length === 0 && d.mcp_servers.length === 0 && (d.components.unsupported?.length ?? 0) === 0 && (
                  <p className="text-muted-foreground">Nothing to show.</p>
                )}
                {d.skills.length > 0 && (
                  <ul className="space-y-1" aria-label="Skills">
                    {d.skills.map(s => (
                      <li key={s.name}>
                        <span className="font-medium">{s.name}</span>
                        {s.description && <span className="text-muted-foreground"> — {s.description}</span>}
                      </li>
                    ))}
                  </ul>
                )}
                {d.mcp_servers.length > 0 && (
                  <ul className="space-y-1" aria-label="MCP servers">
                    {d.mcp_servers.map(m => (
                      <li key={m.name} className="space-y-1" data-testid={`plugin-mcp-${m.name}`}>
                        <div className="flex items-center justify-between gap-2">
                          <span className="truncate font-medium">{m.name}</span>
                          <div className="flex shrink-0 items-center gap-2">
                            {m.status !== 'sign_in_unavailable' && (
                              <Badge variant={m.status === 'ok' || m.status === 'connected' ? 'secondary' : 'outline'}>{mcpBadge(m)}</Badge>
                            )}
                            {m.status === 'connected' && isOn && (
                              <Button
                                size="sm"
                                variant="outline"
                                disabled={busy}
                                aria-label={`Disconnect ${m.name}`}
                                onClick={() => void run(() => disconnectPluginOAuth(d.key, m.name))}
                              >
                                Disconnect
                              </Button>
                            )}
                            {m.status === 'needs_sign_in' && m.connectable && isOn && d.state !== 'disabled_by_admin' && !isUnavailable(m.name) && (
                              <Button
                                size="sm"
                                disabled={busy}
                                aria-label={`Connect ${m.name}`}
                                onClick={() => connectServers([m.name], signIn.openPopup())}
                              >
                                Connect
                              </Button>
                            )}
                          </div>
                        </div>
                        {(m.status === 'sign_in_unavailable' || (m.status === 'needs_sign_in' && isUnavailable(m.name))) && (
                          <p className="text-xs text-muted-foreground">{SIGN_IN_UNAVAILABLE_MESSAGE}</p>
                        )}
                      </li>
                    ))}
                  </ul>
                )}
                {(d.components.unsupported?.length ?? 0) > 0 && (
                  <div className="flex flex-wrap items-center gap-1">
                    <span className="text-muted-foreground">Not supported:</span>
                    {d.components.unsupported?.map(u => <Badge key={u} variant="outline" className="text-muted-foreground">{u}</Badge>)}
                  </div>
                )}
              </Section>

              <Section title="Source">
                <dl className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1">
                  <dt className="text-muted-foreground">Marketplace</dt>
                  <dd>{d.source.marketplace || d.marketplace}</dd>
                  {d.source.repo && (<><dt className="text-muted-foreground">Repository</dt><dd><ExtLink href={`https://github.com/${d.source.repo}`}>{d.source.repo}</ExtLink></dd></>)}
                  {d.source.sha && (<><dt className="text-muted-foreground">Commit</dt><dd className="font-mono">{d.source.sha.slice(0, 7)}</dd></>)}
                  {d.source.version && (<><dt className="text-muted-foreground">Version</dt><dd>{d.source.version}</dd></>)}
                  {d.source.license && (<><dt className="text-muted-foreground">License</dt><dd>{d.source.license}</dd></>)}
                </dl>
                <div className="flex flex-wrap gap-3">
                  {d.source.homepage && <ExtLink href={d.source.homepage}>Homepage</ExtLink>}
                  {d.source.privacy_url && <ExtLink href={d.source.privacy_url}>Publisher privacy policy</ExtLink>}
                  {d.source.terms_url && <ExtLink href={d.source.terms_url}>Publisher terms</ExtLink>}
                </div>
              </Section>

              {d.variables.length > 0 && d.state !== 'disabled_by_admin' && (
                <Section title="Settings">
                  {d.variables.map(v => (
                    <div key={v.name} className="space-y-1">
                      <Label htmlFor={`plugin-var-${v.name}`}>{v.name}</Label>
                      <Input
                        id={`plugin-var-${v.name}`}
                        type="password"
                        autoComplete="off"
                        placeholder={v.set ? 'Saved — leave blank to keep' : 'Required'}
                        value={values[v.name] ?? ''}
                        onChange={e => setValues(prev => ({ ...prev, [v.name]: e.target.value }))}
                      />
                    </div>
                  ))}
                </Section>
              )}
            </>
          )}
          {note && <p className="text-sm text-muted-foreground" role="status">{note}</p>}
          {unavailableNotice && (
            <Alert>
              <AlertDescription>{SIGN_IN_UNAVAILABLE_MESSAGE}</AlertDescription>
            </Alert>
          )}
          {(error || signIn.error) && (
            <Alert variant="destructive">
              <AlertDescription>{error || signIn.error}</AlertDescription>
            </Alert>
          )}
        </div>

        {d && (
          <SheetFooter className="flex-row justify-end border-t border-border">
            {d.state === 'disabled_by_admin' && (
              <p className="mr-auto self-center text-xs text-muted-foreground">{d.reason || 'Disabled by admin'}</p>
            )}
            {d.state === 'unsupported' && (
              <p className="mr-auto self-center text-xs text-muted-foreground" data-testid="plugin-unsupported-reason">
                {d.reason || 'Not available in Astonish'}
              </p>
            )}
            {isOn && (
              <Button variant="outline" disabled={busy} onClick={() => void run(() => disablePlugin(d.key))}>
                Disable
              </Button>
            )}
            {needsSignIn && pendingServers.length > 0 && missingVars.length === 0 && !pendingServers.every(isUnavailable) && (
              <Button disabled={busy} onClick={() => connectServers(pendingServers.filter(s => !isUnavailable(s)), signIn.openPopup())}>
                {busy && <Loader2 className="animate-spin" />}
                Connect
              </Button>
            )}
            {canEnable && !needsSignIn && (
              <Button disabled={busy || missingVars.length > 0} onClick={handleEnable}>
                {busy && <Loader2 className="animate-spin" />}
                {d.state === 'needs_setup' ? 'Save' : 'Enable'}
              </Button>
            )}
          </SheetFooter>
        )}
      </SheetContent>
    </Sheet>
  )
}
