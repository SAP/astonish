import { lazy, Suspense, useState } from 'react'
import ReactMarkdown from 'react-markdown'
import remarkGfm from 'remark-gfm'

import { markdownComponents } from '@/components/chat/markdownComponents'
import { cn } from '@/lib/utils'
import { codeLanguage, fileContentKind } from './fileContentKind'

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
  const [source, setSource] = useState(false)

  if (kind === 'markdown') {
    return (
      <div className="flex min-h-0 flex-col">
        <div className="flex justify-end gap-1 border-b border-border px-3 py-1" role="group" aria-label="View">
          {(['Preview', 'Source'] as const).map(label => {
            const active = (label === 'Source') === source
            return (
              <button key={label} type="button" aria-pressed={active} onClick={() => setSource(label === 'Source')}
                className={cn('rounded-md px-2 py-0.5 text-[11px] transition', active ? 'bg-muted text-foreground' : 'text-muted-foreground hover:text-foreground')}>
                {label}
              </button>
            )
          })}
        </div>
        {source
          ? <RawText content={content} />
          : (
            <div className="markdown-body markdown-body--document p-4 text-sm" data-testid="file-markdown">
              <ReactMarkdown remarkPlugins={[remarkGfm]} components={markdownComponents}>{content}</ReactMarkdown>
            </div>
          )}
      </div>
    )
  }
  if (kind === 'code') {
    return (
      <Suspense fallback={<RawText content={content} />}>
        <CodeFileView content={content} language={codeLanguage(path)} />
      </Suspense>
    )
  }
  return <RawText content={content} />
}
