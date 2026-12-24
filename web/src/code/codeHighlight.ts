import { LanguageDescription } from '@codemirror/language'
import { languages } from '@codemirror/language-data'
import { classHighlighter, highlightCode } from '@lezer/highlight'

/** One highlighted run of text; `cls` is a space-separated list of `tok-*` classes ('' = plain). */
export interface CodeSpan {
  text: string
  cls: string
}
export type CodeLine = CodeSpan[]

/** Above this size highlighting is skipped (the plain text still renders). */
export const HIGHLIGHT_MAX_CHARS = 300_000

/** The CodeMirror language for a file name (by extension or exact name), or null. */
export function languageFor(path: string): LanguageDescription | null {
  const name = path.split('/').pop() || path
  return LanguageDescription.matchFilename(languages, name)
}

/** Plain (unhighlighted) lines of text. */
export function plainLines(text: string): CodeLine[] {
  return text.split('\n').map(line => (line ? [{ text: line, cls: '' }] : []))
}

/**
 * Highlights text as the language of `path` into lines of spans, using the
 * lezer `classHighlighter` (`tok-keyword`, `tok-string`, …). Resolves to
 * the plain lines when the language is unknown, fails to load, or the text
 * is too large.
 */
export async function highlightLines(text: string, path: string): Promise<CodeLine[]> {
  const desc = languageFor(path)
  if (!desc || text.length > HIGHLIGHT_MAX_CHARS) return plainLines(text)
  try {
    const support = desc.support ?? await desc.load()
    const tree = support.language.parser.parse(text)
    const lines: CodeLine[] = [[]]
    highlightCode(text, tree, classHighlighter,
      (chunk, cls) => { lines[lines.length - 1].push({ text: chunk, cls }) },
      () => { lines.push([]) })
    return lines
  } catch {
    return plainLines(text)
  }
}
