import { useState } from 'react'
import { Download, FileArchive, FileText, Loader2 } from 'lucide-react'

import { isBinaryFileName } from './fileKinds'

export interface WorkspaceFileLinkProps {
  /** Workspace-relative path. */
  path: string
  /** Link text from the message (defaults to the file name). */
  label?: string
  download: (path: string) => Promise<void>
}

/** An in-chat card for a workspace file: name, folder and a Download button. */
export default function WorkspaceFileLink({ path, label, download }: WorkspaceFileLinkProps) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const name = path.split('/').pop() || path
  const folder = path.includes('/') ? path.slice(0, path.lastIndexOf('/')) : ''
  const Icon = isBinaryFileName(path) ? FileArchive : FileText
  const save = async () => {
    setBusy(true)
    setError(null)
    try {
      await download(path)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }
  return (
    <span className="my-1 inline-flex max-w-sm flex-col align-middle" data-testid="workspace-file-link">
      <span className="inline-flex items-center gap-2.5 rounded-lg border border-border bg-card px-2.5 py-1.5 not-italic">
        <span className="flex size-7 shrink-0 items-center justify-center rounded-md bg-primary/10 text-primary">
          <Icon className="size-3.5" aria-hidden />
        </span>
        <span className="flex min-w-0 flex-col leading-tight">
          <span className="truncate text-xs font-medium text-foreground" title={path}>{label && label !== path ? label : name}</span>
          {folder && <span className="truncate font-mono text-[10px] text-muted-foreground">{folder}</span>}
        </span>
        <button type="button" onClick={() => { void save() }} disabled={busy} aria-label={`Download ${name}`} title="Download"
          className="ml-1 inline-flex size-7 shrink-0 items-center justify-center rounded-md text-muted-foreground transition hover:bg-[color:var(--item-hover)] hover:text-foreground disabled:opacity-50">
          {busy ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Download className="size-3.5" aria-hidden />}
        </button>
      </span>
      {error && <span role="alert" className="mt-0.5 text-[11px] text-destructive">Download failed: {error}</span>}
    </span>
  )
}
