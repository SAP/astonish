import { useCallback, useEffect, useRef, useState } from 'react'
import { AlertCircle, Copy, Download, Loader2, RotateCcw, Trash2, Upload } from 'lucide-react'

import {
  CodeApiError, createCodeLibraryPack, deleteCodeLibraryPack, downloadCodeLibraryYaml, getCodeLibraryPack, listCodeLibrary,
  type CodeLibraryDetail, type CodeLibraryPack,
} from '@/api/code'
import { Button } from '@/components/ui/button'
import { buildPath } from '@/hooks/useHashRouter'
import PackEditor from './PackEditor'
import ProcessCreateDialog, { type ProcessCreateRequest } from './ProcessCreateDialog'
import ProcessLibrary from './ProcessLibrary'

export interface ProcessStudioProps {
  /** The selected process ('' = the first built-in). */
  packId: string
  onNavigate: (path: string) => void
}

type ListState =
  | { kind: 'loading' }
  | { kind: 'no-team' }
  | { kind: 'error'; message: string }
  | { kind: 'ready'; packs: CodeLibraryPack[] }

type DetailState =
  | { kind: 'loading' }
  | { kind: 'missing' }
  | { kind: 'error'; message: string }
  | { kind: 'ready'; detail: CodeLibraryDetail }

const DISCARD = 'Discard unsaved changes?'

