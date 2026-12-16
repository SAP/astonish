/**
 * Code Cloud turn modes — parity with the `astonish code` TUI: Normal and
 * Plan (Shift+Tab toggles). Plan is the codegraph-guided plan mode; on the
 * wire it is the `graphPlanMode` request flag, exactly as the TUI sends it.
 */
export const CodeMode = {
  Normal: 'normal',
  Plan: 'plan',
} as const

export type CodeModeId = typeof CodeMode[keyof typeof CodeMode]

export interface CodeModeInfo {
  id: CodeModeId
  label: string
  description: string
  placeholder: string
}

export const CODE_MODES: readonly CodeModeInfo[] = [
  {
    id: CodeMode.Normal,
    label: 'Normal',
    description: 'Agent works directly',
    placeholder: 'Describe what to build from scratch…',
  },
  {
    id: CodeMode.Plan,
    label: 'Plan',
    description: 'Maps the code, plans first, you approve, then it builds',
    placeholder: 'Describe the goal — Astonish plans before building…',
  },
]

const MODE_STORAGE_KEY = 'astonish-code-mode'

export function isCodeMode(value: unknown): value is CodeModeId {
  return CODE_MODES.some(m => m.id === value)
}

export function codeModeInfo(id: CodeModeId): CodeModeInfo {
  return CODE_MODES.find(m => m.id === id) ?? CODE_MODES[0]
}

export function nextCodeMode(id: CodeModeId): CodeModeId {
  const idx = CODE_MODES.findIndex(m => m.id === id)
  return CODE_MODES[(idx + 1) % CODE_MODES.length].id
}

export interface ModeRequestFlags {
  graphPlanMode?: true
}

/** Chat request flags for a mode (spread into connectChat params). */
export function modeRequestFlags(id: CodeModeId): ModeRequestFlags {
  if (id === CodeMode.Plan) return { graphPlanMode: true }
  return {}
}

export function loadCodeMode(): CodeModeId {
  try {
    const stored = window.localStorage.getItem(MODE_STORAGE_KEY)
    return isCodeMode(stored) ? stored : CodeMode.Normal
  } catch {
    return CodeMode.Normal
  }
}

export function saveCodeMode(id: CodeModeId): void {
  try {
    window.localStorage.setItem(MODE_STORAGE_KEY, id)
  } catch {
    // Storage unavailable (private mode / quota) — mode stays in memory only.
  }
}

/** Home suggestion chips; each starts a session immediately. */
export const CODE_SUGGESTIONS = [
  'Build a todo app with Vite and React',
  'Create a REST API for notes with Express and SQLite',
  'Make a real-time markdown previewer',
] as const

const TITLE_MAX = 60

/** Session title derived from the first prompt (first line, ≤60 chars). */
export function titleFrom(text: string): string {
  const firstLine = text.trim().split('\n')[0].trim()
  if (firstLine.length <= TITLE_MAX) return firstLine
  return `${firstLine.slice(0, TITLE_MAX - 1).trimEnd()}…`
}
