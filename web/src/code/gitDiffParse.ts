/** A line of a parsed unified diff. */
export interface DiffRow {
  kind: 'context' | 'add' | 'del' | 'note'
  text: string
  /** Line number in the old file (context, del). */
  oldNo?: number
  /** Line number in the new file (context, add). */
  newNo?: number
}

export interface DiffHunk {
  header: string
  /** The text after the second @@ (often the enclosing function). */
  section: string
  rows: DiffRow[]
}

export interface DiffFile {
  oldPath: string
  newPath: string
  /** Display path: the new path, or the old one for a deletion. */
  path: string
  status: 'modified' | 'added' | 'deleted' | 'renamed'
  binary: boolean
  hunks: DiffHunk[]
  added: number
  removed: number
}

export interface ParsedDiff {
  /** Lines before the first file (e.g. `git show` commit header). */
  preamble: string[]
  files: DiffFile[]
}

const HUNK_RE = /^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@ ?(.*)$/

function stripPrefix(p: string): string {
  if (p === '/dev/null') return p
  return p.replace(/^"|"$/g, '').replace(/^[ab]\//, '')
}

function newFile(oldPath = '', newPath = ''): DiffFile {
  return { oldPath, newPath, path: newPath || oldPath, status: 'modified', binary: false, hunks: [], added: 0, removed: 0 }
}

function finishFile(f: DiffFile) {
  if (f.oldPath === '/dev/null') f.status = 'added'
  else if (f.newPath === '/dev/null') f.status = 'deleted'
  else if (f.status !== 'renamed' && f.oldPath && f.newPath && f.oldPath !== f.newPath) f.status = 'renamed'
  f.path = f.newPath && f.newPath !== '/dev/null' ? f.newPath : f.oldPath
}

/**
 * Parses `git diff` / `git show` output into files, hunks and numbered rows.
 * Unknown lines are kept: before the first file in `preamble`, inside a
 * file as `note` rows (e.g. "\ No newline at end of file").
 */
export function parseUnifiedDiff(diff: string): ParsedDiff {
  const out: ParsedDiff = { preamble: [], files: [] }
  let file: DiffFile | null = null
  let hunk: DiffHunk | null = null
  let oldNo = 0
  let newNo = 0
  const lines = diff.replace(/\n$/, '').split('\n')
  const start = (f: DiffFile) => {
    if (file) finishFile(file)
    file = f
    hunk = null
    out.files.push(f)
  }
  for (const line of lines) {
    if (line.startsWith('diff --git ')) {
      const m = /^diff --git (\S+) (\S+)$/.exec(line)
      start(newFile(m ? stripPrefix(m[1]) : '', m ? stripPrefix(m[2]) : ''))
      continue
    }
    const cur = file as DiffFile | null
    if (cur && !hunk) {
      if (line.startsWith('--- ')) { cur.oldPath = stripPrefix(line.slice(4).split('\t')[0]); continue }
      if (line.startsWith('+++ ')) { cur.newPath = stripPrefix(line.slice(4).split('\t')[0]); continue }
      if (line.startsWith('rename from ')) { cur.oldPath = line.slice(12); cur.status = 'renamed'; continue }
      if (line.startsWith('rename to ')) { cur.newPath = line.slice(10); cur.status = 'renamed'; continue }
      if (line.startsWith('new file mode')) { cur.status = 'added'; continue }
      if (line.startsWith('deleted file mode')) { cur.status = 'deleted'; continue }
      if (line.startsWith('Binary files ') || line === 'GIT binary patch') { cur.binary = true; continue }
      if (/^(index |old mode|new mode|similarity index|dissimilarity index|copy from|copy to)/.test(line)) continue
    }
    const h = HUNK_RE.exec(line)
    if (h) {
      if (!file) start(newFile())
      oldNo = Number(h[1])
      newNo = Number(h[2])
      hunk = { header: line, section: h[3] || '', rows: [] }
      ;(file as unknown as DiffFile).hunks.push(hunk)
      continue
    }
    if (!file) {
      // A diff without "diff --git" (plain `diff -u`) starts at "---".
      if (line.startsWith('--- ') && !out.preamble.length) {
        start(newFile(stripPrefix(line.slice(4).split('\t')[0])))
        continue
      }
      out.preamble.push(line)
      continue
    }
    const f = file as DiffFile
    if (!hunk) continue // other extended header lines
    const hk = hunk as DiffHunk
    if (line.startsWith('+')) {
      hk.rows.push({ kind: 'add', text: line.slice(1), newNo: newNo++ })
      f.added++
    } else if (line.startsWith('-')) {
      hk.rows.push({ kind: 'del', text: line.slice(1), oldNo: oldNo++ })
      f.removed++
    } else if (line.startsWith(' ') || line === '') {
      hk.rows.push({ kind: 'context', text: line.slice(1), oldNo: oldNo++, newNo: newNo++ })
    } else {
      hk.rows.push({ kind: 'note', text: line })
    }
  }
  if (file) finishFile(file)
  return out
}
