import type { CodeLine } from './codeHighlight'

/** One highlighted line (lezer `tok-*` spans; colors in `.code-hl`). */
export function CodeSpans({ line }: { line: CodeLine }) {
  if (line.length === 0) return <>{' '}</>
  return <>{line.map((s, i) => (s.cls ? <span key={i} className={s.cls}>{s.text}</span> : s.text))}</>
}
