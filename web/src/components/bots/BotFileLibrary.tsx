import { useEffect, useId, useRef, useState, type ReactNode } from 'react'
import { Bot, ChevronDown, ArrowLeft, X } from 'lucide-react'
import BotLibraryList, { BotFileLibraryPreview, BotLibraryFilter, BotLibraryStatus, control, type BotLibraryEntry } from './BotLibraryList'

export { BotFileLibraryRow, BotFileLibraryPreview, BotLibraryFilter, BotLibraryStatus, classifyEntry } from './BotLibraryList'
export type { BotLibraryEntry } from './BotLibraryList'
export const BotLibraryMode = { Closed: 'closed', List: 'list', Preview: 'preview' } as const
export type BotLibraryMode = typeof BotLibraryMode[keyof typeof BotLibraryMode]
export const BotPanelTab = { Identity: 'identity', Library: 'library' } as const
export type BotPanelTab = typeof BotPanelTab[keyof typeof BotPanelTab]
export type BotPanelDepth = 'root' | 'detail'
export interface BotIdentityRenderContext { onNavigate: (depth: BotPanelDepth, back?: () => void) => void }
export interface BotFileLibraryProps {
  entries: readonly BotLibraryEntry[]; status?: BotLibraryStatus; error?: string; readOnly?: boolean
  onRetry?: () => void; onOpen?: () => void; onClose?: () => void; onLoadMore?: () => void; hasMore?: boolean; renderPreview?: (entry: BotLibraryEntry) => ReactNode
  renderIdentity?: (ctx: BotIdentityRenderContext) => ReactNode; defaultTab?: BotPanelTab
}

