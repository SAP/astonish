import { useCallback, useEffect, useState } from 'react'
import { ChevronDown, ChevronRight, Loader2, Pencil, RefreshCw, RotateCcw, X } from 'lucide-react'

import {
  getProjectRecipe, restoreRecipeRevision, saveProjectRecipe,
  type CodeProject, type CodeProjectRecipe, type CodeRecipeRevision, type CodeRecipeSaveResult, type CodeRecipeSource,
} from '@/api/code'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { Textarea } from '@/components/ui/textarea'
import { formatTimeAgo } from '@/components/fleet/fleetUtils'

export interface ProjectRecipeProps {
  project: CodeProject
  /** Starts a rebuild; rejects with the server error to show inline. */
  onRebuild: () => Promise<void>
  /** Injectable for tests. */
  api?: {
    get: (id: string) => Promise<CodeProjectRecipe>
    save: (id: string, r: { recipeYaml: string; startScript: string; note?: string }) => Promise<CodeRecipeSaveResult>
    restore: (id: string, revision: number) => Promise<CodeRecipeSaveResult>
  }
}

const DEFAULT_API = { get: getProjectRecipe, save: saveProjectRecipe, restore: restoreRecipeRevision }

const TEMPLATE = 'version: 1\ninstall:\n  - npm ci\nready:\n  - port: 5173\n'

const CODE_CLASS = 'max-h-72 overflow-auto rounded-md border border-border bg-muted/40 px-3 py-2 font-mono text-xs text-foreground whitespace-pre'

/** Human label of where a revision came from. */
export function recipeSourceLabel(r: Pick<CodeRecipeRevision, 'source' | 'note'>): string {
  const labels: Record<CodeRecipeSource, string> = {
    session: 'from setup session',
    settings: 'edited in settings',
    imported: 'imported from repository',
    detected: 'detected',
    restored: 'restored',
  }
  if (r.source === 'restored') {
    const m = /r(\d+)/.exec(r.note ?? '')
    return m ? `restored from r${m[1]}` : labels.restored
  }
  return labels[r.source] ?? r.source
}

/** Same rule as the Environment versions card. */
function rebuildBlockedReason(project: CodeProject): string | null {
  if (project.status === 'publishing') return 'A pipeline is already running'
  if (project.currentEnv <= 0) return 'Available after the first environment is proven'
  return null
}

type Load =
  | { kind: 'loading' }
  | { kind: 'error'; message: string }
  | { kind: 'ready'; recipe: CodeProjectRecipe }

