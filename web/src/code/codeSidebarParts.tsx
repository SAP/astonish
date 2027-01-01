// Row parts shared by the web Code Cloud sidebar (CodeSidebar) and the
// desktop app's Cloud group (desktop/CloudGroup).
import { AlertCircle, GitBranch, Loader2, Pause } from 'lucide-react'

import { Skeleton } from '@/components/ui/skeleton'
import { cn } from '@/lib/utils'
import { formatTimeAgo } from '@/components/fleet/fleetUtils'
import type { CodeProject, CodeSession } from '@/api/code'
import { isBusy, isPendingSession, ROW, ROW_ACTIVE, ROW_IDLE, sessionStatusLabel, SUCCESS_DOT } from './codeSidebarStatus'

export function StatusIcon({ session }: { session: CodeSession }) {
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
  return <span className={SUCCESS_DOT} aria-hidden />
}

export function ProjectStatusIcon({ project }: { project: CodeProject }) {
  if (project.status === 'publishing') return <Loader2 className="size-3.5 animate-spin text-primary" aria-hidden />
  if (project.status === 'failed') return <span className="size-2 rounded-full bg-destructive" aria-hidden />
  return <span className={SUCCESS_DOT} aria-hidden />
}

export function SessionRow({ session, active, nested, onClick }: { session: CodeSession; active: boolean; nested?: boolean; onClick: () => void }) {
  const title = session.title || 'Untitled session'
  const status = sessionStatusLabel(session)
  const pending = isPendingSession(session)
  return (
    <button
      type="button"
      onClick={pending ? undefined : onClick}
      disabled={pending}
      data-pending={pending || undefined}
      aria-label={`session ${title} ${status}`}
      aria-current={active ? 'page' : undefined}
      className={cn(ROW, active ? ROW_ACTIVE : ROW_IDLE, nested && 'py-1.5')}
    >
      <span className="flex size-4 shrink-0 items-center justify-center">
        <StatusIcon session={session} />
      </span>
      <span className="min-w-0 flex-1">
        <span className={cn('block truncate text-[13px] leading-5', session.status === 'paused' && 'text-muted-foreground')}>{title}</span>
      </span>
      {session.role === 'origin' && <GitBranch className="size-3 shrink-0 text-muted-foreground" aria-label="origin" />}
      <span className="shrink-0 text-[11px] tabular-nums text-muted-foreground">{formatTimeAgo(session.updatedAt)}</span>
    </button>
  )
}

export function SkeletonRows({ testId }: { testId: string }) {
  return (
    <div className="space-y-1.5 px-1" data-testid={testId} aria-busy="true">
      {[0, 1, 2].map(i => (
        <div key={i} className="flex items-center gap-2.5 px-1.5 py-2">
          <Skeleton className="size-3.5 rounded-full" />
          <Skeleton className="h-3.5 flex-1" />
          <Skeleton className="h-3 w-8" />
        </div>
      ))}
    </div>
  )
}
