import { useEffect, useMemo, useState } from 'react'
import { ChevronDown, ChevronRight, FileDiff } from 'lucide-react'

import { cn } from '@/lib/utils'
import { CodeSpans } from './CodeSpans'
import { HIGHLIGHT_MAX_CHARS, highlightLines, plainLines, type CodeLine } from './codeHighlight'
import { diffFileNeedsRaw, parseUnifiedDiff, type DiffFile, type DiffHunk } from './gitDiffParse'

export interface GitDiffViewProps {
  diff: string
  /** Shown when the diff is empty. */
  empty?: string
}

const STATUS_LABEL: Record<DiffFile['status'], string> = { modified: 'modified', added: 'added', deleted: 'deleted', renamed: 'renamed' }

/**
 * Highlighted spans for a hunk's rows. The old side (context + removed rows)
 * and the new side (context + added rows) are highlighted separately and per
 * hunk, so a removed comment opener never makes new code look commented out
 * and no parser state crosses the lines omitted between hunks.
 */
async function highlightHunk(hunk: DiffHunk, oldPath: string, newPath: string): Promise<CodeLine[]> {
  const oldIdx: number[] = []
  const newIdx: number[] = []
  hunk.rows.forEach((r, i) => {
    if (r.kind !== 'add' && r.kind !== 'note') oldIdx.push(i)
    if (r.kind !== 'del' && r.kind !== 'note') newIdx.push(i)
  })
  const [oldLines, newLines] = await Promise.all([
    highlightLines(oldIdx.map(i => hunk.rows[i].text).join('\n'), oldPath),
    highlightLines(newIdx.map(i => hunk.rows[i].text).join('\n'), newPath),
  ])
  const out: CodeLine[] = hunk.rows.map(r => plainLines(r.text)[0] ?? [])
  oldIdx.forEach((rowIdx, k) => { if (hunk.rows[rowIdx].kind === 'del') out[rowIdx] = oldLines[k] ?? out[rowIdx] })
  newIdx.forEach((rowIdx, k) => { out[rowIdx] = newLines[k] ?? out[rowIdx] })
  return out
}

/** The path whose language highlights a side ('' when that side does not exist). */
function sidePath(p: string, fallback: string): string {
  return p && p !== '/dev/null' ? p : fallback
}

/**
 * Per-hunk highlighted lines (plain text until the language loads). The old
 * side uses the old path's language and the new side the new path's (a
 * rename can change the extension). Large diffs stay plain: the whole file's
 * changed text is bounded, not each hunk.
 */
function useHunkHighlights(file: DiffFile): CodeLine[][] {
  const plain = useMemo(() => file.hunks.map(h => h.rows.map(r => plainLines(r.text)[0] ?? [])), [file])
  const [lines, setLines] = useState<CodeLine[][]>(plain)
  useEffect(() => {
    let live = true
    setLines(plain)
    const total = file.hunks.reduce((n, h) => n + h.rows.reduce((m, r) => m + r.text.length + 1, 0), 0)
    if (total > HIGHLIGHT_MAX_CHARS) return () => { live = false }
    const oldPath = sidePath(file.oldPath, file.path)
    const newPath = sidePath(file.newPath, file.path)
    void Promise.all(file.hunks.map(h => highlightHunk(h, oldPath, newPath))).then(l => { if (live) setLines(l) })
    return () => { live = false }
  }, [file, plain])
  return lines
}

/** Rows of one file: numbered old/new gutters, +/− marker, highlighted code. */
function FileRows({ file }: { file: DiffFile }) {
  const rows = useMemo(() => file.hunks.flatMap((h, hi) => [{ hunk: h }, ...h.rows.map((r, ri) => ({ row: r, hi, ri }))]), [file])
  const hunkLines = useHunkHighlights(file)
  return (
    <table className="code-hl w-full border-collapse font-mono text-[11px] leading-relaxed">
      <tbody>
        {rows.map((r, i) => {
          if ('hunk' in r && r.hunk) {
            return (
              <tr key={i} className="bg-primary/5 text-muted-foreground" data-diff="hunk">
                <td colSpan={4} className="px-3 py-0.5 whitespace-pre">{r.hunk.header}</td>
              </tr>
            )
          }
          const { row, hi, ri } = r as { row: DiffHunk['rows'][number]; hi: number; ri: number }
          const tone = row.kind === 'add' ? 'bg-[color:var(--success)]/10' : row.kind === 'del' ? 'bg-destructive/10' : ''
          const gutter = row.kind === 'add' ? 'bg-[color:var(--success)]/15' : row.kind === 'del' ? 'bg-destructive/15' : ''
          return (
            <tr key={i} className={tone} data-diff={row.kind}>
              <td className={cn('w-px select-none px-2 text-right text-muted-foreground/70 tabular-nums', gutter)} aria-hidden>{row.oldNo ?? ''}</td>
              <td className={cn('w-px select-none px-2 text-right text-muted-foreground/70 tabular-nums', gutter)} aria-hidden>{row.newNo ?? ''}</td>
              <td className={cn('w-px select-none pl-1 pr-1', row.kind === 'add' ? 'text-[color:var(--success)]' : row.kind === 'del' ? 'text-destructive' : 'text-muted-foreground')}>
                {row.kind === 'add' ? '+' : row.kind === 'del' ? '-' : ' '}
              </td>
              <td className={cn('pr-4 whitespace-pre', row.kind === 'note' && 'italic text-muted-foreground')}>
                {row.kind === 'note' ? row.text : <CodeSpans line={hunkLines[hi]?.[ri] ?? []} />}
              </td>
            </tr>
          )
        })}
      </tbody>
    </table>
  )
}

