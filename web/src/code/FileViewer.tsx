import { useState } from 'react'
import ReactMarkdown from 'react-markdown'
import remarkGfm from 'remark-gfm'
import { Code2, Eye } from 'lucide-react'

import { markdownComponents } from '@/components/chat/markdownComponents'
import { cn } from '@/lib/utils'
import CodeView from './CodeView'

export interface FileViewerProps {
  path: string
  content: string
  /** The server sent only the start of the file. */
  truncated?: boolean
}

type Mode = 'preview' | 'source'

export function isMarkdownPath(path: string): boolean {
  return /\.(md|markdown|mdx)$/i.test(path)
}

/** NUL bytes (or many replacement characters) mean a binary file. */
export function looksBinary(text: string): boolean {
  if (text.includes('\u0000')) return true
  const sample = text.slice(0, 4096)
  let bad = 0
  for (const ch of sample) if (ch === '\uFFFD') bad++
  return sample.length > 0 && bad / sample.length > 0.1
}

/**
 * A workspace file: markdown as a rendered document with Preview / Source,
 * source code highlighted with line numbers, other text plain (numbered),
 * binary files as a notice.
 */
export default function FileViewer({ path, content, truncated }: FileViewerProps) {
  const markdown = isMarkdownPath(path)
  const [mode, setMode] = useState<Mode>('preview')
  const binary = looksBinary(content)

  return (
    <div className="flex h-full min-h-0 flex-col" data-testid="file-viewer">
      {(markdown || truncated) && (
        <div className="flex items-center gap-2 border-b border-border px-3 py-1.5">
          {markdown && (
            <div role="tablist" aria-label="View" className="inline-flex rounded-md border border-[color:var(--border-soft)] p-0.5">
              {([['preview', 'Preview', Eye], ['source', 'Source', Code2]] as const).map(([id, label, Icon]) => (
                <button key={id} type="button" role="tab" aria-selected={mode === id} onClick={() => setMode(id)}
                  className={cn('inline-flex items-center gap-1 rounded px-2 py-0.5 text-[11px] font-medium transition',
                    mode === id ? 'bg-muted text-foreground' : 'text-muted-foreground hover:text-foreground')}>
                  <Icon className="size-3" aria-hidden /> {label}
                </button>
              ))}
            </div>
          )}
          <span className="flex-1" />
          {truncated && <span className="text-[10px] text-muted-foreground" data-testid="file-truncated">Showing the first 256 KB</span>}
        </div>
      )}
      <div className="min-h-0 flex-1 overflow-auto">
        {binary ? (
          <p className="px-3 py-10 text-center text-xs text-muted-foreground">Binary file — no preview.</p>
        ) : markdown && mode === 'preview' ? (
          <div className="markdown-body markdown-body--document px-5 py-4 text-sm text-foreground" data-testid="file-markdown">
            <ReactMarkdown remarkPlugins={[remarkGfm]} components={markdownComponents}>{content}</ReactMarkdown>
          </div>
        ) : content === '' ? (
          <p className="px-3 py-10 text-center text-xs text-muted-foreground">Empty file</p>
        ) : (
          <CodeView text={content} path={path} />
        )}
      </div>
    </div>
  )
}
