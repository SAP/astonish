import { useCallback, useEffect, useState } from 'react'
import { ChevronLeft, File, FileText, Folder, Loader2, RefreshCw } from 'lucide-react'

import { listCodeFiles, readCodeFileContent, type CodeFileEntry } from '@/api/code'
import FileViewer from './FileViewer'

export interface FilesPaneProps {
  sessionId: string
  visible: boolean
  refreshSignal: number
  /** Opens this workspace-relative file; `seq` changes on every request. */
  openPath?: { path: string; seq: number }
}

function formatSize(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
}

function parentDir(path: string): string {
  return path.split('/').slice(0, -1).join('/')
}

export default function FilesPane({ sessionId, visible, refreshSignal, openPath }: FilesPaneProps) {
  const [dir, setDir] = useState(() => (openPath ? parentDir(openPath.path) : ''))
  const [entries, setEntries] = useState<CodeFileEntry[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [open, setOpen] = useState<CodeFileEntry | null>(null)
  const [content, setContent] = useState('')
  const [truncated, setTruncated] = useState(false)
  const [contentError, setContentError] = useState<string | null>(null)
  const [contentLoading, setContentLoading] = useState(false)

  const load = useCallback(async (path: string) => {
    setLoading(true)
    try {
      const listing = await listCodeFiles(sessionId, path)
      setEntries(listing.entries)
      setError(null)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setLoading(false)
    }
  }, [sessionId])

  useEffect(() => {
    if (visible) void load(dir)
  }, [visible, dir, load, refreshSignal])

  const openFile = useCallback(async (entry: CodeFileEntry) => {
    if (entry.dir) {
      setDir(entry.path)
      setOpen(null)
      return
    }
    setOpen(entry)
    setContentLoading(true)
    setContentError(null)
    try {
      const file = await readCodeFileContent(sessionId, entry.path)
      setContent(file.content)
      setTruncated(file.truncated)
    } catch (err) {
      setContent('')
      setTruncated(false)
      setContentError(err instanceof Error ? err.message : String(err))
    } finally {
      setContentLoading(false)
    }
  }, [sessionId])

  // Links elsewhere (chat, approval cards, the Process board) open a file directly.
  useEffect(() => {
    if (!openPath) return
    const path = openPath.path.replace(/^\/+/, '')
    setDir(parentDir(path))
    void openFile({ name: path.split('/').pop() || path, path, dir: false, size: 0 })
  }, [openPath?.seq, openPath?.path]) // eslint-disable-line react-hooks/exhaustive-deps

  const up = () => {
    setOpen(null)
    setDir(d => d.split('/').slice(0, -1).join('/'))
  }

  return (
    <div className="flex h-full min-h-0 flex-col">
      <div className="flex items-center gap-2 border-b border-border px-3 py-2">
        {(dir || open) && (
          <button type="button" onClick={() => (open ? setOpen(null) : up())} aria-label="Back"
            className="rounded-md p-1 text-muted-foreground transition hover:bg-[color:var(--item-hover)] hover:text-foreground">
            <ChevronLeft className="size-3.5" aria-hidden />
          </button>
        )}
        <span className="min-w-0 flex-1 truncate font-mono text-[11px] text-muted-foreground" data-testid="files-path">
          workspace/{open ? open.path : dir}
        </span>
        <button type="button" onClick={() => { if (open) void openFile(open); else void load(dir) }} aria-label={open ? 'Reload file' : 'Refresh files'} title="Refresh"
          className="rounded-md p-1.5 text-muted-foreground transition hover:bg-[color:var(--item-hover)] hover:text-foreground">
          <RefreshCw className="size-3.5" aria-hidden />
        </button>
      </div>
      <div className="min-h-0 flex-1 overflow-auto">
        {open ? (
          contentLoading
            ? <div className="flex justify-center py-10"><Loader2 className="size-4 animate-spin text-primary" aria-label="Loading file" /></div>
            : contentError
              ? (
                <div className="flex flex-col items-center gap-2 py-10 text-center text-xs text-muted-foreground" role="alert">
                  <p>{contentError}</p>
                  <button type="button" className="font-medium text-primary hover:underline" onClick={() => { void openFile(open) }}>Retry</button>
                </div>
              )
              : <FileViewer key={open.path} path={open.path} content={content} truncated={truncated} />
        ) : loading && entries.length === 0 ? (
          <div className="flex justify-center py-10"><Loader2 className="size-4 animate-spin text-primary" aria-label="Loading files" /></div>
        ) : error ? (
          <div className="flex flex-col items-center gap-2 py-10 text-center text-xs text-muted-foreground">
            <p>{error}</p>
            <button type="button" className="font-medium text-primary hover:underline" onClick={() => { void load(dir) }}>Retry</button>
          </div>
        ) : entries.length === 0 ? (
          <div className="flex flex-col items-center gap-2 py-12 text-center">
            <FileText className="size-5 text-muted-foreground" aria-hidden />
            <p className="text-sm font-medium text-foreground">No files yet</p>
            <p className="text-xs text-muted-foreground">Files the agent creates in the workspace show up here.</p>
          </div>
        ) : (
          <ul className="py-1">
            {entries.map(entry => (
              <li key={entry.path}>
                <button type="button" onClick={() => { void openFile(entry) }}
                  className="flex w-full items-center gap-2 px-3 py-1.5 text-left text-xs text-foreground transition hover:bg-[color:var(--item-hover)]">
                  {entry.dir
                    ? <Folder className="size-3.5 shrink-0 text-primary" aria-hidden />
                    : <File className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />}
                  <span className="min-w-0 flex-1 truncate font-mono">{entry.name}</span>
                  {!entry.dir && <span className="shrink-0 tabular-nums text-[10px] text-muted-foreground">{formatSize(entry.size)}</span>}
                </button>
              </li>
            ))}
          </ul>
        )}
      </div>
    </div>
  )
}
