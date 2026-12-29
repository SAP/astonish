import { useCallback, useEffect, useRef, useState } from 'react'
import { ChevronLeft, Download, File, FileArchive, FileText, Folder, Loader2, RefreshCw } from 'lucide-react'

import { downloadCodeFile, listCodeFiles, readCodeFileContent, type CodeFileEntry, type CodeFileListing } from '@/api/code'
import FileContentView from './FileContentView'
import { isBinaryFileName } from './fileKinds'

export interface FilesPaneProps {
  sessionId: string
  visible: boolean
  refreshSignal: number
  /** Lists a directory (defaults to the Code session files API). */
  list?: (sessionId: string, path: string) => Promise<CodeFileListing>
  /** Reads a file (defaults to the Code session files API); `truncated` when only its start was sent. */
  read?: (sessionId: string, path: string) => Promise<string | { content: string; truncated: boolean }>
  /** Downloads a file (defaults to the Code session files API). */
  download?: (sessionId: string, path: string) => Promise<void>
  /** Label of the download action (the desktop reveals files in Finder instead). */
  downloadLabel?: string
  /** Opens this workspace-relative file; `seq` changes on every request. */
  openPath?: { path: string; seq: number }
}

/** The server answers 415 when a file is not text. */
function notText(err: unknown): boolean {
  return typeof err === 'object' && err !== null && (err as { status?: unknown }).status === 415
}

function formatSize(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
}

function parentDir(path: string): string {
  return path.split('/').slice(0, -1).join('/')
}