function message(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

/** Process Studio: the team's library of Factory processes and their editor. */
export default function ProcessStudio({ packId, onNavigate }: ProcessStudioProps) {
  const [list, setList] = useState<ListState>({ kind: 'loading' })
  const [detail, setDetail] = useState<DetailState>({ kind: 'loading' })
  const [dialog, setDialog] = useState<null | 'fork' | 'import'>(null)
  const [confirmDelete, setConfirmDelete] = useState(false)
  const [actionError, setActionError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const dirty = useRef(false)

  const packs = list.kind === 'ready' ? list.packs : []
  const selected = packId || packs.find(p => p.builtin)?.id || packs[0]?.id || ''

  const loadList = useCallback(async () => {
    try {
      setList({ kind: 'ready', packs: await listCodeLibrary() })
    } catch (err) {
      setList(err instanceof CodeApiError && err.status === 503 ? { kind: 'no-team' } : { kind: 'error', message: message(err) })
    }
  }, [])

  const loadDetail = useCallback(async (id: string) => {
    setDetail({ kind: 'loading' })
    try {
      setDetail({ kind: 'ready', detail: await getCodeLibraryPack(id) })
    } catch (err) {
      setDetail(err instanceof CodeApiError && err.status === 404 ? { kind: 'missing' } : { kind: 'error', message: message(err) })
    }
  }, [])

  useEffect(() => { void loadList() }, [loadList])
  useEffect(() => {
    if (list.kind !== 'ready' || !selected) return
    dirty.current = false
    setConfirmDelete(false)
    setActionError(null)
    void loadDetail(selected)
  }, [list.kind, selected, loadDetail])

  useEffect(() => {
    const onBeforeUnload = (e: BeforeUnloadEvent) => { if (dirty.current) e.preventDefault() }
    window.addEventListener('beforeunload', onBeforeUnload)
    return () => window.removeEventListener('beforeunload', onBeforeUnload)
  }, [])

  const go = (id: string) => {
    if (id === selected) return
    if (dirty.current && !window.confirm(DISCARD)) return
    onNavigate(buildPath('code', { subView: 'processes', subKey: id }))
  }

  const create = async (req: ProcessCreateRequest) => {
    const d = await createCodeLibraryPack(req.yaml !== undefined
      ? { yaml: req.yaml, id: req.id, name: req.name || undefined, description: req.description || undefined }
      : { from: selected, id: req.id, name: req.name || undefined, description: req.description || undefined })
    dirty.current = false
    await loadList()
    onNavigate(buildPath('code', { subView: 'processes', subKey: d.view.id }))
  }

  const remove = async (d: CodeLibraryDetail) => {
    setBusy(true)
    setActionError(null)
    try {
      await deleteCodeLibraryPack(d.view.id, d.view.digest)
      dirty.current = false
      await loadList()
      onNavigate(buildPath('code', { subView: 'processes' }))
    } catch (err) {
      setActionError(message(err))
    } finally {
      setBusy(false)
      setConfirmDelete(false)
    }
  }

  if (list.kind === 'no-team') {
    return (
      <div className="flex h-full flex-col items-center justify-center gap-2 px-6 text-center" data-testid="studio-no-team">
        <p className="text-sm font-medium text-foreground">Process Studio needs a team workspace</p>
        <p className="text-xs text-muted-foreground">Switch to a team to build and share Factory processes.</p>
      </div>
    )
  }
  if (list.kind === 'error') {
    return (
      <div role="alert" className="flex h-full flex-col items-center justify-center gap-3 px-6 text-center">
        <AlertCircle className="size-5 text-destructive" aria-hidden />
        <p className="text-sm text-foreground">Couldn't load the processes: {list.message}</p>
        <Button size="sm" variant="outline" onClick={() => { setList({ kind: 'loading' }); void loadList() }}><RotateCcw aria-hidden /> Retry</Button>
      </div>
    )
  }

  const current = detail.kind === 'ready' ? detail.detail : null
  return (
    <div className="flex h-full min-h-0 flex-1">
      <ProcessLibrary packs={packs} loading={list.kind === 'loading'} selectedId={selected} onSelect={go} />
      <div className="flex min-w-0 flex-1 flex-col min-h-0">
        <div className="flex flex-wrap items-center gap-2 border-b border-border px-6 py-2.5">
          <span className="text-sm font-semibold text-foreground">Process Studio</span>
          <div className="flex-1" />
          {current && (
            <Button size="sm" variant="outline" onClick={() => setDialog('fork')}><Copy aria-hidden /> Fork</Button>
          )}
          <Button size="sm" variant="ghost" onClick={() => setDialog('import')} disabled={list.kind !== 'ready'}><Upload aria-hidden /> Import YAML</Button>
          {current && (
            <Button size="sm" variant="ghost" onClick={() => { void downloadCodeLibraryYaml(current.view.id).catch(err => setActionError(message(err))) }}>
              <Download aria-hidden /> Export
            </Button>
          )}
          {current?.view.editable && !confirmDelete && (
            <Button size="sm" variant="ghost" onClick={() => setConfirmDelete(true)}><Trash2 aria-hidden /> Delete</Button>
          )}
          {current && confirmDelete && (
            <span className="inline-flex items-center gap-1.5 text-xs text-foreground">
              Delete {current.view.name}?
              <Button size="sm" variant="destructive" disabled={busy} onClick={() => { void remove(current) }}>
                {busy && <Loader2 className="animate-spin" aria-hidden />} Delete
              </Button>
              <Button size="sm" variant="ghost" onClick={() => setConfirmDelete(false)}>Cancel</Button>
            </span>
          )}
        </div>
        {actionError && <p role="alert" data-testid="studio-action-error" className="border-b border-border px-6 py-2 text-xs text-destructive">{actionError}</p>}
        {detail.kind === 'loading' && (
          <div className="flex flex-1 items-center justify-center"><Loader2 className="size-5 animate-spin text-primary" aria-label="Loading process" /></div>
        )}
        {detail.kind === 'missing' && (
          <div className="flex flex-1 flex-col items-center justify-center gap-2 text-center">
            <p className="text-sm font-medium text-foreground">This process does not exist</p>
            <button type="button" className="text-xs text-primary hover:underline" onClick={() => onNavigate(buildPath('code', { subView: 'processes' }))}>Back to the library</button>
          </div>
        )}
        {detail.kind === 'error' && (
          <div role="alert" className="flex flex-1 flex-col items-center justify-center gap-3 text-center">
            <p className="text-sm text-foreground">{detail.message}</p>
            <Button size="sm" variant="outline" onClick={() => { void loadDetail(selected) }}><RotateCcw aria-hidden /> Retry</Button>
          </div>
        )}
        {current && (
          <PackEditor
            key={current.view.id}
            detail={current}
            onSaved={d => { setDetail({ kind: 'ready', detail: d }); void loadList() }}
            onReload={() => { dirty.current = false; void loadDetail(selected) }}
            onDirtyChange={d => { dirty.current = d }}
          />
        )}
      </div>
      <ProcessCreateDialog
        open={dialog !== null}
        onOpenChange={o => { if (!o) setDialog(null) }}
        from={dialog === 'fork' && current ? { id: current.view.id, name: current.view.name } : undefined}
        onCreate={create}
      />
    </div>
  )
}
