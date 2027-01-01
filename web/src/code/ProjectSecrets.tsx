import { useCallback, useEffect, useState, type CSSProperties } from 'react'
import { Eye, EyeOff, KeyRound, Loader2, Pencil, Plus, RotateCcw, Trash2 } from 'lucide-react'

import {
  getProjectSecrets, provideProjectSecret, saveProjectSecretRequirements,
  type CodeProjectSecrets, type CodeSecretRequirement, type CodeSecretView,
} from '@/api/code'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { Textarea } from '@/components/ui/textarea'
import { cn } from '@/lib/utils'
import { buildPath } from '@/hooks/useHashRouter'
import BrowserOnlyNotice from './BrowserOnlyNotice'
import { useCodeHost } from './codeHost'
import ProjectSecretEditor from './ProjectSecretEditor'
import { SECRET_TYPE_LABELS } from './secretTypes'

export interface ProjectSecretsProps {
  projectId: string
  /** Called with the latest state after every load or change (gates New session). */
  onChange?: (secrets: CodeProjectSecrets) => void
  /** Injectable for tests. */
  api?: {
    get: (id: string) => Promise<CodeProjectSecrets>
    save: (id: string, reqs: CodeSecretRequirement[]) => Promise<CodeProjectSecrets>
    provide: (id: string, name: string, fields: Record<string, string>) => Promise<CodeProjectSecrets>
  }
}

const DEFAULT_API = { get: getProjectSecrets, save: saveProjectSecretRequirements, provide: provideProjectSecret }

export const PROJECT_SECRETS_ANCHOR = 'project-secrets'

const STATUS: Record<CodeSecretView['status'], { label: string; className: string }> = {
  personal: { label: 'Your credential', className: 'border-[color:var(--success)]/40 text-[color:var(--success)]' },
  team: { label: 'Team credential', className: 'border-primary/40 text-primary' },
  missing: { label: 'Missing', className: 'border-destructive/40 text-destructive' },
}

function targets(r: CodeSecretRequirement): string[] {
  return [
    ...(r.env ?? []).map(e => `env ${e.var} ← ${e.field}`),
    ...(r.files ?? []).map(f => `file ${f.path}`),
  ]
}

function toRequirement(v: CodeSecretView): CodeSecretRequirement {
  return { name: v.name, type: v.type, description: v.description, required: v.required, env: v.env, files: v.files }
}

type Load = { kind: 'loading' } | { kind: 'error'; message: string } | { kind: 'ready'; secrets: CodeProjectSecrets }

/** Non-secret fields of a credential: shown in clear text. */
const PLAIN_FIELDS = new Set(['token_url', 'auth_url', 'scope', 'username', 'client_id'])

/** Masks multi-line secret content (textareas have no password type). */
const MASKED_TEXT_STYLE = { WebkitTextSecurity: 'disc' } as CSSProperties

