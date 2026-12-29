import type { CodeProcessView } from '@/api/code'

/** Process tab badge: done/total items while active, ✓ delivered, ! failed. */
export function processBadge(view: CodeProcessView | null | undefined): { text: string; tone: 'active' | 'done' | 'failed' | 'idle' } | null {
  const run = view?.run
  if (!run) return null
  if (run.status === 'delivered') return { text: '✓', tone: 'done' }
  if (run.status === 'failed') return { text: '!', tone: 'failed' }
  if (run.status === 'cancelled') return null
  const counted = run.items.filter(it => it.status !== 'cancelled')
  const done = counted.filter(it => it.status === 'done').length
  return { text: `${done}/${counted.length}`, tone: run.status === 'running' || run.status === 'waiting_user' ? 'active' : 'idle' }
}
