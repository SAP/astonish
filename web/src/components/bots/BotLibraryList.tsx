import type { ReactNode } from 'react'
import { File, FileText, Image, Search } from 'lucide-react'
import { Input } from '@/components/ui/input'

export const BotLibraryStatus = { Ready: 'ready', Loading: 'loading', Error: 'error', Unavailable: 'unavailable' } as const
export type BotLibraryStatus = typeof BotLibraryStatus[keyof typeof BotLibraryStatus]
export const BotLibraryFilter = { All: 'all', Documents: 'documents', Media: 'media', Files: 'files' } as const
export type BotLibraryFilter = typeof BotLibraryFilter[keyof typeof BotLibraryFilter]
/** Ready, immutable artifacts only. Transport/ticket authorization belongs to the caller. */
export interface BotLibraryEntry { id: string; filename: string; title?: string; relativePath: string; size: number; thumbnailUrl?: string; readyAt?: string; mediaType?: string }

const MEDIA = new Set(['png', 'jpg', 'jpeg', 'gif', 'webp', 'svg', 'mp4', 'webm', 'mov', 'mp3', 'wav'])
const DOCUMENTS = new Set(['md', 'txt', 'pdf', 'doc', 'docx', 'html', 'json', 'csv', 'yaml', 'yml'])
const FILTER_LABELS: Record<BotLibraryFilter, string> = { all: 'All', documents: 'Documents', media: 'Media', files: 'Files' }
const DAY = 24 * 60 * 60 * 1000
export const control = 'rounded-md p-2 text-sm hover:bg-background focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring'
export const sizeLabel = (size: number) => size < 1024 ? `${size} B` : size < 1048576 ? `${(size / 1024).toFixed(1)} KB` : `${(size / 1048576).toFixed(1)} MB`

