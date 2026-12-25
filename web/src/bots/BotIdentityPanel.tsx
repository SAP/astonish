import { useCallback, useEffect, useState } from 'react'
import ReactMarkdown from 'react-markdown'
import remarkGfm from 'remark-gfm'
import { Loader2, Pencil } from 'lucide-react'

import { readBotFile } from '@/api/bots'
import { Button } from '@/components/ui/button'
import { markdownComponents } from '@/components/chat/markdownComponents'

const BOT_IDENTITY_FILES = ['IDENTITY.md', 'MEMORY.md'] as const

export interface BotIdentityPanelProps {
  botId: string
  visible: boolean
  refreshSignal?: number
  /** Prefills the Employee composer. */
  onEditInChat: (text: string) => void
}

type FileState = { loading: boolean; content: string | null }

/** Read-only IDENTITY.md and MEMORY.md, each with "Edit in chat". */
export default function BotIdentityPanel({ botId, visible, refreshSignal = 0, onEditInChat }: BotIdentityPanelProps) {
  const [files, setFiles] = useState<Record<string, FileState>>({})
  const load = useCallback(async () => {
    setFiles(prev => Object.fromEntries(BOT_IDENTITY_FILES.map(f => [f, { loading: true, content: prev[f]?.content ?? null }])))
    const results = await Promise.all(BOT_IDENTITY_FILES.map(async f => {
      try { return [f, { loading: false, content: await readBotFile(botId, f) }] as const } catch { return [f, { loading: false, content: null }] as const }
    }))
    setFiles(Object.fromEntries(results))
  }, [botId])
  useEffect(() => { if (visible) void load() }, [visible, load, refreshSignal])

  return (
    <div className="h-full space-y-3 overflow-y-auto p-3" data-testid="bot-identity">
      {BOT_IDENTITY_FILES.map(f => {
        const st = files[f]
        return (
          <section key={f} className="rounded-lg border border-border" aria-label={f}>
            <header className="flex items-center gap-2 border-b border-border px-3 py-1.5">
              <h3 className="flex-1 font-mono text-[11px] text-muted-foreground">{f}</h3>
              <Button size="sm" variant="ghost" className="h-6 px-2 text-[11px]" onClick={() => onEditInChat(`Please update your ${f}: `)}>
                <Pencil className="size-3" aria-hidden /> Edit in chat
              </Button>
            </header>
            <div className="px-3 py-2">
              {st?.loading && st.content === null ? (
                <Loader2 className="size-4 animate-spin text-primary" aria-label={`Loading ${f}`} />
              ) : st?.content?.trim() ? (
                <div className="markdown-body min-w-0 text-sm text-foreground">
                  <ReactMarkdown remarkPlugins={[remarkGfm]} components={markdownComponents}>{st.content}</ReactMarkdown>
                </div>
              ) : (
                <p className="text-xs text-muted-foreground">Not written yet</p>
              )}
            </div>
          </section>
        )
      })}
    </div>
  )
}
