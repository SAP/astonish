import type { CodeSession } from '@/api/code'

/** True while the session view should show the startup overlay. */
export function startupVisible(session: CodeSession): boolean {
  if (session.status === 'starting') return true
  return session.status === 'error' && !!session.startup && !session.startup.done
}
