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
  /** File mode change (e.g. 100644 → 100755), from old/new mode lines. */
  oldMode?: string
  newMode?: string
  hunks: DiffHunk[]
  added: number
  removed: number
  /** The file's patch text as git printed it (shown when nothing else is). */
  raw: string[]
  /** The header could not be parsed into paths: show `raw`. */
  unparsed: boolean
}

export interface ParsedDiff {
  /** Lines before the first file (e.g. `git show` commit header). */
  preamble: string[]
  files: DiffFile[]
}

const HUNK_RE = /^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@ ?(.*)$/

const C_ESCAPES: Record<string, number> = { a: 7, b: 8, t: 9, n: 10, v: 11, f: 12, r: 13, '"': 34, '\\': 92 }

/**
 * Decodes a path git printed in C quotes ("a/caf\303\251 x.txt"): escapes
 * and octal bytes, read as UTF-8. Unquoted paths are returned as they are.
 */
export function unquoteGitPath(p: string): string {
  if (p.length < 2 || !p.startsWith('"') || !p.endsWith('"')) return p
  const body = p.slice(1, -1)
  const bytes: number[] = []
  for (let i = 0; i < body.length; i++) {
    const ch = body[i]
    if (ch !== '\\') {
      // Literal characters by code point (a non-BMP character is two UTF-16 units).
      const cp = body.codePointAt(i)!
      const lit = String.fromCodePoint(cp)
      bytes.push(...new TextEncoder().encode(lit))
      i += lit.length - 1
      continue
    }
    const next = body[i + 1] ?? ''
    if (/[0-7]/.test(next)) {
      const oct = /^[0-7]{1,3}/.exec(body.slice(i + 1))![0]
      bytes.push(parseInt(oct, 8))
      i += oct.length
    } else {
      bytes.push(C_ESCAPES[next] ?? next.charCodeAt(0))
      i++
    }
  }
  return new TextDecoder().decode(new Uint8Array(bytes))
}

function stripPrefix(p: string): string {
  const unquoted = unquoteGitPath(p)
  if (unquoted === '/dev/null') return unquoted
  return unquoted.replace(/^[ab]\//, '')
}

/** A `---`/`+++` header path: up to a tab (git appends one for names with spaces). */
function headerPath(rest: string): string {
  return stripPrefix(rest.startsWith('"') ? rest.slice(0, rest.lastIndexOf('"') + 1) : rest.split('\t')[0])
}

/**
 * The two paths of `diff --git a/X b/Y`. Quoted paths are read token by
 * token; unquoted paths may contain spaces, so the line is split where the
 * two names match (the usual case), else at the last " b/".
 */
function gitHeaderPaths(rest: string): [string, string] | null {
  if (rest.startsWith('"')) {
    const m = /^("(?:[^"\\]|\\.)*") (.+)$/.exec(rest)
    return m ? [stripPrefix(m[1]), stripPrefix(m[2])] : null
  }
  if (rest.endsWith('"')) {
    const i = rest.lastIndexOf(' "')
    return i > 0 ? [stripPrefix(rest.slice(0, i)), stripPrefix(rest.slice(i + 1))] : null
  }
  if (rest.startsWith('a/') && (rest.length - 5) % 2 === 0) {
    const n = (rest.length - 5) / 2
    if (rest.slice(2 + n, 5 + n) === ' b/' && rest.slice(2, 2 + n) === rest.slice(5 + n)) return [rest.slice(2, 2 + n), rest.slice(5 + n)]
  }
  const i = rest.lastIndexOf(' b/')
  return rest.startsWith('a/') && i > 0 ? [rest.slice(2, i), rest.slice(i + 3)] : null
}

function newFile(oldPath = '', newPath = ''): DiffFile {
  return { oldPath, newPath, path: newPath || oldPath, status: 'modified', binary: false, hunks: [], added: 0, removed: 0, raw: [], unparsed: false }
}

function finishFile(f: DiffFile) {
  if (f.oldPath === '/dev/null') f.status = 'added'
  else if (f.newPath === '/dev/null') f.status = 'deleted'
  else if (f.status !== 'renamed' && f.oldPath && f.newPath && f.oldPath !== f.newPath) f.status = 'renamed'
  f.path = f.newPath && f.newPath !== '/dev/null' ? f.newPath : f.oldPath
  if (!f.path) f.unparsed = true
}

/** Whether a file has nothing structured to show (render its raw patch). */
export function diffFileNeedsRaw(f: DiffFile): boolean {
  return f.unparsed || (f.hunks.length === 0 && !f.binary && !f.oldMode && !f.newMode && f.status === 'modified')
}

/**
 * Parses `git diff` / `git show` output into files, hunks and numbered rows.
 * Unknown lines are kept: before the first file in `preamble`, inside a
 * file as `note` rows (e.g. "\ No newline at end of file"); every file also
 * keeps its raw patch text.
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
      const paths = gitHeaderPaths(line.slice('diff --git '.length))
      const f = newFile(paths?.[0] ?? '', paths?.[1] ?? '')
      f.unparsed = !paths
      start(f)
      f.raw.push(line)
      continue
    }
    const cur = file as DiffFile | null
    if (cur) cur.raw.push(line)
    if (cur && !hunk) {
      if (line.startsWith('--- ')) { cur.oldPath = headerPath(line.slice(4)); cur.unparsed = false; continue }
      if (line.startsWith('+++ ')) { cur.newPath = headerPath(line.slice(4)); cur.unparsed = false; continue }
      if (line.startsWith('rename from ')) { cur.oldPath = unquoteGitPath(line.slice(12)); cur.status = 'renamed'; cur.unparsed = false; continue }
      if (line.startsWith('rename to ')) { cur.newPath = unquoteGitPath(line.slice(10)); cur.status = 'renamed'; cur.unparsed = false; continue }
      if (line.startsWith('new file mode ')) { cur.status = 'added'; cur.newMode = line.slice(14); continue }
      if (line.startsWith('deleted file mode ')) { cur.status = 'deleted'; cur.oldMode = line.slice(18); continue }
      if (line.startsWith('old mode ')) { cur.oldMode = line.slice(9); continue }
      if (line.startsWith('new mode ')) { cur.newMode = line.slice(9); continue }
      if (line.startsWith('Binary files ') || line === 'GIT binary patch') { cur.binary = true; continue }
      if (/^(index |similarity index|dissimilarity index|copy from|copy to)/.test(line)) continue
    }
    const h = HUNK_RE.exec(line)
    if (h) {
      if (!file) {
        start(newFile())
        ;(file as unknown as DiffFile).raw.push(line)
      }
      oldNo = Number(h[1])
      newNo = Number(h[2])
      hunk = { header: line, section: h[3] || '', rows: [] }
      ;(file as unknown as DiffFile).hunks.push(hunk)
      continue
    }
    if (!file) {
      // A diff without "diff --git" (plain `diff -u`) starts at "---".
      if (line.startsWith('--- ') && !out.preamble.length) {
        start(newFile(headerPath(line.slice(4))))
        ;(file as unknown as DiffFile).raw.push(line)
        continue
      }
      out.preamble.push(line)
      continue
    }
    const f = file as DiffFile
    if (!hunk) continue // other extended header lines (kept in raw)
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
