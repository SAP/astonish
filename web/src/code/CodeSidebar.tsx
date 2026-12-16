import { AlertCircle, Code2, Loader2, Pause, Plus, RotateCcw } from 'lucide-react'

import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { cn } from '@/lib/utils'
import { formatTimeAgo } from '@/components/fleet/fleetUtils'
import type { CodeSession, CodeSessionStatus } from '@/api/code'
import { buildPath } from '@/hooks/useHashRouter'

export interface CodeSidebarProps {
  sessions: CodeSession[]
  loading: boolean
  error?: string | null
  activeId: string
  onNavigate: (path: string) => void
  onRetry?: () => void
}

const STATUS_LABEL: Record<CodeSessionStatus, string> = {
  starting: 'starting',
  running: 'running',
  paused: 'paused',
  error: 'error',
  gone: 'gone',
}

function isBusy(s: CodeSession): boolean {
  return s.status === 'starting' || (s.status === 'running' && !!s.isRunning)
}

function sessionStatusLabel(s: CodeSession): string {
  if (s.status === 'running' && s.isRunning) return 'working'
  return STATUS_LABEL[s.status] ?? s.status
}

function StatusIcon({ session }: { session: CodeSession }) {
  if (isBusy(session)) {
    return <Loader2 className="size-3.5 animate-spin text-primary" aria-hidden />
  }
  if (session.status === 'paused') {
    return <Pause className="size-3.5 text-muted-foreground" aria-hidden />
  }
  if (session.status === 'error') {
    return <AlertCircle className="size-3.5 text-destructive" aria-hidden />
  }
  if (session.status === 'gone') {
    return <span className="size-2 rounded-full bg-muted-foreground/40" aria-hidden />
  }
  return <span className="size-2 rounded-full bg-[color:var(--success)] shadow-[0_0_0_3px_color-mix(in_srgb,var(--success)_18%,transparent)]" aria-hidden />
}

function SessionRow({ session, active, onClick }: { session: CodeSession; active: boolean; onClick: () => void }) {
  const title = session.title || 'Untitled session'
  const status = sessionStatusLabel(session)
  return (
    <button
      type="button"
      onClick={onClick}
      aria-label={`session ${title} ${status}`}
      aria-current={active ? 'page' : undefined}
      className={cn(
        'group flex w-full items-center gap-2.5 rounded-lg border px-2.5 py-2 text-left transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring/50',
        active
          ? 'border-[color:var(--border-soft)] bg-[color:var(--item-active)] text-foreground'
          : 'border-transparent text-foreground/90 hover:bg-[color:var(--item-hover)]',
      )}
    >
      <span className="flex size-4 shrink-0 items-center justify-center">
        <StatusIcon session={session} />
      </span>
      <span className="min-w-0 flex-1">
        <span className={cn('block truncate text-[13px] leading-5', session.status === 'paused' && 'text-muted-foreground')}>{title}</span>
      </span>
      <span className="shrink-0 text-[11px] tabular-nums text-muted-foreground">{formatTimeAgo(session.updatedAt)}</span>
    </button>
  )
}

export default function CodeSidebar({ sessions, loading, error, activeId, onNavigate, onRetry }: CodeSidebarProps) {
  const showSkeleton = loading && sessions.length === 0
  return (
    <aside
      aria-label="Code sessions"
      className="flex w-64 shrink-0 flex-col min-h-0 border-r border-border bg-[color:var(--panel-background)]"
    >
      <div className="flex items-center gap-2.5 px-3 pt-3.5 pb-3">
        <span className="flex size-7 items-center justify-center rounded-lg bg-primary/15 text-primary">
          <Code2 className="size-4" aria-hidden />
        </span>
        <span className="min-w-0 flex-1 truncate text-sm font-semibold tracking-tight text-foreground">Astonish Code</span>
        <Badge variant="outline" className="border-[color:var(--border-soft)] text-[10px] font-medium text-muted-foreground">Cloud</Badge>
      </div>

      <div className="px-3">
        <Button className="w-full justify-center" size="sm" onClick={() => onNavigate(buildPath('code'))}>
          <Plus aria-hidden />
          New session
        </Button>
      </div>

      <div className="flex items-center justify-between px-4 pt-5 pb-1.5">
        <span className="text-[11px] font-semibold uppercase tracking-wide text-muted-foreground">Sessions</span>
        {sessions.length > 0 && <span className="text-[11px] tabular-nums text-muted-foreground">{sessions.length}</span>}
      </div>

      <div className="min-h-0 flex-1 overflow-y-auto px-2 pb-3">
        {showSkeleton && (
          <div className="space-y-1.5 px-1" data-testid="code-sessions-loading" aria-busy="true">
            {[0, 1, 2].map(i => (
              <div key={i} className="flex items-center gap-2.5 px-1.5 py-2">
                <Skeleton className="size-3.5 rounded-full" />
                <Skeleton className="h-3.5 flex-1" />
                <Skeleton className="h-3 w-8" />
              </div>
            ))}
          </div>
        )}

        {!showSkeleton && error && (
          <div className="mx-1 rounded-lg px-2 py-2 text-xs text-muted-foreground">
            <p>Couldn't load sessions.</p>
            {onRetry && (
              <button type="button" onClick={onRetry} className="mt-1 inline-flex items-center gap-1 font-medium text-foreground hover:underline">
                <RotateCcw className="size-3" aria-hidden />
                Retry
              </button>
            )}
          </div>
        )}

        {!showSkeleton && !error && sessions.length === 0 && (
          <div className="mx-1 rounded-xl border border-dashed border-border px-3 py-4 text-center">
            <p className="text-[13px] font-medium text-foreground">No sessions yet</p>
            <p className="mt-1 text-xs leading-relaxed text-muted-foreground">
              Describe something to build and Astonish spins up a container for it.
            </p>
          </div>
        )}

        {sessions.length > 0 && (
          <div className="space-y-0.5" role="list">
            {sessions.map(s => (
              <div role="listitem" key={s.id}>
                <SessionRow
                  session={s}
                  active={s.id === activeId}
                  onClick={() => onNavigate(buildPath('code', { sessionId: s.id }))}
                />
              </div>
            ))}
          </div>
        )}
      </div>

      <div className="border-t border-[color:var(--border-soft)] px-4 py-3 text-[11px] text-muted-foreground">
        Projects &amp; GitHub publishing — coming next
      </div>
    </aside>
  )
}