/** Project settings card: the environment recipe stored in Astonish, its history and Rebuild. */
export default function ProjectRecipe({ project, onRebuild, api = DEFAULT_API }: ProjectRecipeProps) {
  const [load, setLoad] = useState<Load>({ kind: 'loading' })
  const [editing, setEditing] = useState(false)
  const [yaml, setYaml] = useState('')
  const [script, setScript] = useState('')
  const [note, setNote] = useState('')
  const [saving, setSaving] = useState(false)
  const [saveError, setSaveError] = useState<string | null>(null)
  const [message, setMessage] = useState<string | null>(null)
  const [historyOpen, setHistoryOpen] = useState(false)
  const [confirmRestore, setConfirmRestore] = useState<number | null>(null)
  const [restoring, setRestoring] = useState(false)
  const [rebuilding, setRebuilding] = useState(false)
  const [actionError, setActionError] = useState<string | null>(null)

  const fetchRecipe = useCallback(async () => {
    try {
      const recipe = await api.get(project.id)
      setLoad({ kind: 'ready', recipe })
    } catch (err) {
      setLoad({ kind: 'error', message: err instanceof Error ? err.message : String(err) })
    }
  }, [api, project.id])

  // Reload when the project's current revision moves (Save from a session).
  useEffect(() => { void fetchRecipe() }, [fetchRecipe, project.recipeRevision])

  const current = load.kind === 'ready' ? load.recipe.current : null
  const revisions = load.kind === 'ready' ? load.recipe.revisions : []

  const startEdit = () => {
    setYaml(current?.recipeYaml ?? TEMPLATE)
    setScript(current?.startScript ?? '')
    setNote('')
    setSaveError(null)
    setMessage(null)
    setEditing(true)
  }

  const changed = !current || yaml !== current.recipeYaml || script !== current.startScript

  const save = async () => {
    setSaving(true)
    setSaveError(null)
    setMessage(null)
    try {
      const res = await api.save(project.id, { recipeYaml: yaml, startScript: script, note: note.trim() || undefined })
      setMessage(res.changed ? `Saved revision ${res.revision.revision}` : 'No changes')
      setEditing(false)
      await fetchRecipe()
    } catch (err) {
      setSaveError(err instanceof Error ? err.message : String(err))
    } finally {
      setSaving(false)
    }
  }

  const restore = async (rev: number) => {
    setRestoring(true)
    setActionError(null)
    setMessage(null)
    try {
      const res = await api.restore(project.id, rev)
      setMessage(res.changed ? `Restored r${rev} as revision ${res.revision.revision}` : 'No changes')
      setConfirmRestore(null)
      await fetchRecipe()
    } catch (err) {
      setActionError(err instanceof Error ? err.message : String(err))
    } finally {
      setRestoring(false)
    }
  }

  const rebuild = async () => {
    setRebuilding(true)
    setActionError(null)
    try {
      await onRebuild()
    } catch (err) {
      setActionError(err instanceof Error ? err.message : String(err))
    } finally {
      setRebuilding(false)
    }
  }

  const blocked = rebuildBlockedReason(project)
  const envsByRevision = new Map<number, number[]>()
  for (const e of project.envs ?? []) {
    if (!e.recipeRevision) continue
    envsByRevision.set(e.recipeRevision, [...(envsByRevision.get(e.recipeRevision) ?? []), e.version])
  }

  return (
    <section className="space-y-3 rounded-xl border border-border px-4 py-3" aria-labelledby="project-recipe-heading" data-testid="project-recipe">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h2 id="project-recipe-heading" className="text-[11px] font-semibold uppercase tracking-wide text-muted-foreground">Environment recipe</h2>
        {load.kind === 'ready' && current && !editing && (
          <span className="inline-flex items-center gap-1">
            <Button size="sm" variant="ghost" onClick={startEdit}>
              <Pencil aria-hidden /> Edit
            </Button>
            <Button size="sm" variant="outline" onClick={() => { void rebuild() }} disabled={blocked !== null || rebuilding} title={blocked ?? undefined}>
              {rebuilding ? <Loader2 className="animate-spin" aria-hidden /> : <RefreshCw aria-hidden />}
              Rebuild with revision {current.revision}
            </Button>
          </span>
        )}
      </div>
      <p className="text-xs text-muted-foreground">
        Stored in Astonish, not in the repository. Environments are built from the default branch with this recipe.
      </p>

      {load.kind === 'loading' && (
        <div className="space-y-2" data-testid="project-recipe-loading" aria-busy="true">
          <Skeleton className="h-4 w-48" />
          <Skeleton className="h-24 w-full" />
        </div>
      )}

      {load.kind === 'error' && (
        <div className="flex items-center gap-2 text-xs" role="alert">
          <span className="text-destructive">Couldn't load the recipe: {load.message}</span>
          <Button size="sm" variant="ghost" onClick={() => { setLoad({ kind: 'loading' }); void fetchRecipe() }}>
            <RotateCcw aria-hidden /> Retry
          </Button>
        </div>
      )}

      {load.kind === 'ready' && !current && !editing && (
        <div className="flex flex-wrap items-center gap-2" data-testid="project-recipe-empty">
          <p className="text-sm text-muted-foreground">No recipe yet — start ‘Set up the environment’ or write one here.</p>
          <Button size="sm" variant="outline" onClick={startEdit}><Pencil aria-hidden /> Write recipe</Button>
        </div>
      )}

      {load.kind === 'ready' && current && !editing && (
        <div className="space-y-2" data-testid="project-recipe-view">
          <p className="text-xs text-muted-foreground" data-testid="project-recipe-header">
            Revision {current.revision} · {recipeSourceLabel(current)}
            {current.author ? ` · ${current.author}` : ''}
            {current.createdAt ? ` · ${formatTimeAgo(current.createdAt)}` : ''}
          </p>
          <div className="space-y-1">
            <p className="text-[11px] font-medium text-muted-foreground">env.yaml</p>
            <pre className={CODE_CLASS} data-testid="project-recipe-yaml">{current.recipeYaml}</pre>
          </div>
          <div className="space-y-1">
            <p className="text-[11px] font-medium text-muted-foreground">start-services.sh</p>
            {current.startScript
              ? <pre className={CODE_CLASS} data-testid="project-recipe-script">{current.startScript}</pre>
              : <p className="text-xs text-muted-foreground">No start script</p>}
          </div>
        </div>
      )}

      {editing && (
        <div className="space-y-2" data-testid="project-recipe-editor">
          <label className="block space-y-1">
            <span className="text-[11px] font-medium text-muted-foreground">env.yaml</span>
            <Textarea aria-label="env.yaml" className="min-h-40 font-mono text-xs" value={yaml} onChange={e => setYaml(e.target.value)} spellCheck={false} aria-invalid={saveError ? true : undefined} />
          </label>
          {saveError && <p role="alert" className="text-xs text-destructive" data-testid="project-recipe-save-error">{saveError}</p>}
          <label className="block space-y-1">
            <span className="text-[11px] font-medium text-muted-foreground">start-services.sh</span>
            <Textarea aria-label="start-services.sh" className="min-h-24 font-mono text-xs" value={script} onChange={e => setScript(e.target.value)} spellCheck={false} />
          </label>
          <Input aria-label="Note" placeholder="Note (optional)" value={note} onChange={e => setNote(e.target.value)} />
          <div className="flex items-center gap-2">
            <Button size="sm" onClick={() => { void save() }} disabled={!changed || saving}>
              {saving && <Loader2 className="animate-spin" aria-hidden />}
              Save
            </Button>
            <Button size="sm" variant="ghost" onClick={() => { setEditing(false); setSaveError(null) }} disabled={saving}>
              <X aria-hidden /> Cancel
            </Button>
          </div>
        </div>
      )}

      {message && <p className="text-xs text-muted-foreground" role="status" data-testid="project-recipe-message">{message}</p>}
      {actionError && <p role="alert" className="text-xs text-destructive">{actionError}</p>}

      {revisions.length > 0 && (
        <div className="space-y-1">
          <button
            type="button"
            className="inline-flex items-center gap-1 text-xs font-medium text-muted-foreground hover:text-foreground"
            onClick={() => setHistoryOpen(o => !o)}
            aria-expanded={historyOpen}
          >
            {historyOpen ? <ChevronDown className="size-3.5" aria-hidden /> : <ChevronRight className="size-3.5" aria-hidden />}
            History ({revisions.length})
          </button>
          {historyOpen && (
            <ul className="divide-y divide-border rounded-lg border border-border" data-testid="project-recipe-history">
              {revisions.map(r => (
                <li key={r.revision} className="flex flex-wrap items-center gap-2 px-3 py-2 text-xs" data-testid={`project-recipe-rev-${r.revision}`}>
                  <span className="font-medium text-foreground">r{r.revision}</span>
                  <span className="text-muted-foreground">{recipeSourceLabel(r)}</span>
                  {r.author && <span className="text-muted-foreground">{r.author}</span>}
                  {r.createdAt && <span className="text-muted-foreground">{new Date(r.createdAt).toLocaleString()}</span>}
                  {r.note && <span className="min-w-0 truncate text-muted-foreground">“{r.note}”</span>}
                  {(envsByRevision.get(r.revision) ?? []).map(v => <Badge key={v} variant="outline" className="text-muted-foreground">Env v{v}</Badge>)}
                  {r.revision === current?.revision ? (
                    <Badge variant="secondary" className="ml-auto">current</Badge>
                  ) : confirmRestore === r.revision ? (
                    <span className="ml-auto inline-flex items-center gap-1">
                      <span className="text-muted-foreground">Restore as a new revision?</span>
                      <Button size="sm" variant="outline" onClick={() => { void restore(r.revision) }} disabled={restoring}>
                        {restoring && <Loader2 className="animate-spin" aria-hidden />}
                        Confirm
                      </Button>
                      <Button size="sm" variant="ghost" aria-label="Cancel restore" onClick={() => setConfirmRestore(null)} disabled={restoring}><X aria-hidden /></Button>
                    </span>
                  ) : (
                    <Button size="sm" variant="ghost" className="ml-auto" onClick={() => setConfirmRestore(r.revision)}>
                      <RotateCcw aria-hidden /> Restore
                    </Button>
                  )}
                </li>
              ))}
            </ul>
          )}
        </div>
      )}
    </section>
  )
}
