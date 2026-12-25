import { forwardRef } from 'react'
import { Loader2, Pause, Play, Send, Square } from 'lucide-react'

import { Button } from '@/components/ui/button'

export const BOT_AGENT_READ_ONLY = 'Talk to the Employee to give this agent instructions'

export interface BotComposerProps {
  botName: string
  value: string
  onChange: (value: string) => void
  onSend: () => void
  onStop: () => void
  streaming: boolean
  /** An agent tab is selected: the composer is a read-only notice. */
  readOnly: boolean
  paused: boolean
  resuming: boolean
  onResume: () => void
  disabled?: boolean
}

/** The Employee composer (Enter sends, Shift+Enter newline) or the agent-tab notice. */
const BotComposer = forwardRef<HTMLTextAreaElement, BotComposerProps>(function BotComposer(
  { botName, value, onChange, onSend, onStop, streaming, readOnly, paused, resuming, onResume, disabled }, ref,
) {
  return (
    <div className="mx-auto w-full max-w-3xl space-y-2 px-6 pb-5">
      {paused && (
        <div className="flex items-center gap-2 rounded-lg bg-muted px-3 py-2 text-xs text-muted-foreground" role="status" data-testid="bot-paused">
          <Pause className="size-3.5" aria-hidden />
          <span className="flex-1">Paused</span>
          <Button size="sm" variant="outline" className="h-7" onClick={onResume} disabled={resuming}>
            {resuming ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Play className="size-3.5" aria-hidden />} Resume
          </Button>
        </div>
      )}
      {readOnly ? (
        <p className="rounded-xl border border-dashed border-border px-4 py-3 text-center text-xs text-muted-foreground" data-testid="bot-agent-read-only">{BOT_AGENT_READ_ONLY}</p>
      ) : (
        <div className="flex items-end gap-2 rounded-2xl border border-border bg-card p-2 focus-within:ring-2 focus-within:ring-ring">
          <textarea
            ref={ref}
            value={value}
            onChange={e => onChange(e.target.value)}
            onKeyDown={e => {
              if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
                e.preventDefault()
                onSend()
              }
            }}
            placeholder={`Message ${botName}…`}
            aria-label={`Message ${botName}`}
            rows={2}
            disabled={disabled}
            className="max-h-48 min-h-10 flex-1 resize-none bg-transparent px-2 py-1.5 text-sm text-foreground outline-none placeholder:text-muted-foreground"
          />
          {streaming ? (
            <Button size="sm" variant="outline" onClick={onStop} aria-label="Stop"><Square className="size-3.5" aria-hidden /> Stop</Button>
          ) : (
            <Button size="sm" onClick={onSend} disabled={disabled || !value.trim()} aria-label="Send"><Send className="size-3.5" aria-hidden /> Send</Button>
          )}
        </div>
      )}
    </div>
  )
})

export default BotComposer
