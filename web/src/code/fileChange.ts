import type { ToolActivityStep } from '@/components/chat/toolActivity'

/** One row of a tool's verification_context ("@@ name:N", "+ 12| text", "- 3| text", "  4| text"). */
export interface FileChangeRow {
  kind: '+' | '-' | ' ' | '…'
  n?: number
  text: string
}

export interface FileChange {
  path: string
  created: boolean
  rows: FileChangeRow[]
  added: number
  removed: number
}

const HEADER_RE = /^@@\s+([^:]+?)(?::(\d+))?(?:\s+\(([^)]*)\))?\s*$/
const LINE_RE = /^([+\- ])\s+(\d+)\|\s?(.*)$/

/**
 * Parses the verification_context write_file / edit_file return after a
 * successful write: the same text the TUI renders as its file diff
 * (pkg/tui/render/diff.go parseVerificationContext).
 */
export function parseVerificationContext(vc: string): { name: string; created: boolean; rows: FileChangeRow[] } {
  const lines = vc.replace(/\s+$/, '').split('\n')
  let name = ''
  let created = false
  let start = 0
  const head = HEADER_RE.exec((lines[0] ?? '').trim())
  if (head) {
    name = head[1]
    created = (head[3] ?? '').includes('created')
    start = 1
  }
  const rows: FileChangeRow[] = []
  for (const line of lines.slice(start)) {
    if (line.trim() === '…') {
      rows.push({ kind: '…', text: '…' })
      continue
    }
    const m = LINE_RE.exec(line)
    if (m) rows.push({ kind: m[1] as FileChangeRow['kind'], n: Number(m[2]), text: m[3] })
    else if (line.trim()) rows.push({ kind: ' ', text: line })
  }
  return { name, created, rows }
}

/**
 * The file change a successful write_file / edit_file step recorded, or null.
 * Only results that carry verification_context count (it is set only after
 * the file was written), like the TUI's main-thread file diff.
 */
export function fileChangeFromStep(step: ToolActivityStep): FileChange | null {
  const name = (step.toolName || '').toLowerCase()
  if ((name !== 'write_file' && name !== 'edit_file') || step.status === 'error') return null
  const result = step.result && typeof step.result === 'object' ? step.result as Record<string, unknown> : null
  const vc = typeof result?.verification_context === 'string' ? result.verification_context : ''
  if (!vc.trim() || result?.success === false) return null
  const parsed = parseVerificationContext(vc)
  if (parsed.rows.length === 0) return null
  const args = step.args && typeof step.args === 'object' ? step.args as Record<string, unknown> : {}
  const path = [args.path, args.file_path, result?.path].find(v => typeof v === 'string' && v) as string | undefined
  return {
    path: path || parsed.name,
    created: parsed.created || result?.created === true,
    rows: parsed.rows,
    added: parsed.rows.filter(r => r.kind === '+').length,
    removed: parsed.rows.filter(r => r.kind === '-').length,
  }
}
