import { lazy, Suspense } from 'react'

import { codeLanguage, fileContentKind } from './fileContentKind'
import MarkdownView from './MarkdownView'

const CodeFileView = lazy(() => import('./CodeFileView'))

export interface FileContentViewProps {
  path: string
  content: string
}

function RawText({ content }: { content: string }) {
  return <pre className="whitespace-pre-wrap break-words p-3 font-mono text-[11px] leading-relaxed text-foreground" data-testid="file-raw">{content}</pre>
}

/**
 * Shows a workspace file: Markdown rendered (with a Source toggle), code
 * syntax-highlighted and read-only, anything else as plain text.
 */
export default function FileContentView({ path, content }: FileContentViewProps) {
  const kind = fileContentKind(path)

  if (kind === 'markdown') return <MarkdownView content={content} />
  if (kind === 'code') {
    return (
      <Suspense fallback={<RawText content={content} />}>
        <CodeFileView content={content} language={codeLanguage(path)} />
      </Suspense>
    )
  }
  return <RawText content={content} />
}