/** Shared production layout, also used by the dev-only controlled fixture. */
export function BotFilesWorkspaceShell({ name, identity, children, entries, status = BotLibraryStatus.Ready, error, readOnly, onRetry, renderPreview, onOpen, onClose, onLoadMore, hasMore, renderIdentity, defaultTab }: BotFileLibraryProps & { name: string; identity: string; children: ReactNode }) {
  const initialTab = defaultTab ?? (renderIdentity ? BotPanelTab.Identity : BotPanelTab.Library)
  const [mode, setMode] = useState<BotLibraryMode>(BotLibraryMode.Closed)
  const [tab, setTab] = useState<BotPanelTab>(initialTab)
  const [selectedId, setSelectedId] = useState<string>()
  const [query, setQuery] = useState('')
  const [filter, setFilter] = useState<BotLibraryFilter>(BotLibraryFilter.All)
  const [mobile, setMobile] = useState(() => typeof matchMedia !== 'undefined' && matchMedia('(max-width: 767px)').matches)
  const titleRef = useRef<HTMLButtonElement>(null)
  const workspaceRef = useRef<HTMLElement>(null)
  const paneRef = useRef<HTMLElement>(null)
  const scrollRef = useRef<HTMLDivElement>(null)
  const listScroll = useRef(0)
  const identityBack = useRef<(() => void) | undefined>(undefined)
  const panelId = useId()
  const selected = status === BotLibraryStatus.Ready ? entries.find(entry => entry.id === selectedId) : undefined
  const close = () => { setMode(BotLibraryMode.Closed); onClose?.(); setSelectedId(undefined); identityBack.current = undefined; titleRef.current?.focus() }
  const back = () => { setMode(BotLibraryMode.List); setSelectedId(undefined); requestAnimationFrame(() => { if (scrollRef.current) scrollRef.current.scrollTop = listScroll.current }) }
  // Escape walks back one level: preview → list, identity detail → identity root, root → closed.
  const escape = () => {
    if (tab === BotPanelTab.Library && mode === BotLibraryMode.Preview) back()
    else if (tab === BotPanelTab.Identity && identityBack.current) { const fn = identityBack.current; identityBack.current = undefined; fn() }
    else close()
  }
  const navigate: BotIdentityRenderContext['onNavigate'] = (depth, backFn) => { identityBack.current = depth === 'detail' ? backFn : undefined }
  const previousIdentity = useRef(identity)
  useEffect(() => {
    if (previousIdentity.current !== identity) { setMode(BotLibraryMode.Closed); setSelectedId(undefined); setTab(initialTab); setQuery(''); setFilter(BotLibraryFilter.All); identityBack.current = undefined }
    previousIdentity.current = identity
  }, [identity, initialTab])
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
  const open = mode !== BotLibraryMode.Closed
  const switchTab = (next: BotPanelTab) => { setTab(next); identityBack.current = undefined; if (mode === BotLibraryMode.Preview) { setMode(BotLibraryMode.List); setSelectedId(undefined) } }
  const tabButton = (value: BotPanelTab, label: string) => <button role="tab" aria-selected={tab === value} aria-controls={`${panelId}-${value}`} id={`${panelId}-tab-${value}`} onClick={() => switchTab(value)} className={`rounded-full px-3 py-1.5 text-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring ${tab === value ? 'bg-background font-medium text-foreground' : 'text-muted-foreground hover:text-foreground'}`}>{label}</button>
  return <section ref={workspaceRef} aria-label="Bot workspace" className="relative flex flex-1 min-w-0 min-h-0 flex-col overflow-hidden bg-background text-foreground" onKeyDown={event => {
    if (event.key === 'Escape' && open) { event.preventDefault(); event.stopPropagation(); escape() }
  }}>
    <div className="flex flex-1 min-h-0 min-w-0">
      <div inert={mobile && open ? true : undefined} className="relative flex flex-1 min-h-0 min-w-0 flex-col">
        {/* Floating title pill: overlays the chat instead of reserving a header row. */}
        <div className="pointer-events-none absolute inset-x-0 top-3 z-30 flex justify-center px-4">
          <button ref={titleRef} aria-label={`${name} details`} aria-expanded={open} aria-controls={panelId} onClick={() => open ? close() : (onOpen?.(), setMode(BotLibraryMode.List))} className="pointer-events-auto flex h-10 max-w-[360px] items-center gap-2 rounded-full border border-border bg-card/90 py-2 pl-2 pr-3.5 shadow-md backdrop-blur hover:bg-background focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring">
            <Bot aria-hidden="true" className="h-6 w-6 shrink-0" /><span className="truncate text-[15px] font-medium">{name}</span><ChevronDown aria-hidden="true" className="h-3 w-3 shrink-0" />
          </button>
        </div>
        {children}
      </div>
      {open && <aside ref={paneRef} id={panelId} role={mobile ? 'dialog' : 'complementary'} aria-modal={mobile ? true : undefined} aria-label="Bot details" className={mobile ? 'absolute inset-0 z-40 flex min-h-0 flex-col bg-card' : 'flex w-[400px] shrink-0 min-h-0 flex-col border-l border-border bg-card'} onKeyDown={event => {
        if (event.key === 'Escape') { event.preventDefault(); event.stopPropagation(); escape() }
        if (mobile && event.key === 'Tab') {
          const controls = paneRef.current?.querySelectorAll<HTMLElement>('button:not(:disabled), a[href], input, textarea, [tabindex="0"]')
          if (!controls?.length) return
          const first = controls[0], last = controls[controls.length - 1]
          if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last.focus() }
          else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first.focus() }
        }
      }}>
        <header className="flex h-14 shrink-0 items-center gap-2 border-b border-border px-3">
          <button aria-label="Close details" className={control} onClick={close}><X className="h-4 w-4" /></button>
          <div role="tablist" aria-label="Bot details sections" className="flex items-center gap-1 rounded-full bg-muted/60 p-1">
            {renderIdentity && tabButton(BotPanelTab.Identity, 'Identity')}
            {tabButton(BotPanelTab.Library, 'Library')}
          </div>
        </header>
        <div ref={scrollRef} className="min-h-0 flex-1 overflow-y-auto">
          {readOnly && <p className="px-4 pt-3 text-xs text-muted-foreground">Read-only</p>}
          {tab === BotPanelTab.Identity && renderIdentity ? <div role="tabpanel" id={`${panelId}-${BotPanelTab.Identity}`} aria-labelledby={`${panelId}-tab-${BotPanelTab.Identity}`}>{renderIdentity({ onNavigate: navigate })}</div>
            : <div role="tabpanel" id={`${panelId}-${BotPanelTab.Library}`} aria-labelledby={`${panelId}-tab-${BotPanelTab.Library}`}>
              {mode === BotLibraryMode.Preview && selected ? <><button className={`${control} m-2 flex items-center gap-2`} onClick={back}><ArrowLeft className="h-4 w-4" />Back to files</button><BotFileLibraryPreview entry={selected} renderPreview={renderPreview} /></>
                : <BotLibraryList entries={entries} status={status} error={error} query={query} onQuery={setQuery} filter={filter} onFilter={setFilter} onRetry={onRetry} hasMore={hasMore && status === BotLibraryStatus.Ready} onLoadMore={onLoadMore} onSelect={entry => { listScroll.current = scrollRef.current?.scrollTop || 0; setSelectedId(entry.id); setMode(BotLibraryMode.Preview) }} />}
            </div>}
        </div>
      </aside>}
    </div>
  </section>
}
