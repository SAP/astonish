import { useState } from 'react'
import { MessageSquare, Search, Settings } from 'lucide-react'
import type { ComponentType } from 'react'

import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'
import PlatformChatsSection, { type PlatformChatsSectionProps } from './PlatformChatsSection'

/** The Platform area's menu. Items arrive phase by phase (Flows, Bots,
 *  Apps, Slides later); only built items are listed. */
export const PlatformItem = {
  Chat: 'chat',
} as const
export type PlatformItemId = typeof PlatformItem[keyof typeof PlatformItem]

interface MenuItem {
  id: PlatformItemId
  label: string
  icon: ComponentType<{ className?: string; 'aria-hidden'?: boolean }>
}

export const PLATFORM_ITEMS: readonly MenuItem[] = [
  { id: PlatformItem.Chat, label: 'Chat', icon: MessageSquare },
]

export interface PlatformSidebarProps {
  item: PlatformItemId
  onItemChange: (item: PlatformItemId) => void
  /** The connected platform's host (header subtitle); empty when signed out. */
  host: string
  chats: Omit<PlatformChatsSectionProps, 'query'>
  onOpenSettings?: (section?: string) => void
}

/** The Platform area's sidebar: its menu, then the selected item's list. */
export default function PlatformSidebar({ item, onItemChange, host, chats, onOpenSettings }: PlatformSidebarProps) {
  const [query, setQuery] = useState('')
  const hasChats = chats.chats.length > 0
  return (
    <aside
      aria-label="Platform"
      className="flex h-full w-64 shrink-0 flex-col min-h-0 border-r border-border bg-[color:var(--sidebar-background)]"
    >
      <div className="flex items-center gap-2.5 px-3 pt-3.5 pb-1">
        <span className="min-w-0 flex-1">
          <span className="block truncate text-sm font-semibold tracking-tight text-foreground">Platform</span>
          {host && <span className="block truncate text-[11px] text-muted-foreground">{host}</span>}
        </span>
      </div>

      <nav aria-label="Platform menu" className="px-2 pt-2">
        <ul className="space-y-0.5">
          {PLATFORM_ITEMS.map(m => {
            const active = m.id === item
            const Icon = m.icon
            return (
              <li key={m.id}>
                <button
                  type="button"
                  aria-current={active ? 'page' : undefined}
                  onClick={() => onItemChange(m.id)}
                  className={cn(
                    'flex w-full items-center gap-2.5 rounded-lg border px-2.5 py-1.5 text-left text-[13px] outline-none focus-visible:ring-2 focus-visible:ring-ring/50',
                    active ? 'border-[color:var(--border-soft)] bg-[color:var(--item-active)] text-foreground' : 'border-transparent text-foreground/90 hover:bg-[color:var(--item-hover)]',
                  )}
                >
                  <Icon className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                  {m.label}
                </button>
              </li>
            )
          })}
        </ul>
      </nav>

      <div className="min-h-0 flex-1 overflow-y-auto px-2 pb-3">
        {item === PlatformItem.Chat && (
          <>
            {(hasChats || query) && (
              <div className="relative px-1 pt-3">
                <Search className="pointer-events-none absolute left-3 top-1/2 size-3.5 translate-y-[calc(-50%+6px)] text-muted-foreground" aria-hidden />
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
          </>
        )}
      </div>

      <div className="border-t border-border px-3 py-3 text-xs">
        <Button variant="ghost" size="sm" className="w-full justify-start" aria-label="Settings" title="Settings (⌘,)" onClick={() => onOpenSettings?.()}>
          <Settings /> Settings
        </Button>
      </div>
    </aside>
  )
}
