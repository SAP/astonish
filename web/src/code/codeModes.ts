/**
 * Code Cloud modes. Normal and Plan are per turn — parity with the
 * `astonish code` TUI (Shift+Tab toggles); Plan is the codegraph-guided plan
 * mode, sent as the `graphPlanMode` request flag. Factory is chosen for a
 * session from the home composer: it starts a process run instead of a
 * chat turn and never reaches /api/studio/chat.
 */
export const CodeMode = {
  Normal: 'normal',
  Plan: 'plan',
  Factory: 'factory',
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
  {
    id: CodeMode.Factory,
    label: 'Factory',
    description: 'Runs the full process: requirements, design, plan, implementation, QA review and delivery (a PR for projects)',
    placeholder: 'Describe the feature or fix…',
  },
]

/** Modes that send a chat turn (everything except Factory). */
export function isTurnMode(id: CodeModeId): boolean {
  return id === CodeMode.Normal || id === CodeMode.Plan
}

/** Modes offered by a composer: Factory only on the home composer. */
export function availableCodeModes(allowFactory: boolean): readonly CodeModeInfo[] {
  return allowFactory ? CODE_MODES : CODE_MODES.filter(m => isTurnMode(m.id))
}

const MODE_STORAGE_KEY = 'astonish-code-mode'

export function isCodeMode(value: unknown): value is CodeModeId {
  return CODE_MODES.some(m => m.id === value)
}

export function codeModeInfo(id: CodeModeId): CodeModeInfo {
  return CODE_MODES.find(m => m.id === id) ?? CODE_MODES[0]
}

export function nextCodeMode(id: CodeModeId, opts: { allowFactory?: boolean } = {}): CodeModeId {
  const modes = availableCodeModes(!!opts.allowFactory)
  const idx = modes.findIndex(m => m.id === id)
  return modes[(idx + 1) % modes.length].id
}

export interface ModeRequestFlags {
  graphPlanMode?: true
}

/** Chat request flags for a mode (spread into connectChat params). */
export function modeRequestFlags(id: CodeModeId): ModeRequestFlags {
  if (id === CodeMode.Plan) return { graphPlanMode: true }
  return {}
}

/** Stored mode; Factory is restored only for the home composer. */
export function loadCodeMode(opts: { allowFactory?: boolean } = {}): CodeModeId {
  try {
    const stored = window.localStorage.getItem(MODE_STORAGE_KEY)
    if (!isCodeMode(stored)) return CodeMode.Normal
    if (stored === CodeMode.Factory && !opts.allowFactory) return CodeMode.Normal
    return stored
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
