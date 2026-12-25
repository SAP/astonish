import type { AgentHandoffView } from './types'

/** Token count: "950", "3.4k", "12k". */
export function fmtTokens(n: number): string {
  return n >= 1000 ? `${(n / 1000).toFixed(n >= 10000 ? 0 : 1)}k` : String(n)
}

/** Elapsed time of a running turn: "<1 min", "N min", "Hh Mm". */
export function fmtElapsed(seconds: number): string {
  if (seconds < 60) return '<1 min'
  const min = Math.floor(seconds / 60)
  if (min < 60) return `${min} min`
  return `${Math.floor(min / 60)}h ${min % 60}m`
}

/** The "N files changed" count of a `git diff --stat` summary, if any. */
function filesChanged(changes?: string): number | undefined {
  const m = changes?.trim().split('\n').pop()?.match(/(\d+) files? changed/)
  return m ? Number(m[1]) : undefined
}

/** The status line of a working role: elapsed time, last action, files changed. */
export function workingLine(h?: AgentHandoffView): { text: string; title?: string } {
  const parts = ['working']
  if (h?.elapsedSeconds !== undefined) parts.push(fmtElapsed(h.elapsedSeconds))
  const actions = h?.progress?.actions ?? []
  if (actions.length > 0) parts.push(actions[actions.length - 1])
  const n = filesChanged(h?.progress?.changes)
  if (n !== undefined) parts.push(`${n} file${n === 1 ? '' : 's'} changed`)
  if (h?.stopRequested) parts.push('stopping…')
  const title = h?.progress ? [...actions, h.progress.changes ?? ''].filter(Boolean).join('\n') : undefined
  return { text: parts.join(' · '), title }
}
