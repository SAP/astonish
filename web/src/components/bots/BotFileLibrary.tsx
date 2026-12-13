import { useEffect, useId, useRef, useState, type ReactNode } from 'react'
import { Bot, ChevronDown, File, ArrowLeft, X } from 'lucide-react'

export const BotLibraryMode = { Closed: 'closed', List: 'list', Preview: 'preview' } as const
export type BotLibraryMode = typeof BotLibraryMode[keyof typeof BotLibraryMode]
export const BotLibraryStatus = { Ready: 'ready', Loading: 'loading', Error: 'error', Unavailable: 'unavailable' } as const
export type BotLibraryStatus = typeof BotLibraryStatus[keyof typeof BotLibraryStatus]
/** Ready, immutable artifacts only. Transport/ticket authorization belongs to the caller. */
export interface BotLibraryEntry { id: string; filename: string; title?: string; relativePath: string; size: number; thumbnailUrl?: string }
export interface BotFileLibraryProps {
  entries: readonly BotLibraryEntry[]; status?: BotLibraryStatus; error?: string; readOnly?: boolean
  onRetry?: () => void; onOpen?: () => void; onClose?: () => void; onLoadMore?: () => void; hasMore?: boolean; renderPreview?: (entry: BotLibraryEntry) => ReactNode
}
const control = 'rounded-md p-2 text-sm hover:bg-background focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring'
const sizeLabel = (size: number) => size < 1024 ? `${size} B` : size < 1048576 ? `${(size / 1024).toFixed(1)} KB` : `${(size / 1048576).toFixed(1)} MB`

export function BotFileLibraryRow({ entry, disabled, onSelect }: { entry: BotLibraryEntry; disabled?: boolean; onSelect: () => void }) {
  return <button disabled={disabled} onClick={onSelect} title={entry.relativePath} className={`${control} flex w-full items-center gap-3 text-left disabled:opacity-50`}>
    {entry.thumbnailUrl ? <img src={entry.thumbnailUrl} alt="" className="h-8 w-8 shrink-0 rounded object-cover" /> : <File aria-hidden="true" className="h-5 w-5 shrink-0 text-muted-foreground" />}
    <span className="min-w-0 flex-1"><span className="block truncate text-sm">{entry.title || entry.filename}</span><span className="block text-xs text-muted-foreground">{entry.relativePath} · {sizeLabel(entry.size)}</span></span>
  </button>
}
export function BotFileLibraryPreview({ entry, renderPreview }: { entry: BotLibraryEntry; renderPreview?: BotFileLibraryProps['renderPreview'] }) {
  return <section aria-label={`Preview ${entry.filename}`} className="space-y-3 break-words p-4"><h3 className="text-sm font-medium">{entry.title || entry.filename}</h3><p className="text-xs text-muted-foreground">{entry.relativePath} · {sizeLabel(entry.size)}</p>{renderPreview ? renderPreview(entry) : <p className="text-sm text-muted-foreground">Preview unavailable</p>}</section>
}

