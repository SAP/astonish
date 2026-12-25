import { useCallback, useEffect, useState } from 'react'
import { ChevronLeft, File, FileText, Folder, Loader2, RefreshCw } from 'lucide-react'

import { listCodeFiles, readCodeFile, type CodeFileEntry, type CodeFileListing } from '@/api/code'

export interface FilesPaneProps {
  sessionId: string
  visible: boolean
  refreshSignal: number
  /** Lists a directory (defaults to the Code session files API). */
  list?: (sessionId: string, path: string) => Promise<CodeFileListing>
  /** Reads a file (defaults to the Code session files API). */
  read?: (sessionId: string, path: string) => Promise<string>
}

function formatSize(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
}

export default function FilesPane({ sessionId, visible, refreshSignal, list = listCodeFiles, read = readCodeFile }: FilesPaneProps) {
  const [dir, setDir] = useState('')
  const [entries, setEntries] = useState<CodeFileEntry[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [open, setOpen] = useState<CodeFileEntry | null>(null)
  const [content, setContent] = useState('')
  const [contentLoading, setContentLoading] = useState(false)

  const load = useCallback(async (path: string) => {
    setLoading(true)
    try {
      const listing = await list(sessionId, path)
      setEntries(listing.entries)
      setError(null)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setLoading(false)
    }
  }, [sessionId, list])

  useEffect(() => {
    if (visible) void load(dir)
  }, [visible, dir, load, refreshSignal])

  const openFile = async (entry: CodeFileEntry) => {
    if (entry.dir) {
      setDir(entry.path)
      setOpen(null)
      return
    }
    setOpen(entry)
    setContentLoading(true)
    try {
      setContent(await read(sessionId, entry.path))
    } catch (err) {
      setContent(err instanceof Error ? err.message : String(err))
    } finally {
      setContentLoading(false)
    }
  }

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
        <span className="min-w-0 flex-1 truncate font-mono text-[11px] text-muted-foreground">
          workspace/{open ? open.path : dir}
        </span>
        <button type="button" onClick={() => { void load(dir) }} aria-label="Refresh files" title="Refresh"
          className="rounded-md p-1.5 text-muted-foreground transition hover:bg-[color:var(--item-hover)] hover:text-foreground">
          <RefreshCw className="size-3.5" aria-hidden />
        </button>
      </div>
      <div className="min-h-0 flex-1 overflow-auto">
        {open ? (
          contentLoading
            ? <div className="flex justify-center py-10"><Loader2 className="size-4 animate-spin text-primary" aria-hidden /></div>
            : <pre className="whitespace-pre-wrap break-words p-3 font-mono text-[11px] leading-relaxed text-foreground">{content}</pre>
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
