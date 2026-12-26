import { useState } from 'react'
import ReactMarkdown from 'react-markdown'
import remarkGfm from 'remark-gfm'
import { ChevronDown, ChevronRight } from 'lucide-react'

import { markdownComponents } from '@/components/chat/markdownComponents'

export interface RoleBriefProps {
  roleId: string
  description?: string
  instructions?: string
  /** Start expanded (the role's own tab). */
  defaultOpen?: boolean
}

/**
 * What a team agent is for and how it works, as the Employee wrote it. Tools
 * and model are the Employee's choice and are not shown.
 */
export default function RoleBrief({ roleId, description, instructions, defaultOpen = false }: RoleBriefProps) {
  const [open, setOpen] = useState(defaultOpen)
  const text = instructions?.trim()
  return (
    <div className="space-y-1" data-testid={`role-brief-${roleId}`}>
      {description && <p className="text-muted-foreground">{description}</p>}
      {text && (
        <>
          <button
            type="button"
            className="flex items-center gap-1 text-[11px] text-muted-foreground hover:text-foreground"
            aria-expanded={open}
            onClick={() => setOpen(o => !o)}
          >
            {open ? <ChevronDown className="size-3" aria-hidden /> : <ChevronRight className="size-3" aria-hidden />}
            How it works
          </button>
          {open && (
            <div className="markdown-body min-w-0 rounded-md border border-border bg-muted/30 p-2 text-xs text-foreground" data-testid={`role-brief-text-${roleId}`}>
              <ReactMarkdown remarkPlugins={[remarkGfm]} components={markdownComponents}>{text}</ReactMarkdown>
            </div>
          )}
        </>
      )}
    </div>
  )
}