/** Provide form: only the fields the requirement needs, never pre-filled. */
function ProvideForm({ secret, onSubmit, onCancel }: { secret: CodeSecretView; onSubmit: (fields: Record<string, string>) => Promise<void>; onCancel: () => void }) {
  const needed = Array.from(new Set([...(secret.env ?? []).map(e => e.field), ...(secret.files ?? []).map(f => f.field)]))
  const [values, setValues] = useState<Record<string, string>>({})
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [revealContent, setRevealContent] = useState(false)
  const submit = async () => {
    setSaving(true)
    setError(null)
    try {
      await onSubmit(Object.fromEntries(needed.map(f => [f, values[f] ?? ''])))
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setSaving(false)
    }
  }
  return (
    <div className="mt-2 space-y-2" data-testid={`project-secret-provide-${secret.name}`}>
      {needed.map(f => {
        const set = (value: string) => setValues(v => ({ ...v, [f]: value }))
        if (f === 'content') {
          return (
            <div key={f} className="space-y-1">
              <div className="flex items-center justify-between">
                <span className="text-[11px] font-medium text-muted-foreground">{f}</span>
                <Button type="button" size="sm" variant="ghost" className="h-6 px-2 text-[11px]" aria-pressed={revealContent}
                  onClick={() => setRevealContent(r => !r)} data-testid="project-secret-content-toggle">
                  {revealContent ? <EyeOff className="size-3" aria-hidden /> : <Eye className="size-3" aria-hidden />}
                  {revealContent ? 'Hide' : 'Show'}
                </Button>
              </div>
              {/* Masked by default: secret file content should not sit on screen in clear text. */}
              <Textarea aria-label={f} className="min-h-24 font-mono text-xs" value={values[f] ?? ''} onChange={e => set(e.target.value)}
                spellCheck={false} autoComplete="off" autoCorrect="off" autoCapitalize="off" data-masked={revealContent ? 'false' : 'true'}
                style={revealContent ? undefined : MASKED_TEXT_STYLE} />
            </div>
          )
        }
        const plain = PLAIN_FIELDS.has(f)
        return (
          <label key={f} className="block space-y-1">
            <span className="text-[11px] font-medium text-muted-foreground">{f}</span>
            <Input aria-label={f} type={plain ? 'text' : 'password'} value={values[f] ?? ''} onChange={e => set(e.target.value)}
              autoComplete={plain ? 'off' : 'new-password'} spellCheck={false} />
          </label>
        )
      })}
      {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
      <div className="flex items-center gap-2">
        <Button size="sm" onClick={() => { void submit() }} disabled={saving || needed.some(f => !(values[f] ?? '').trim())}>
          {saving && <Loader2 className="animate-spin" aria-hidden />}
          Save
        </Button>
        <Button size="sm" variant="ghost" onClick={onCancel} disabled={saving}>Cancel</Button>
      </div>
      <p className="text-[11px] text-muted-foreground">Saved as your personal credential “{secret.name}” (Settings → Credentials). It is pushed into your sessions; it is never shown again.</p>
    </div>
  )
}

/** Project settings card: secrets the project's code needs and whether the caller has them. */
export default function ProjectSecrets({ projectId, onChange, api = DEFAULT_API }: ProjectSecretsProps) {
  const [load, setLoad] = useState<Load>({ kind: 'loading' })
  const [providing, setProviding] = useState<string | null>(null)
  const [editing, setEditing] = useState<string | 'new' | null>(null)
  const [message, setMessage] = useState<string | null>(null)
  const [actionError, setActionError] = useState<string | null>(null)
  const [removing, setRemoving] = useState<string | null>(null)
  const { credentials } = useCodeHost()

  const apply = useCallback((secrets: CodeProjectSecrets) => {
    setLoad({ kind: 'ready', secrets })
    onChange?.(secrets)
  }, [onChange])

  const fetchSecrets = useCallback(async () => {
    try {
      apply(await api.get(projectId))
    } catch (err) {
      setLoad({ kind: 'error', message: err instanceof Error ? err.message : String(err) })
    }
  }, [api, projectId, apply])

  useEffect(() => { void fetchSecrets() }, [fetchSecrets])

  const reqs = load.kind === 'ready' ? load.secrets.requirements : []

  const saveDecl = async (req: CodeSecretRequirement, replace?: string) => {
    const next = replace
      ? reqs.map(r => (r.name === replace ? req : toRequirement(r)))
      : [...reqs.map(toRequirement), req]
    apply(await api.save(projectId, next))
    setEditing(null)
    setMessage(replace ? `Updated ${req.name}` : `Added ${req.name}`)
  }

  const remove = async (name: string) => {
    setRemoving(name)
    setActionError(null)
    setMessage(null)
    try {
      apply(await api.save(projectId, reqs.filter(r => r.name !== name).map(toRequirement)))
      setMessage(`Removed ${name}`)
    } catch (err) {
      setActionError(err instanceof Error ? err.message : String(err))
    } finally {
      setRemoving(null)
    }
  }

  const provide = async (name: string, fields: Record<string, string>) => {
    apply(await api.provide(projectId, name, fields))
    setProviding(null)
    setMessage('Saved as your personal credential')
  }

  return (
    <section id={PROJECT_SECRETS_ANCHOR} className="space-y-3 rounded-xl border border-border px-4 py-3" aria-labelledby="project-secrets-heading" data-testid="project-secrets">
      <div className="flex items-center justify-between gap-2">
        <h2 id="project-secrets-heading" className="text-[11px] font-semibold uppercase tracking-wide text-muted-foreground">Required secrets</h2>
        {credentials && load.kind === 'ready' && editing === null && (
          <Button size="sm" variant="outline" onClick={() => { setEditing('new'); setMessage(null) }}><Plus aria-hidden /> Add secret</Button>
        )}
      </div>
      <p className="text-xs text-muted-foreground">
        Credentials the code needs. Each person uses their own credential, or the team&apos;s when they have none. Values are pushed into sessions, never stored in the repository or the environment.
      </p>

      {load.kind === 'loading' && (
        <div className="space-y-2" data-testid="project-secrets-loading" aria-busy="true">
          <Skeleton className="h-4 w-48" />
          <Skeleton className="h-10 w-full" />
        </div>
      )}
      {load.kind === 'error' && (
        <div className="flex items-center gap-2 text-xs" role="alert">
          <span className="text-destructive">Couldn&apos;t load the secrets: {load.message}</span>
          <Button size="sm" variant="ghost" onClick={() => { setLoad({ kind: 'loading' }); void fetchSecrets() }}><RotateCcw aria-hidden /> Retry</Button>
        </div>
      )}
      {load.kind === 'ready' && reqs.length === 0 && editing !== 'new' && (
        <p className="text-sm text-muted-foreground" data-testid="project-secrets-empty">This project needs no secrets.</p>
      )}

      {load.kind === 'ready' && reqs.length > 0 && (
        <ul className="divide-y divide-border rounded-lg border border-border">
          {reqs.map(r => credentials && editing === r.name ? (
            <li key={r.name} className="px-3 py-2">
              <ProjectSecretEditor initial={toRequirement(r)} onSave={req => saveDecl(req, r.name)} onCancel={() => setEditing(null)} />
            </li>
          ) : (
            <li key={r.name} className="px-3 py-2 text-xs" data-testid={`project-secret-${r.name}`}>
              <div className="flex flex-wrap items-center gap-2">
                <KeyRound className="size-3.5 text-muted-foreground" aria-hidden />
                <span className="font-mono text-sm text-foreground">{r.name}</span>
                <span className="text-muted-foreground">{SECRET_TYPE_LABELS[r.type] ?? r.type}</span>
                <Badge variant="outline" className="text-muted-foreground">{r.required ? 'Required' : 'Optional'}</Badge>
                <Badge variant="outline" className={cn(STATUS[r.status].className)} data-testid={`project-secret-status-${r.name}`}>{STATUS[r.status].label}</Badge>
                <span className="ml-auto inline-flex items-center gap-1">
                  {credentials && providing !== r.name && (
                    <Button size="sm" variant={r.status === 'missing' ? 'default' : 'ghost'} onClick={() => { setProviding(r.name); setMessage(null) }}>
                      {r.status === 'missing' ? 'Provide' : r.status === 'team' ? 'Use my own' : 'Replace'}
                    </Button>
                  )}
                  {credentials && (
                    <>
                      <Button size="sm" variant="ghost" aria-label={`Edit ${r.name}`} onClick={() => setEditing(r.name)}><Pencil aria-hidden /></Button>
                      <Button size="sm" variant="ghost" aria-label={`Remove ${r.name}`} onClick={() => { void remove(r.name) }} disabled={removing !== null}>
                        {removing === r.name ? <Loader2 className="animate-spin" aria-hidden /> : <Trash2 aria-hidden />}
                      </Button>
                    </>
                  )}
                </span>
              </div>
              {r.description && <p className="mt-1 text-muted-foreground">{r.description}</p>}
              <p className="mt-1 flex flex-wrap gap-x-3 font-mono text-[11px] text-muted-foreground">{targets(r).map(t => <span key={t}>{t}</span>)}</p>
              {credentials && providing === r.name && (
                <ProvideForm secret={r} onSubmit={fields => provide(r.name, fields)} onCancel={() => setProviding(null)} />
              )}
            </li>
          ))}
        </ul>
      )}

      {/* A restricted host (the desktop app) shows statuses only: declaring
          which stored credentials the project's containers receive, and
          entering values, happen in the browser (the server refuses both to
          OAuth tokens). */}
      {!credentials && load.kind === 'ready' && (
        <BrowserOnlyNotice inline action="Manage in browser" what="secrets" message="Add, edit and enter secrets in the browser." route={buildPath('code', { projectId })} />
      )}
      {credentials && editing === 'new' && <ProjectSecretEditor onSave={req => saveDecl(req)} onCancel={() => setEditing(null)} />}
      {message && <p className="text-xs text-muted-foreground" role="status" data-testid="project-secrets-message">{message}</p>}
      {actionError && <p role="alert" className="text-xs text-destructive">{actionError}</p>}
    </section>
  )
}
