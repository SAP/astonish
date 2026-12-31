import { useRef } from 'react'
import type { ClipboardEvent, FormEvent, KeyboardEvent, ReactNode, Ref } from 'react'
import { Brain, FileText, Paperclip, Send, Square, X } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { Textarea } from '@/components/ui/textarea'
import { cn } from '@/lib/utils'
import { ACCEPTED_EXTENSIONS, type ChatAttachments } from './useChatAttachments'

export interface SlashCommandOption {
  cmd: string
  desc: string
}

export interface ChatComposerProps {
  value: string
  onChange: (value: string, el: HTMLTextAreaElement) => void
  /** Enter (without Shift) or the send button; the caller decides what to send. */
  onSubmit: () => void
  /** Extra key handling (e.g. the slash popup's arrows); runs before Enter. */
  onKeyDown?: (e: KeyboardEvent<HTMLTextAreaElement>) => void
  attachments: ChatAttachments
  placeholder: string
  /** A turn is running: shows Stop and blocks sending. */
  streaming?: boolean
  onStop?: () => void
  /** Sending is allowed while streaming (fleet). */
  allowSendWhileStreaming?: boolean
  /** The whole composer is off (e.g. an expired sign-in); the text is kept. */
  disabled?: boolean
  /** Shows the session-memories button. */
  onOpenMemories?: () => void
  /** Slash popup above the composer. */
  slashCommands?: SlashCommandOption[]
  slashIndex?: number
  onSlashSelect?: (cmd: string) => void
  textareaRef?: Ref<HTMLTextAreaElement>
  /** Rendered just above the input pill (notices, errors). */
  above?: ReactNode
  /** Accessible name of the text area. */
  ariaLabel?: string
  autoFocus?: boolean
}

/**
 * The chat input of Studio chat (and the desktop app's platform chats): the
 * rounded pill with attach, the text area and send/stop, the attachment
 * strip, drag and drop and pasted files, and the optional slash popup.
 */
