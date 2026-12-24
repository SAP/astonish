import { useEffect, useState } from 'react'

import { cn } from '@/lib/utils'
import { highlightLines, plainLines, type CodeLine } from './codeHighlight'

export interface CodeViewProps {
  text: string
  /** File path: picks the language (by extension or name). */
  path: string
  /** Show line numbers (default true). */
  lineNumbers?: boolean
  className?: string
}

/** Highlights asynchronously (languages load on demand); plain text first. */
export function useHighlightedLines(text: string, path: string): CodeLine[] {
  const [lines, setLines] = useState<CodeLine[]>(() => plainLines(text))
  useEffect(() => {
    let cancelled = false
    setLines(plainLines(text))
    void highlightLines(text, path).then(l => { if (!cancelled) setLines(l) })
    return () => { cancelled = true }
  }, [text, path])
  return lines
}

export function CodeSpans({ line }: { line: CodeLine }) {
  if (line.length === 0) return <>{' '}</>
  return <>{line.map((s, i) => (s.cls ? <span key={i} className={s.cls}>{s.text}</span> : s.text))}</>
}

/** Read-only source view with syntax highlighting and line numbers. */
export default function CodeView({ text, path, lineNumbers = true, className }: CodeViewProps) {
  const lines = useHighlightedLines(text.replace(/\n$/, ''), path)
  const width = String(lines.length).length
  return (
    <pre className={cn('code-hl min-w-max py-2 font-mono text-[11px] leading-relaxed text-foreground', className)} data-testid="code-view">
      {lines.map((line, i) => (
        <div key={i} className="flex">
          {lineNumbers && (
            <span className="sticky left-0 shrink-0 select-none bg-[color:var(--header-background)] pr-3 pl-3 text-right text-muted-foreground/70" style={{ minWidth: `${width + 2.5}ch` }} aria-hidden>
              {i + 1}
            </span>
          )}
          <span className={cn('whitespace-pre pr-4', !lineNumbers && 'pl-3')}><CodeSpans line={line} /></span>
        </div>
      ))}
    </pre>
  )
}
