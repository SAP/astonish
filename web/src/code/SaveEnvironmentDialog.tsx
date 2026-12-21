import { useEffect, useState } from 'react'
import { AlertCircle, AlertTriangle, Camera, Loader2 } from 'lucide-react'

import {
  getEnvironmentPreview, saveEnvironment,
  type CodeEnvironmentPreview, type CodeProject,
} from '@/api/code'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { formatBytes } from './projectFormat'

export interface SaveEnvironmentDialogProps {
  projectId: string
  sessionId: string
  open: boolean
  onOpenChange: (open: boolean) => void
  onSaved: (project: CodeProject) => void
  /** Injectable for tests. */
  api?: {
    preview: (projectId: string, sessionId: string) => Promise<CodeEnvironmentPreview>
    save: (projectId: string, sessionId: string, note?: string) => Promise<CodeProject>
  }
}

const DEFAULT_API = { preview: getEnvironmentPreview, save: saveEnvironment }

type Load =
  | { kind: 'loading' }
  | { kind: 'error'; message: string }
  | { kind: 'ready'; preview: CodeEnvironmentPreview }

/** Confirms Save as environment: what the snapshot keeps and leaves out. */
export default function SaveEnvironmentDialog({ projectId, sessionId, open, onOpenChange, onSaved, api = DEFAULT_API }: SaveEnvironmentDialogProps) {
  const [load, setLoad] = useState<Load>({ kind: 'loading' })
  const [note, setNote] = useState('')
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    if (!open) return
    let alive = true
    setLoad({ kind: 'loading' })
    setError(null)
    setNote('')
    api.preview(projectId, sessionId)
      .then(preview => { if (alive) setLoad({ kind: 'ready', preview }) })
      .catch(err => { if (alive) setLoad({ kind: 'error', message: err instanceof Error ? err.message : String(err) }) })
    return () => { alive = false }
  }, [api, open, projectId, sessionId])

  const save = async () => {
    setSaving(true)
    setError(null)
    try {
      const project = await api.save(projectId, sessionId, note.trim() || undefined)
      onSaved(project)
      onOpenChange(false)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setSaving(false)
    }
  }

  const preview = load.kind === 'ready' ? load.preview : null
  const canSave = !!preview?.supported && !saving

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent data-testid="save-env-dialog">
        <DialogHeader>
          <DialogTitle>Save as environment</DialogTitle>
          <DialogDescription>
            New sessions of this project start from a snapshot of this session, on the latest default branch.
          </DialogDescription>
        </DialogHeader>

        {load.kind === 'loading' && (
          <div className="space-y-2" aria-busy="true" data-testid="save-env-loading">
            <Skeleton className="h-4 w-56" />
            <Skeleton className="h-4 w-72" />
          </div>
        )}

        {load.kind === 'error' && (
          <p className="flex items-start gap-1.5 text-sm text-destructive" role="alert">
            <AlertCircle className="mt-0.5 size-4 shrink-0" aria-hidden /> Couldn't inspect the session: {load.message}
          </p>
        )}

        {preview && !preview.supported && (
          <p className="text-sm text-muted-foreground" data-testid="save-env-unsupported">{preview.message || 'Saving a session as an environment is not supported on this sandbox backend.'}</p>
        )}

        {preview?.supported && (
          <div className="space-y-3 text-sm" data-testid="save-env-ready">
            <div className="space-y-1">
              <p className="text-foreground" data-testid="save-env-size">Snapshot of this session ≈ {formatBytes(preview.sizeBytes)}</p>
              <p className="text-xs text-muted-foreground">Excluded: /tmp, caches, shell history, logs</p>
            </div>
            {preview.totalTrackedChanges > 0 && (
              <div className="space-y-1 rounded-md border border-border px-3 py-2" data-testid="save-env-tracked">
                <p className="flex items-start gap-1.5 text-xs text-[color:var(--warning)]">
                  <AlertTriangle className="mt-0.5 size-3.5 shrink-0" aria-hidden />
                  {preview.totalTrackedChanges} uncommitted {preview.totalTrackedChanges === 1 ? 'change' : 'changes'} to tracked files {preview.totalTrackedChanges === 1 ? 'is' : 'are'} not kept — new sessions use the latest {preview.branch || 'default branch'}
                </p>
                <ul className="max-h-28 overflow-auto font-mono text-[11px] text-muted-foreground">
                  {preview.trackedChanges.map(f => <li key={f}>{f}</li>)}
                  {preview.totalTrackedChanges > preview.trackedChanges.length && <li>… and {preview.totalTrackedChanges - preview.trackedChanges.length} more</li>}
                </ul>
              </div>
            )}
            {preview.services.length > 0 && (
              <p className="text-xs text-muted-foreground" data-testid="save-env-services">
                Services {preview.services.join(', ')} are stopped briefly and restarted.
              </p>
            )}
            <p className="text-xs text-muted-foreground">
              Secrets are injected at session start; the save fails if a secret value is found in a file.
            </p>
            <Input aria-label="Note" placeholder="Note (optional)" value={note} onChange={e => setNote(e.target.value)} maxLength={300} />
          </div>
        )}

        {error && <p className="text-sm text-destructive" role="alert" data-testid="save-env-error">{error}</p>}

        <DialogFooter>
          <Button variant="ghost" onClick={() => onOpenChange(false)} disabled={saving}>Cancel</Button>
          {preview?.supported && (
            <Button onClick={() => { void save() }} disabled={!canSave}>
              {saving ? <Loader2 className="animate-spin" aria-hidden /> : <Camera aria-hidden />}
              Save
            </Button>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
