import { useState } from 'react'
import ReactMarkdown from 'react-markdown'
import remarkGfm from 'remark-gfm'

import { markdownComponents } from '@/components/chat/markdownComponents'
import { cn } from '@/lib/utils'

export interface MarkdownViewProps {
  content: string
  /** Prefix of the test ids: `<prefix>-markdown` and `<prefix>-raw`. */
  testIdPrefix?: string
  /** Smaller text and padding, for panel sections (the plan). */
  compact?: boolean
}

/**
 * Markdown with a Preview / Source toggle, starting in Preview. Source shows
 * the text as written, so it can be selected and copied. Used by the Files
 * tab for .md files and by the Plan tab for the plan's sections.
 */
export default function MarkdownView({ content, testIdPrefix = 'file', compact = false }: MarkdownViewProps) {
  const [source, setSource] = useState(false)
  return (
    <div className="flex min-h-0 flex-col">
      {/* Compact (plan sections): a small inline toggle, no rule under it. */}
      <div className={cn('flex justify-end gap-1', compact ? 'px-0' : 'border-b border-border px-3 py-1')} role="group" aria-label="View">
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
        ? (
          <pre className={cn('whitespace-pre-wrap break-words font-mono leading-relaxed text-foreground', compact ? 'py-2 text-[10.5px]' : 'p-3 text-[11px]')} data-testid={`${testIdPrefix}-raw`}>
            {content}
          </pre>
        )
        : (
          <div className={cn('markdown-body markdown-body--document', compact ? 'py-2 text-xs' : 'p-4 text-sm')} data-testid={`${testIdPrefix}-markdown`}>
            <ReactMarkdown remarkPlugins={[remarkGfm]} components={markdownComponents}>{content}</ReactMarkdown>
          </div>
        )}
    </div>
  )
}
