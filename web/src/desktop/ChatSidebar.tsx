import { useState } from 'react'
import { Cloud, Search, Settings } from 'lucide-react'

import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import PlatformChatsSection, { type PlatformChatsSectionProps } from './PlatformChatsSection'

export interface ChatSidebarProps {
  /** The connected platform's host (header badge). */
  host: string
  chats: Omit<PlatformChatsSectionProps, 'query'>
  /** A short-lived notice (e.g. "Connected to …"), shown under the header. */
  notice?: string | null
  onOpenSettings?: (section?: string) => void
  /** The team switcher, shown when the user is in more than one team. */
  teams?: { list: { slug: string; name: string }[]; current: string; onSelect: (slug: string) => void }
}

/** The Chat section's sidebar, laid out like the Code sidebar. */
export default function ChatSidebar({ host, chats, notice = null, onOpenSettings, teams }: ChatSidebarProps) {
  const [query, setQuery] = useState('')
  const hasChats = chats.chats.length > 0
  return (
    <aside
      aria-label="Chats"
      className="flex h-full w-64 shrink-0 flex-col min-h-0 border-r border-border bg-[color:var(--sidebar-background)]"
    >
      <div className="flex items-center gap-2.5 px-3 pt-3.5 pb-1">
        <span className="flex size-7 items-center justify-center rounded-lg bg-primary/15 text-primary">
          <Cloud className="size-4" aria-hidden />
        </span>
        <span className="min-w-0 flex-1 truncate text-sm font-semibold tracking-tight text-foreground">Astonish</span>
        {host && (
          <Badge variant="outline" className="max-w-28 truncate border-[color:var(--border-soft)] text-[10px] font-medium text-muted-foreground" title={host}>{host}</Badge>
        )}
      </div>

      {teams && teams.list.length > 1 && (
        <div className="px-3 pt-2">
          <label className="flex items-center gap-2 text-xs text-muted-foreground">
            <span className="shrink-0">Team</span>
            <select
              aria-label="Team"
              value={teams.current}
              onChange={e => teams.onSelect(e.target.value)}
              className="h-7 min-w-0 flex-1 truncate rounded-md border border-[color:var(--border-soft)] bg-transparent px-2 text-xs text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
            >
              {!teams.list.some(t => t.slug === teams.current) && teams.current && <option value={teams.current}>{teams.current}</option>}
              {teams.list.map(t => <option key={t.slug} value={t.slug}>{t.name}</option>)}
            </select>
          </label>
        </div>
      )}

      <nav aria-label="Chat list" className="min-h-0 flex-1 overflow-y-auto px-2 pb-3">
        {notice && <p role="status" className="px-2 pt-3 text-xs text-muted-foreground">{notice}</p>}
        {(hasChats || query) && (
          <div className="relative mx-1 mt-3 mb-1.5">
            <Search className="pointer-events-none absolute left-2 top-1/2 size-3.5 -translate-y-1/2 text-muted-foreground" aria-hidden />
            <input
              type="search"
              aria-label="Search chats"
              placeholder="Search chats"
              value={query}
              onChange={e => setQuery(e.target.value)}
              onKeyDown={e => { if (e.key === 'Escape') { e.preventDefault(); setQuery('') } }}
              className="h-7 w-full rounded-md border border-[color:var(--border-soft)] bg-transparent pl-7 pr-2 text-xs text-foreground outline-none placeholder:text-muted-foreground focus-visible:ring-2 focus-visible:ring-ring/50"
            />
          </div>
        )}
        <PlatformChatsSection {...chats} query={query} />
      </nav>

      <div className="border-t border-border px-3 py-3 text-xs">
        <Button variant="ghost" size="sm" className="w-full justify-start" aria-label="Settings" title="Settings (⌘,)" onClick={() => onOpenSettings?.()}>
          <Settings /> Settings
        </Button>
      </div>
    </aside>
  )
}