/** Extension-based kind; the media type is a fallback for extensionless names. */
export function classifyEntry(entry: BotLibraryEntry): Exclude<BotLibraryFilter, 'all'> {
  const name = entry.filename || entry.relativePath
  const ext = name.includes('.') ? name.split('.').pop()!.toLowerCase() : ''
  if (MEDIA.has(ext) || /^(image|video|audio)\//.test(entry.mediaType || '')) return BotLibraryFilter.Media
  if (DOCUMENTS.has(ext)) return BotLibraryFilter.Documents
  return BotLibraryFilter.Files
}

const LibraryGroup = { Today: 'Today', Week: 'This week', Older: 'Older' } as const
type LibraryGroup = typeof LibraryGroup[keyof typeof LibraryGroup]
function groupOf(readyAt: string | undefined, now: Date): LibraryGroup {
  const at = readyAt ? new Date(readyAt) : undefined
  if (!at || Number.isNaN(at.getTime())) return LibraryGroup.Older
  if (at.toDateString() === now.toDateString()) return LibraryGroup.Today
  return now.getTime() - at.getTime() < 7 * DAY ? LibraryGroup.Week : LibraryGroup.Older
}
const formatDate = (value?: string) => { const d = value ? new Date(value) : undefined; return d && !Number.isNaN(d.getTime()) ? d.toLocaleDateString() : '' }

function EntryIcon({ entry }: { entry: BotLibraryEntry }) {
  if (entry.thumbnailUrl) return <img src={entry.thumbnailUrl} alt="" className="h-5 w-5 shrink-0 rounded object-cover" />
  const kind = classifyEntry(entry)
  const Icon = kind === BotLibraryFilter.Media ? Image : kind === BotLibraryFilter.Documents ? FileText : File
  return <Icon aria-hidden="true" className="h-4 w-4 shrink-0 text-muted-foreground" />
}

export function BotFileLibraryRow({ entry, disabled, onSelect }: { entry: BotLibraryEntry; disabled?: boolean; onSelect: () => void }) {
  return <button disabled={disabled} onClick={onSelect} title={`${entry.relativePath} · ${sizeLabel(entry.size)}`} className={`${control} flex w-full items-center gap-3 text-left disabled:opacity-50`}>
    <EntryIcon entry={entry} /><span className="min-w-0 flex-1 truncate text-sm">{entry.title || entry.filename}</span>
  </button>
}

export function BotFileLibraryPreview({ entry, renderPreview }: { entry: BotLibraryEntry; renderPreview?: (entry: BotLibraryEntry) => ReactNode }) {
  const date = formatDate(entry.readyAt)
  return <section aria-label={`Preview ${entry.filename}`} className="space-y-3 break-words p-4"><h3 className="text-sm font-medium">{entry.title || entry.filename}</h3><p className="text-xs text-muted-foreground">{entry.relativePath} · {sizeLabel(entry.size)}{date ? ` · ${date}` : ''}</p>{renderPreview ? renderPreview(entry) : <p className="text-sm text-muted-foreground">Preview unavailable</p>}</section>
}

export interface BotLibraryListProps {
  entries: readonly BotLibraryEntry[]; status: BotLibraryStatus; error?: string
  query: string; onQuery: (value: string) => void; filter: BotLibraryFilter; onFilter: (value: BotLibraryFilter) => void
  onSelect: (entry: BotLibraryEntry) => void; onRetry?: () => void; hasMore?: boolean; onLoadMore?: () => void
}

/** Grok-style list: search, type chips, date groups and one-line rows. */
export default function BotLibraryList({ entries, status, error, query, onQuery, filter, onFilter, onSelect, onRetry, hasMore, onLoadMore }: BotLibraryListProps) {
  if (status === BotLibraryStatus.Loading) return <p role="status" className="p-4 text-sm">Loading files…</p>
  if (status === BotLibraryStatus.Unavailable) return <p role="status" className="p-4 text-sm">Files unavailable</p>
  if (status === BotLibraryStatus.Error) return <div className="p-4">
    <p role="alert" className="text-sm">{error || 'Files could not be loaded.'}</p>
    {onRetry && <button className={control} onClick={onRetry}>Retry</button>}
    {entries.length > 0 && <p className="py-2 text-xs text-muted-foreground">Last-known files · unavailable until refreshed</p>}
    {entries.map(entry => <BotFileLibraryRow key={entry.id} entry={entry} disabled onSelect={() => {}} />)}
  </div>
  if (!entries.length) return <p role="status" className="p-4 text-sm text-muted-foreground">No files yet. Files the Bot publishes will appear here.</p>
  const needle = query.trim().toLowerCase()
  const visible = entries.filter(entry => (filter === BotLibraryFilter.All || classifyEntry(entry) === filter) && (!needle || [entry.title, entry.filename, entry.relativePath].some(v => v?.toLowerCase().includes(needle))))
  const now = new Date()
  const groups = [LibraryGroup.Today, LibraryGroup.Week, LibraryGroup.Older].map(label => ({ label, items: visible.filter(entry => groupOf(entry.readyAt, now) === label) })).filter(g => g.items.length)
  return <div className="space-y-3 p-3">
    <div className="relative"><Search aria-hidden="true" className="pointer-events-none absolute left-2.5 top-2.5 h-4 w-4 text-muted-foreground" /><Input aria-label="Search files" placeholder="Search files" value={query} onChange={e => onQuery(e.target.value)} className="pl-8" /></div>
    <div role="group" aria-label="Type" className="flex flex-wrap gap-1.5">
      {Object.values(BotLibraryFilter).map(value => <button key={value} type="button" aria-pressed={filter === value} onClick={() => onFilter(value)} className={`rounded-full border px-3 py-1 text-xs focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring ${filter === value ? 'border-foreground bg-foreground text-background' : 'border-border text-muted-foreground hover:bg-background'}`}>{FILTER_LABELS[value]}</button>)}
    </div>
    {!groups.length && <p role="status" className="px-1 text-sm text-muted-foreground">No files match</p>}
    {groups.map(group => <section key={group.label} aria-label={group.label}>
      <h3 className="px-2 pb-1 text-xs font-medium text-muted-foreground">{group.label}</h3>
      <ul>{group.items.map(entry => <li key={entry.id}><BotFileLibraryRow entry={entry} onSelect={() => onSelect(entry)} /></li>)}</ul>
    </section>)}
    {hasMore && <button className={`${control} w-full text-muted-foreground`} onClick={onLoadMore}>Show more</button>}
  </div>
}