/** Shared production layout, also used by the dev-only controlled fixture. */
export function BotFilesWorkspaceShell({ name, identity, children, entries, status = BotLibraryStatus.Ready, error, readOnly, onRetry, renderPreview, onOpen, onClose, onLoadMore, hasMore }: BotFileLibraryProps & { name: string; identity: string; children: ReactNode }) {
  const [mode, setMode] = useState<BotLibraryMode>(BotLibraryMode.Closed)
  const [selectedId, setSelectedId] = useState<string>()
  const [mobile, setMobile] = useState(() => typeof matchMedia !== 'undefined' && matchMedia('(max-width: 767px)').matches)
  const titleRef = useRef<HTMLButtonElement>(null)
  const workspaceRef = useRef<HTMLElement>(null)
  const paneRef = useRef<HTMLElement>(null)
  const scrollRef = useRef<HTMLDivElement>(null)
  const listScroll = useRef(0)
  const panelId = useId()
  const selected = status === BotLibraryStatus.Ready ? entries.find(entry => entry.id === selectedId) : undefined
  const close = () => { setMode(BotLibraryMode.Closed); onClose?.(); setSelectedId(undefined); titleRef.current?.focus() }
  const back = () => { setMode(BotLibraryMode.List); setSelectedId(undefined); requestAnimationFrame(() => { if (scrollRef.current) scrollRef.current.scrollTop = listScroll.current }) }
  const previousIdentity = useRef(identity)
  useEffect(() => {
    if (previousIdentity.current !== identity) { setMode(BotLibraryMode.Closed); setSelectedId(undefined) }
    previousIdentity.current = identity
  }, [identity])
  useEffect(() => {
    if (typeof matchMedia === 'undefined') return
    const media = matchMedia('(max-width: 767px)')
    const change = () => { const width = workspaceRef.current?.getBoundingClientRect().width; setMobile(width ? width < 768 : media.matches) }
    change()
    const observer = typeof ResizeObserver !== 'undefined' ? new ResizeObserver(change) : undefined
    if (workspaceRef.current) observer?.observe(workspaceRef.current)
    media.addEventListener('change', change)
    return () => { observer?.disconnect(); media.removeEventListener('change', change) }
  }, [])
  const previousMode = useRef<BotLibraryMode>(BotLibraryMode.Closed)
  useEffect(() => {
    if (mode !== BotLibraryMode.Closed) paneRef.current?.querySelector<HTMLButtonElement>('button')?.focus()
    else if (previousMode.current !== BotLibraryMode.Closed) titleRef.current?.focus()
    previousMode.current = mode
  }, [mode, mobile])
  useEffect(() => {
    // Loading and transient failures suspend access, not the selected identity.
    // Only an authoritative disappearance or access invalidation ends preview.
    if (mode === BotLibraryMode.Preview && (status === BotLibraryStatus.Unavailable || (status === BotLibraryStatus.Ready && !selected))) {
      setSelectedId(undefined); setMode(BotLibraryMode.List)
    }
  }, [mode, selected, status])
  return <section ref={workspaceRef} aria-label="Bot workspace" className="relative flex flex-1 min-w-0 min-h-0 flex-col overflow-hidden bg-background text-foreground" onKeyDown={event => {
    if (event.key === 'Escape' && mode !== BotLibraryMode.Closed) { event.preventDefault(); event.stopPropagation(); mode === BotLibraryMode.Preview ? back() : close() }
  }}>
    <div className="flex flex-1 min-h-0 min-w-0">
      <div inert={mobile && mode !== BotLibraryMode.Closed ? true : undefined} className="relative flex flex-1 min-h-0 min-w-0 flex-col">
        {/* Floating title pill: overlays the chat instead of reserving a header row. */}
        <div className="pointer-events-none absolute inset-x-0 top-3 z-30 flex justify-center px-4">
          <button ref={titleRef} aria-label={`${name} files`} aria-expanded={mode !== BotLibraryMode.Closed} aria-controls={panelId} onClick={() => mode === BotLibraryMode.Closed ? (onOpen?.(), setMode(BotLibraryMode.List)) : close()} className="pointer-events-auto flex h-10 max-w-[360px] items-center gap-2 rounded-full border border-border bg-card/90 py-2 pl-2 pr-3.5 shadow-md backdrop-blur hover:bg-background focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring">
            <Bot aria-hidden="true" className="h-6 w-6 shrink-0" /><span className="truncate text-[15px] font-medium">{name}</span><ChevronDown aria-hidden="true" className="h-3 w-3 shrink-0" />
          </button>
        </div>
        {children}
      </div>
      {mode !== BotLibraryMode.Closed && <aside ref={paneRef} id={panelId} role={mobile ? 'dialog' : 'complementary'} aria-modal={mobile ? true : undefined} aria-label="Files" className={mobile ? 'absolute inset-0 z-40 flex min-h-0 flex-col bg-card' : 'flex w-[320px] shrink-0 min-h-0 flex-col border-l border-border bg-card'} onKeyDown={event => {
        if (event.key === 'Escape') { event.preventDefault(); event.stopPropagation(); mode === BotLibraryMode.Preview ? back() : close() }
        if (mobile && event.key === 'Tab') {
          const controls = paneRef.current?.querySelectorAll<HTMLElement>('button:not(:disabled), a[href], input, textarea, [tabindex="0"]')
          if (!controls?.length) return
          const first = controls[0], last = controls[controls.length - 1]
          if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last.focus() }
          else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first.focus() }
        }
      }}>
        <header className="flex h-14 shrink-0 items-center gap-2 border-b border-border px-3"><button aria-label="Close files" className={control} onClick={close}><X className="h-4 w-4" /></button><h2 className="text-sm font-medium">Files</h2></header>
        <div ref={scrollRef} className="min-h-0 flex-1 overflow-y-auto">
          {readOnly && <p className="px-4 pt-3 text-xs text-muted-foreground">Read-only</p>}
          {status === BotLibraryStatus.Loading ? <p role="status" className="p-4 text-sm">Loading files…</p> : status === BotLibraryStatus.Unavailable ? <p role="status" className="p-4 text-sm">Files unavailable</p> : status === BotLibraryStatus.Error ? <div className="p-4"><p role="alert" className="text-sm">{error || 'Files could not be loaded.'}</p>{onRetry && <button className={control} onClick={onRetry}>Retry</button>}{entries.length > 0 && <p className="py-2 text-xs text-muted-foreground">Last-known files · unavailable until refreshed</p>}{entries.map(entry => <BotFileLibraryRow key={entry.id} entry={entry} disabled onSelect={() => {}} />)}</div> : mode === BotLibraryMode.Preview && selected ? <><button className={`${control} m-2 flex items-center gap-2`} onClick={back}><ArrowLeft className="h-4 w-4" />Back to files</button><BotFileLibraryPreview entry={selected} renderPreview={renderPreview} /></> : entries.length ? <div className="p-2">{entries.map(entry => <BotFileLibraryRow key={entry.id} entry={entry} onSelect={() => { listScroll.current = scrollRef.current?.scrollTop || 0; setSelectedId(entry.id); setMode(BotLibraryMode.Preview) }} />)}</div> : <p role="status" className="p-4 text-sm text-muted-foreground">No files yet</p>}
          {hasMore && mode === BotLibraryMode.List && status === BotLibraryStatus.Ready && <button className={control} onClick={onLoadMore}>Load more</button>}
        </div>
      </aside>}
    </div>
  </section>
}
