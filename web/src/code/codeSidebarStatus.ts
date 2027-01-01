// Status helpers and row styles shared by the web Code Cloud sidebar
// (CodeSidebar) and the desktop app's Cloud group (desktop/CloudGroup).
// Kept apart from the components so fast refresh keeps working.
import type { CodeSession, CodeSessionStatus } from '@/api/code'

const STATUS_LABEL: Record<CodeSessionStatus, string> = {
  starting: 'starting',
  running: 'running',
  paused: 'paused',
  error: 'error',
  gone: 'gone',
}

export function isBusy(s: CodeSession): boolean {
  return s.status === 'starting' || (s.status === 'running' && !!s.isRunning)
}

export function sessionStatusLabel(s: CodeSession): string {
  if (s.process?.gates) return 'Factory · needs your approval'
  if (s.process?.status === 'waiting_user') return 'Factory · waiting for you'
  if (s.process?.status === 'running') return `Factory · ${s.process.open ?? 0} open`
  if (s.process?.status === 'interrupted' && s.process.reason) return 'Factory · interrupted'
  if (s.process?.status === 'paused' || s.process?.status === 'interrupted') return 'Factory · paused'
  if (s.status === 'running' && s.isRunning) return 'working'
  return STATUS_LABEL[s.status] ?? s.status
}

/** Optimistic rows shown while the create request is in flight. */
export function isPendingSession(s: CodeSession): boolean {
  return s.id.startsWith('pending-')
}

export const SUCCESS_DOT = 'size-2 rounded-full bg-[color:var(--success)] shadow-[0_0_0_3px_color-mix(in_srgb,var(--success)_18%,transparent)]'

export const ROW = 'group flex w-full items-center gap-2.5 rounded-lg border px-2.5 py-2 text-left transition-colors outline-none focus-visible:ring-2 focus-visible:ring-ring/50'
export const ROW_ACTIVE = 'border-[color:var(--border-soft)] bg-[color:var(--item-active)] text-foreground'
export const ROW_IDLE = 'border-transparent text-foreground/90 hover:bg-[color:var(--item-hover)]'
export const ICON_BUTTON = 'inline-flex size-6 shrink-0 items-center justify-center rounded-md text-muted-foreground hover:bg-[color:var(--item-hover)] hover:text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring/50 disabled:pointer-events-none disabled:opacity-40'