export default function ChatComposer({
  value, onChange, onSubmit, onKeyDown, attachments, placeholder, streaming = false, onStop,
  allowSendWhileStreaming = false, disabled = false, onOpenMemories, slashCommands = [], slashIndex = 0,
  onSlashSelect, textareaRef, above, ariaLabel, autoFocus,
}: ChatComposerProps) {
  const fileInputRef = useRef<HTMLInputElement | null>(null)
  const { attachments: files, isDragOver, addFiles, remove, clear, dragProps } = attachments
  const canSend = !disabled && !(streaming && !allowSendWhileStreaming) && (value.trim() !== '' || files.length > 0)

  const submit = (e: FormEvent) => {
    e.preventDefault()
    if (disabled) return
    onSubmit()
  }
  const onPaste = (e: ClipboardEvent<HTMLTextAreaElement>) => {
    const items = e.clipboardData?.items
    if (!items) return
    const pasted: File[] = []
    for (let i = 0; i < items.length; i++) {
      const item = items[i]
      if (item.kind === 'file') {
        const file = item.getAsFile()
        if (file) pasted.push(file)
      }
    }
    if (pasted.length > 0) {
      e.preventDefault()
      addFiles(pasted)
    }
  }

  return (
    <div className="relative bg-transparent px-4 pt-2 pb-4 sm:px-6" {...dragProps}>
      {isDragOver && (
        <div className="absolute inset-0 z-50 flex items-center justify-center rounded-lg border-2 border-dashed border-primary bg-primary/10">
          <div className="text-sm font-medium text-primary">Drop files here</div>
        </div>
      )}

      {slashCommands.length > 0 && (
        <div className="absolute bottom-full right-4 left-4 z-50 mx-auto mb-1 max-w-3xl overflow-hidden rounded-xl border border-border bg-popover p-1 shadow-[var(--shadow-elevated)]">
          {slashCommands.map(({ cmd, desc }, i) => (
            <button
              key={cmd}
              type="button"
              onClick={() => onSlashSelect?.(cmd)}
              className={cn(
                'flex w-full items-center gap-3 rounded-lg px-3 py-2 text-left transition-colors',
                i === slashIndex ? 'bg-[color:var(--item-active)]' : 'hover:bg-[color:var(--item-hover)]',
              )}
            >
              <code className="font-mono text-sm text-foreground">{cmd}</code>
              <span className="text-xs text-muted-foreground">{desc}</span>
            </button>
          ))}
        </div>
      )}

      {above && <div className="mx-auto w-full max-w-3xl">{above}</div>}

      {files.length > 0 && (
        <div className="mx-auto flex w-full max-w-3xl items-center gap-2 overflow-x-auto pb-2">
          {files.map(att => (
            <div key={att.id} className="relative flex shrink-0 items-center gap-2 rounded-lg border border-border bg-secondary px-2 py-1.5 text-xs">
              {att.preview ? (
                <img src={att.preview} alt={att.name} className="size-8 rounded object-cover" />
              ) : (
                <FileText size={16} className="text-muted-foreground" />
              )}
              <span className="max-w-[120px] truncate text-secondary-foreground">{att.name}</span>
              <button
                type="button"
                onClick={() => remove(att.id)}
                className="rounded p-0.5 text-muted-foreground transition-colors hover:bg-destructive/20 hover:text-destructive"
                title="Remove"
              >
                <X size={12} />
              </button>
            </div>
          ))}
          {files.length > 1 && (
            <button
              type="button"
              onClick={clear}
              className="shrink-0 rounded px-2 py-1 text-xs text-muted-foreground transition-colors hover:bg-destructive/20 hover:text-destructive"
            >
              Clear all
            </button>
          )}
        </div>
      )}

      <input
        ref={fileInputRef}
        type="file"
        multiple
        accept={ACCEPTED_EXTENSIONS}
        onChange={e => {
          if (e.target.files && e.target.files.length > 0) {
            addFiles(e.target.files)
            e.target.value = '' // so the same file can be picked again
          }
        }}
        className="hidden"
      />

      <form
        onSubmit={submit}
        className="mx-auto flex w-full max-w-3xl items-end gap-2 rounded-[24px] border-0 bg-[color:var(--input-bg)] p-2 pl-3 shadow-[var(--input-shadow)]"
      >
        {streaming && onStop && (
          <Button type="button" variant="destructive" onClick={onStop} className="size-8 shrink-0 rounded-full p-0" title="Stop">
            <Square size={14} />
          </Button>
        )}
        {onOpenMemories && (
          <Button
            type="button"
            variant="ghost"
            className="size-8 shrink-0 rounded-full p-0"
            title="View session memories — click to review and edit"
            onClick={onOpenMemories}
          >
            <Brain size={16} className="text-foreground" />
          </Button>
        )}
        <Button
          type="button"
          variant="ghost"
          onClick={() => fileInputRef.current?.click()}
          disabled={disabled || (streaming && !allowSendWhileStreaming)}
          className="size-8 shrink-0 rounded-full p-0"
          title="Attach files (images, PDFs, text files)"
        >
          <Paperclip size={16} className={files.length > 0 ? 'text-foreground' : 'text-muted-foreground'} />
        </Button>
        <Textarea
          data-testid="chat-input"
          aria-label={ariaLabel}
          autoFocus={autoFocus}
          ref={textareaRef}
          value={value}
          disabled={disabled}
          onChange={e => onChange(e.target.value, e.target)}
          onKeyDown={e => {
            onKeyDown?.(e)
            if (e.defaultPrevented) return
            if (e.key === 'Enter' && !e.shiftKey) {
              e.preventDefault()
              if (!disabled) onSubmit()
            }
          }}
          onPaste={onPaste}
          // A running turn blocks submission, not drafting or focus.
          placeholder={placeholder}
          rows={1}
          className="min-h-8 max-h-[200px] flex-1 resize-none overflow-y-auto border-0 bg-transparent px-1 py-1.5 text-[length:var(--text-chat)] shadow-none focus-visible:border-0 focus-visible:ring-0 dark:bg-transparent dark:shadow-none"
        />
        <Button
          data-testid="send-button"
          type="submit"
          disabled={!canSend}
          className="send-gradient size-8 shrink-0 rounded-full p-0 hover:opacity-85 disabled:opacity-30"
          aria-label="Send message"
        >
          <Send size={15} />
        </Button>
      </form>
    </div>
  )
}
