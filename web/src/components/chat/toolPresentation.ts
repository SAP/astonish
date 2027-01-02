// How a tool call reads in the chat: a plain-language title for a step or an
// approval ("Ran `git status`", "Read pkg/x.go") and a structured view of its
// arguments and result (a command with its output, a file's content, search
// matches). Tools without a better view fall back to pretty-printed JSON.

export type ToolTitleTense = 'past' | 'running' | 'request'

export interface ToolTitle {
  /** Verb phrase, e.g. "Ran", "Reading", "Run a command". */
  verb: string
  /** Subject shown after the verb (command, path, query, URL), or ''. */
  detail: string
  /** Show the detail in monospace (commands, paths, URLs). */
  mono: boolean
}

export type ToolView =
  | { kind: 'command'; command: string; cwd?: string; output?: string; exitCode?: number; running?: boolean }
  | { kind: 'file'; path: string; content?: string; range?: string }
  | { kind: 'search'; query: string; where?: string; matches: SearchMatch[]; total?: number }
  | { kind: 'fields'; fields: ToolField[]; result?: string }

export interface SearchMatch { file: string; line?: number; text: string }
export interface ToolField { key: string; value: string; multiline: boolean }

function obj(v: unknown): Record<string, unknown> | undefined {
  if (v && typeof v === 'object' && !Array.isArray(v)) return v as Record<string, unknown>
  if (typeof v === 'string') {
    const t = v.trim()
    if (t.startsWith('{')) {
      try {
        const parsed = JSON.parse(t)
        if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) return parsed as Record<string, unknown>
      } catch { /* not JSON */ }
    }
  }
  return undefined
}

function str(a: Record<string, unknown> | undefined, ...keys: string[]): string | undefined {
  if (!a) return undefined
  for (const k of keys) {
    const v = a[k]
    if (typeof v === 'string' && v.trim()) return v.trim()
  }
  return undefined
}

function num(a: Record<string, unknown> | undefined, key: string): number | undefined {
  const v = a?.[key]
  return typeof v === 'number' && Number.isFinite(v) ? v : undefined
}

function oneLine(s: string, max = 90): string {
  const t = s.replace(/\s+/g, ' ').trim()
  return t.length <= max ? t : `${t.slice(0, max - 1)}…`
}

const SHELL_TOOLS = new Set(['shell_command', 'bash', 'run_command', 'exec_command'])
const READ_TOOLS = new Set(['read_file', 'read_pdf'])
const WRITE_TOOLS = new Set(['write_file', 'edit_file'])
const SEARCH_TOOLS = new Set(['grep_search', 'search_tools', 'search_flows', 'email_search', 'web_search', 'perplexity_web_search'])
const FETCH_TOOLS = new Set(['web_fetch', 'http_request'])
const LIST_TOOLS = new Set(['find_files', 'file_tree', 'repo_map'])
const CODE_TOOLS = new Set(['code_definition', 'code_references', 'codegraph_explore'])

function isShell(name: string, args: Record<string, unknown> | undefined): boolean {
  return SHELL_TOOLS.has(name) || (/shell|command|bash|exec/i.test(name) && !!str(args, 'command', 'cmd'))
}

const VERBS: Record<string, Record<ToolTitleTense, string>> = {
  command: { past: 'Ran', running: 'Running', request: 'Run a command' },
  read: { past: 'Read', running: 'Reading', request: 'Read a file' },
  write: { past: 'Wrote', running: 'Writing', request: 'Write a file' },
  edit: { past: 'Edited', running: 'Editing', request: 'Edit a file' },
  search: { past: 'Searched for', running: 'Searching for', request: 'Search' },
  fetch: { past: 'Fetched', running: 'Fetching', request: 'Fetch a URL' },
  list: { past: 'Listed', running: 'Listing', request: 'List files' },
  code: { past: 'Looked up', running: 'Looking up', request: 'Look up code' },
  navigate: { past: 'Opened', running: 'Opening', request: 'Open a page' },
}