/** One file of the diff with a collapsible header (path, status, +/− counts). */
function FileBlock({ file }: { file: DiffFile }) {
  const [open, setOpen] = useState(true)
  const Chevron = open ? ChevronDown : ChevronRight
  return (
    <section className="overflow-hidden rounded-md border border-[color:var(--border-soft)]" data-testid="git-diff-file" aria-label={file.path || 'Changed file'}>
      <button type="button" onClick={() => setOpen(o => !o)} aria-expanded={open}
        className="sticky top-0 z-[1] flex w-full items-center gap-2 border-b border-[color:var(--border-soft)] bg-[color:var(--header-background)] px-2 py-1.5 text-left">
        <Chevron className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
        <FileDiff className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
        <span className="min-w-0 flex-1 truncate font-mono text-[11px] text-foreground" title={file.path}>
          {file.status === 'renamed' ? `${file.oldPath} → ${file.newPath}` : file.path || 'Changed file'}
        </span>
        {file.status !== 'modified' && <span className="rounded bg-muted px-1.5 text-[10px] text-muted-foreground">{STATUS_LABEL[file.status]}</span>}
        {file.oldMode && file.newMode && file.oldMode !== file.newMode && (
          <span className="rounded bg-muted px-1.5 font-mono text-[10px] text-muted-foreground" data-testid="git-diff-mode">mode {file.oldMode} → {file.newMode}</span>
        )}
        <span className="shrink-0 font-mono text-[10px] tabular-nums">
          <span className="text-[color:var(--success)]">+{file.added}</span> <span className="text-destructive">−{file.removed}</span>
        </span>
      </button>
      {open && (
        diffFileNeedsRaw(file)
          ? <pre className="overflow-x-auto px-3 py-2 font-mono text-[11px] whitespace-pre text-muted-foreground" data-testid="git-diff-raw">{file.raw.join('\n')}</pre>
          : file.binary
            ? <p className="px-3 py-3 text-xs text-muted-foreground">Binary file changed</p>
            : file.hunks.length === 0
              ? <p className="px-3 py-3 text-xs text-muted-foreground">{file.oldMode && file.newMode ? 'File mode changed; no content changes' : 'No content changes'}</p>
              : <div className="overflow-x-auto"><FileRows file={file} /></div>
      )}
    </section>
  )
}

/** Unified diff rendered per file like a code review: numbered, colored, highlighted. */
export default function GitDiffView({ diff, empty = 'No differences' }: GitDiffViewProps) {
  const parsed = useMemo(() => parseUnifiedDiff(diff), [diff])
  if (!diff.trim()) {
    return <p className="px-3 py-6 text-center text-xs text-muted-foreground">{empty}</p>
  }
  if (parsed.files.length === 0) {
    // Not a diff (an error message): show it as is.
    return <pre className="p-3 font-mono text-[11px] whitespace-pre-wrap text-muted-foreground" data-testid="git-diff">{diff}</pre>
  }
  return (
    <div className="space-y-3 p-2" data-testid="git-diff">
      {parsed.preamble.some(l => l.trim()) && (
        <pre className="rounded-md bg-muted/40 px-3 py-2 font-mono text-[11px] whitespace-pre-wrap text-muted-foreground" data-testid="git-diff-preamble">
          {parsed.preamble.join('\n').trim()}
        </pre>
      )}
      {parsed.files.map((f, i) => <FileBlock key={`${f.path || 'file'}-${i}`} file={f} />)}
    </div>
  )
}
