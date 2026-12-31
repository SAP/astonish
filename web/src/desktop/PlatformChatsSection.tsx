import { useMemo } from 'react'
import type { ReactNode } from 'react'
import { Cloud, Plus, RefreshCw } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import type { LocalSession } from './localEngine'
import type { PlatformChat } from './platformChats'
import SidebarSessionRow, { filterSessions } from './SidebarSessionRow'
import { PlatformChatsStatus, type PlatformChatsStatusId } from './usePlatformChats'

export interface PlatformChatsSectionProps {
  status: PlatformChatsStatusId
  chats: PlatformChat[]
  error: string | null
  query: string
  activeChatId: string | null
  streamingChatId: string | null
  host: string
  onOpen: (id: string) => void
  onNew?: () => void
  onDelete?: (id: string) => Promise<void>
  onConnect?: () => void
  onSignIn?: () => void
  onRetry: () => void
}

const ICON_BUTTON = 'inline-flex size-6 shrink-0 items-center justify-center rounded-md text-muted-foreground hover:bg-[color:var(--item-hover)] hover:text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring/50 disabled:pointer-events-none disabled:opacity-40'

function Header({ count, action }: { count: number; action?: ReactNode }) {
  return (
    <div className="flex items-center justify-between gap-1 px-2 pt-4 pb-1.5">
      <span className="flex-1 text-[11px] font-semibold uppercase tracking-wide text-muted-foreground">Chats</span>
      {count > 0 && <span className="text-[11px] tabular-nums text-muted-foreground">{count}</span>}
      {action}
    </div>
  )
}

function asRow(c: PlatformChat, working: boolean): LocalSession {
  return { id: c.id, title: c.title, updatedAt: c.updatedAt, messageCount: c.messageCount, working, readOnly: false }
}

/** The sidebar's platform Studio chats. */
export default function PlatformChatsSection({
  status, chats, error, query, activeChatId, streamingChatId, host,
  onOpen, onNew, onDelete, onConnect, onSignIn, onRetry,
}: PlatformChatsSectionProps) {
  const filtered = useMemo(() => filterSessions(chats, query), [chats, query])
  if (status === PlatformChatsStatus.Hidden) return null
  if (status === PlatformChatsStatus.Disconnected) {
    return (
      <section aria-label="Chats">
        <Header count={0} />
        <button type="button" onClick={onConnect}
          className="mx-1 flex w-[calc(100%-0.5rem)] items-center gap-2 rounded-md px-2 py-1.5 text-left text-xs text-muted-foreground hover:bg-[color:var(--item-hover)] hover:text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring/50">
          <Cloud className="size-3.5 shrink-0" aria-hidden /> Connect to a platform
        </button>
      </section>
    )
  }
  if (status === PlatformChatsStatus.Expired) {
    return (
      <section aria-label="Chats">
        <Header count={0} />
        <div className="mx-1 space-y-1.5 px-2 py-1.5 text-xs text-muted-foreground">
          <p>Signed out of {host}</p>
          <Button size="sm" variant="outline" onClick={onSignIn}>Sign in again</Button>
        </div>
      </section>
    )
  }
  const ready = status === PlatformChatsStatus.Ready
  const canCreate = !!onNew && (ready || status === PlatformChatsStatus.Loading || status === PlatformChatsStatus.Failed)
  const action = canCreate ? (
    <button type="button" aria-label="New chat" title="New chat" onClick={onNew} className={ICON_BUTTON}>
      <Plus className="size-3.5" aria-hidden />
    </button>
  ) : undefined

  return (
    <section aria-label="Chats">
      <Header count={ready ? chats.length : 0} action={action} />
      {status === PlatformChatsStatus.Loading && (
        <div className="space-y-1.5 px-1" aria-label="Loading chats">
          {[0, 1].map(i => (
            <div key={i} className="flex items-center gap-2.5 px-1.5 py-2">
              <Skeleton className="size-3.5 rounded-full" />
              <Skeleton className="h-3.5 flex-1" />
            </div>
          ))}
        </div>
      )}
      {status === PlatformChatsStatus.Failed && (
        <div role="alert" className="mx-1 space-y-1.5 px-2 py-1.5 text-xs text-destructive">
          <p>{error || 'Could not load the chats.'}</p>
          <Button size="sm" variant="outline" onClick={onRetry}><RefreshCw /> Retry</Button>
        </div>
      )}
      {ready && chats.length === 0 && (
        <p className="mx-1 px-2 py-1.5 text-xs text-muted-foreground">No chats yet</p>
      )}
      {ready && filtered.length > 0 && (
        <ul className="space-y-0.5" aria-label="Platform chats">
          {filtered.map(c => {
            const working = c.id === streamingChatId
            return (
              <li key={c.id}>
                <SidebarSessionRow
                  session={asRow(c, working)}
                  repoName={host}
                  active={c.id === activeChatId}
                  working={working}
                  onOpen={() => onOpen(c.id)}
                  onDelete={onDelete ? () => onDelete(c.id) : undefined}
                />
              </li>
            )
          })}
        </ul>
      )}
    </section>
  )
}