/** The plain-language title of a tool call. */
export function toolTitle(toolName: string, rawArgs: unknown, tense: ToolTitleTense): ToolTitle {
  const name = (toolName || 'tool').toLowerCase()
  const args = obj(rawArgs)
  const verb = (k: string) => VERBS[k][tense]
  if (isShell(name, args)) {
    const command = str(args, 'command', 'cmd')
    return { verb: verb('command'), detail: command ? oneLine(command) : '', mono: true }
  }
  const path = str(args, 'path', 'file_path', 'file', 'filename')
  if (READ_TOOLS.has(name)) return { verb: verb('read'), detail: path ?? '', mono: true }
  if (name === 'write_file') return { verb: verb('write'), detail: path ?? '', mono: true }
  if (name === 'edit_file') return { verb: verb('edit'), detail: path ?? '', mono: true }
  if (SEARCH_TOOLS.has(name)) {
    const q = str(args, 'pattern', 'query', 'regex', 'search', 'symbol')
    return { verb: verb('search'), detail: q ? `“${oneLine(q, 60)}”` : '', mono: false }
  }
  if (FETCH_TOOLS.has(name)) return { verb: verb('fetch'), detail: str(args, 'url') ?? '', mono: true }
  if (LIST_TOOLS.has(name)) return { verb: verb('list'), detail: str(args, 'pattern', 'search_path', 'path') ?? '', mono: true }
  if (CODE_TOOLS.has(name)) {
    const s = str(args, 'symbol', 'query')
    return { verb: verb('code'), detail: s ? oneLine(s, 60) : '', mono: true }
  }
  if (name === 'browser_navigate') return { verb: verb('navigate'), detail: str(args, 'url') ?? '', mono: true }
  if (name === 'process_write') {
    const input = str(args, 'input')
    const w = { past: 'Sent input', running: 'Sending input', request: 'Send input to a process' }[tense]
    return { verb: w, detail: input ? oneLine(input, 60) : '', mono: true }
  }
  // Any other tool: its name, in words.
  const words = toolName.replace(/[_-]+/g, ' ').trim()
  const label = words ? words.charAt(0).toUpperCase() + words.slice(1) : 'Tool'
  // In an approval the tool name is shown as a tag next to the title.
  return { verb: tense === 'request' ? `Use ${words || 'a tool'}` : label, detail: '', mono: false }
}

/** The title as one string (for aria-labels and tests). */
export function toolTitleText(t: ToolTitle): string {
  return t.detail ? `${t.verb} ${t.detail}` : t.verb
}

/** Longest payload text shown before it is cut. */
export const TOOL_TEXT_LIMIT = 20000

export function clip(s: string, max = TOOL_TEXT_LIMIT): string {
  return s.length > max ? `${s.slice(0, max)}\n…` : s
}

function pretty(v: unknown): string {
  if (typeof v === 'string') return v
  try { return JSON.stringify(v, null, 2) } catch { return String(v) }
}

/** Fields of an argument object, values stringified (strings as is). */
export function toolFields(rawArgs: unknown): ToolField[] {
  const args = obj(rawArgs)
  if (!args) return rawArgs === undefined || rawArgs === null || rawArgs === '' ? [] : [{ key: 'input', value: clip(pretty(rawArgs)), multiline: true }]
  return Object.entries(args).map(([key, v]) => {
    const value = clip(pretty(v))
    return { key, value, multiline: value.includes('\n') || value.length > 80 }
  })
}

/** A structured view of a step's arguments and result. */
export function toolView(toolName: string, rawArgs: unknown, rawResult: unknown, running = false): ToolView {
  const name = (toolName || '').toLowerCase()
  const args = obj(rawArgs)
  const result = obj(rawResult)
  if (isShell(name, args)) {
    const command = str(args, 'command', 'cmd') ?? ''
    let output: string | undefined
    if (result) output = [str(result, 'stdout', 'output'), str(result, 'stderr')].filter(Boolean).join('\n') || undefined
    else if (typeof rawResult === 'string') output = rawResult
    return {
      kind: 'command', command, cwd: str(args, 'working_dir', 'cwd', 'dir'),
      output: output === undefined ? undefined : clip(output),
      exitCode: num(result, 'exit_code') ?? num(result, 'exitCode'), running,
    }
  }
  if (READ_TOOLS.has(name)) {
    const path = str(args, 'path', 'file_path', 'file') ?? ''
    const content = str(result, 'content') ?? (typeof rawResult === 'string' ? rawResult : undefined)
    const off = num(args, 'offset'); const lim = num(args, 'limit')
    const range = str(result, 'range') ?? (off !== undefined || lim !== undefined ? `from line ${off ?? 1}${lim ? `, ${lim} lines` : ''}` : undefined)
    return { kind: 'file', path, content: content === undefined ? undefined : clip(content), range }
  }
  if (SEARCH_TOOLS.has(name) && Array.isArray(result?.matches)) {
    const matches = (result.matches as unknown[]).flatMap(m => {
      const o = obj(m)
      if (!o) return []
      const text = typeof o.content === 'string' ? o.content : typeof o.text === 'string' ? o.text : ''
      const file = typeof o.file === 'string' ? o.file : typeof o.path === 'string' ? o.path : ''
      return [{ file, line: num(o, 'line_number') ?? num(o, 'line'), text }]
    })
    return {
      kind: 'search', query: str(args, 'pattern', 'query', 'regex') ?? '',
      where: str(args, 'search_path', 'path') ?? str(result, 'search_in'), matches, total: num(result, 'total'),
    }
  }
  return {
    kind: 'fields',
    fields: WRITE_TOOLS.has(name) ? toolFields(rawArgs).filter(f => !['content', 'old_string', 'new_string'].includes(f.key)) : toolFields(rawArgs),
    result: rawResult === undefined ? undefined : clip(pretty(rawResult)),
  }
}