export default function FilesPane({ sessionId, visible, refreshSignal, list = listCodeFiles, read = readCodeFileContent, download = downloadCodeFile, downloadLabel = 'Download', openPath }: FilesPaneProps) {
  const [dir, setDir] = useState(() => (openPath ? parentDir(openPath.path) : ''))
  // The listed entries remember their folder: while another folder loads,
  // the old folder's entries are not shown under the new breadcrumb.
  const [listing, setListing] = useState<{ dir: string; entries: CodeFileEntry[] }>({ dir: '', entries: [] })
  const entries = listing.dir === dir ? listing.entries : []
  // Not listed yet: a folder whose listing has not arrived shows the spinner.
  const listed = listing.dir === dir
  const [loading, setLoading] = useState(true)
  const [listError, setListError] = useState<{ dir: string; message: string } | null>(null)
  const error = listError && listError.dir === dir ? listError.message : null
  const [open, setOpen] = useState<CodeFileEntry | null>(null)
  const [content, setContent] = useState('')
  const [truncated, setTruncated] = useState(false)
  const [contentError, setContentError] = useState<string | null>(null)
  const [contentLoading, setContentLoading] = useState(false)
  /** The open file is binary: show the download card instead of text. */
  const [binary, setBinary] = useState(false)
  const [downloading, setDownloading] = useState<string | null>(null)
  const [downloadError, setDownloadError] = useState<string | null>(null)

  const save = useCallback(async (entry: CodeFileEntry) => {
    setDownloading(entry.path)
    setDownloadError(null)
    try {
      await download(sessionId, entry.path)
    } catch (err) {
      setDownloadError(`Could not ${downloadLabel === 'Download' ? 'download' : 'open'} ${entry.name}: ${err instanceof Error ? err.message : String(err)}`)
    } finally {
      setDownloading(null)
    }
  }, [sessionId, download])

  // Directory listings follow the same latest-request rule as file reads:
  // a slower listing of an earlier folder never replaces the current one.
  const listSeq = useRef(0)
  const load = useCallback(async (path: string) => {
    const seq = ++listSeq.current
    setLoading(true)
    try {
      const result = await list(sessionId, path)
      if (seq !== listSeq.current) return
      setListing({ dir: path, entries: result.entries })
      setListError(null)
    } catch (err) {
      if (seq !== listSeq.current) return
      setListError({ dir: path, message: err instanceof Error ? err.message : String(err) })
    } finally {
      if (seq === listSeq.current) setLoading(false)
    }
  }, [sessionId, list])

  useEffect(() => {
    if (visible) void load(dir)
  }, [visible, dir, load, refreshSignal])

  // Every read gets a number; only the latest may update the view, so a slow
  // read of an earlier file never shows its content under the current one.
  const readSeq = useRef(0)
  const closeFile = useCallback(() => {
    readSeq.current++
    setOpen(null)
    setContentLoading(false)
  }, [])

  const openFile = useCallback(async (entry: CodeFileEntry) => {
    if (entry.dir) {
      closeFile()
      setDir(entry.path)
      return
    }
    setDownloadError(null)
    if (isBinaryFileName(entry.path)) {
      // Known binary: downloading is the only useful action.
      void save(entry)
      return
    }
    const seq = ++readSeq.current
    setOpen(entry)
    setBinary(false)
    setContent('')
    setContentLoading(true)
    setContentError(null)
    try {
      const file = await read(sessionId, entry.path)
      if (seq !== readSeq.current) return
      setContent(typeof file === 'string' ? file : file.content)
      setTruncated(typeof file === 'string' ? false : file.truncated)
    } catch (err) {
      if (seq !== readSeq.current) return
      setContent('')
      setTruncated(false)
      if (notText(err)) setBinary(true)
      else setContentError(err instanceof Error ? err.message : String(err))
    } finally {
      if (seq === readSeq.current) setContentLoading(false)
    }
  }, [sessionId, read, save, closeFile])

  // Links elsewhere (chat, approval cards, the Process board) open a file directly.
  useEffect(() => {
    if (!openPath) return
    const path = openPath.path.replace(/^\/+/, '')
    setDir(parentDir(path))
    void openFile({ name: path.split('/').pop() || path, path, dir: false, size: 0 })
  }, [openPath?.seq, openPath?.path]) // eslint-disable-line react-hooks/exhaustive-deps

  const up = () => {
    closeFile()
    setDir(d => d.split('/').slice(0, -1).join('/'))
  }

  return (
    <div className="flex h-full min-h-0 flex-col">
      <div className="flex items-center gap-2 border-b border-border px-3 py-2">
        {(dir || open) && (
          <button type="button" onClick={() => (open ? closeFile() : up())} aria-label="Back"
            className="rounded-md p-1 text-muted-foreground transition hover:bg-[color:var(--item-hover)] hover:text-foreground">
            <ChevronLeft className="size-3.5" aria-hidden />
          </button>
        )}
        <span className="min-w-0 flex-1 truncate font-mono text-[11px] text-muted-foreground" data-testid="files-path">
          workspace/{open ? open.path : dir}
        </span>
        {open && (
          <button type="button" onClick={() => { void save(open) }} disabled={downloading === open.path} aria-label={`${downloadLabel} ${open.name}`} title={downloadLabel}
            className="rounded-md p-1.5 text-muted-foreground transition hover:bg-[color:var(--item-hover)] hover:text-foreground disabled:opacity-50">
            {downloading === open.path ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Download className="size-3.5" aria-hidden />}
          </button>
        )}
        <button type="button" onClick={() => { if (open) void openFile(open); else void load(dir) }} aria-label={open ? 'Reload file' : 'Refresh files'} title="Refresh"
          className="rounded-md p-1.5 text-muted-foreground transition hover:bg-[color:var(--item-hover)] hover:text-foreground">
          <RefreshCw className="size-3.5" aria-hidden />
        </button>
      </div>
      {downloadError && (
        <p role="alert" className="border-b border-border px-3 py-1.5 text-xs text-destructive">{downloadError}</p>
      )}
      <div className="min-h-0 flex-1 overflow-auto">
        {open ? (
          contentLoading
            ? <div className="flex justify-center py-10"><Loader2 className="size-4 animate-spin text-primary" aria-label="Loading file" /></div>
            : binary ? (
              <div className="flex flex-col items-center gap-3 py-12 text-center" data-testid="files-binary">
                <FileArchive className="size-6 text-muted-foreground" aria-hidden />
                <p className="text-sm font-medium text-foreground">{open.name}</p>
                <p className="text-xs text-muted-foreground">This file can't be shown here.</p>
                <button type="button" onClick={() => { void save(open) }} disabled={downloading === open.path}
                  className="inline-flex items-center gap-1.5 rounded-md bg-primary px-3 py-1.5 text-xs font-medium text-primary-foreground transition hover:opacity-90 disabled:opacity-50">
                  {downloading === open.path ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Download className="size-3.5" aria-hidden />} {downloadLabel}
                </button>
              </div>
            )
            : contentError ? (
              <div className="flex flex-col items-center gap-2 py-10 text-center text-xs text-muted-foreground" role="alert">
                <p>{contentError}</p>
                <button type="button" className="font-medium text-primary hover:underline" onClick={() => { void openFile(open) }}>Retry</button>
              </div>
            )
            : (
              <>
                {truncated && <p className="border-b border-border px-3 py-1 text-[10px] text-muted-foreground" data-testid="file-truncated">Showing the first 256 KB of this file — download it for the full text.</p>}
                <FileContentView key={open.path} path={open.path} content={content} />
              </>
            )
        ) : (loading || !listed) && entries.length === 0 && !error ? (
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
              <li key={entry.path} className="group flex items-center hover:bg-[color:var(--item-hover)]">
                <button type="button" onClick={() => { void openFile(entry) }}
                  title={!entry.dir && isBinaryFileName(entry.path) ? `${downloadLabel} ${entry.name}` : undefined}
                  className="flex min-w-0 flex-1 items-center gap-2 px-3 py-1.5 text-left text-xs text-foreground">
                  {entry.dir
                    ? <Folder className="size-3.5 shrink-0 text-primary" aria-hidden />
                    : <File className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />}
                  <span className="min-w-0 flex-1 truncate font-mono">{entry.name}</span>
                  {!entry.dir && <span className="shrink-0 tabular-nums text-[10px] text-muted-foreground">{formatSize(entry.size)}</span>}
                </button>
                {!entry.dir && (
                  <button type="button" onClick={() => { void save(entry) }} disabled={downloading === entry.path}
                    aria-label={`${downloadLabel} ${entry.name}`} title={downloadLabel}
                    className="mr-2 shrink-0 rounded-md p-1 text-muted-foreground opacity-60 transition hover:text-foreground group-hover:opacity-100 focus-visible:opacity-100 disabled:opacity-50">
                    {downloading === entry.path ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Download className="size-3.5" aria-hidden />}
                  </button>
                )}
              </li>
            ))}
          </ul>
        )}
      </div>
    </div>
  )
}
