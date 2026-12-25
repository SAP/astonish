import { forwardRef, useRef, useState } from 'react'
import { FileArchive, FileText, Loader2, Paperclip, Pause, Play, Send, Square, X } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'
import type { BotPendingFile } from './useBotAttachments'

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
  /** Files waiting to be sent (pasted, dropped or picked). */
  files?: BotPendingFile[]
  onAddFiles?: (files: File[]) => void
  onRemoveFile?: (id: string) => void
  /** "Uploading 1 of 2: data.zip" while the files are uploaded. */
  uploadProgress?: string | null
  uploadError?: string | null
}

function formatSize(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(0)} KB`
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
}

const isZip = (f: File) => /\.zip$/i.test(f.name) || f.type === 'application/zip' || f.type === 'application/x-zip-compressed'

/** The Employee composer (Enter sends, Shift+Enter newline) or the agent-tab notice. */
const BotComposer = forwardRef<HTMLTextAreaElement, BotComposerProps>(function BotComposer(
  { botName, value, onChange, onSend, onStop, streaming, readOnly, paused, resuming, onResume, disabled, files = [], onAddFiles, onRemoveFile, uploadProgress, uploadError }, ref,
) {
  const pickerRef = useRef<HTMLInputElement>(null)
  const [dragOver, setDragOver] = useState(false)
  const uploading = !!uploadProgress
  const canAttach = !!onAddFiles && !disabled && !uploading
  const canSend = !disabled && !uploading && (!!value.trim() || files.length > 0)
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
        <div
          className={cn('rounded-2xl border border-border bg-card p-2 focus-within:ring-2 focus-within:ring-ring', dragOver && 'border-primary ring-2 ring-primary/40')}
          data-testid="bot-composer"
          onDragOver={e => { if (!canAttach || !e.dataTransfer?.types?.includes('Files')) return; e.preventDefault(); setDragOver(true) }}
          onDragLeave={() => setDragOver(false)}
          onDrop={e => {
            setDragOver(false)
            if (!canAttach) return
            const dropped = Array.from(e.dataTransfer?.files ?? [])
            if (dropped.length === 0) return
            e.preventDefault()
            onAddFiles?.(dropped)
          }}
        >
          {files.length > 0 && (
            <ul className="mb-2 flex flex-wrap gap-1.5 px-1" aria-label="Attached files">
              {files.map(({ id, file }) => {
                const Icon = isZip(file) ? FileArchive : FileText
                return (
                  <li key={id} className="flex max-w-[16rem] items-center gap-1.5 rounded-lg border border-border bg-muted px-2 py-1 text-xs text-foreground">
                    <Icon className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
                    <span className="truncate" title={file.name}>{file.name}</span>
                    <span className="shrink-0 text-muted-foreground">{formatSize(file.size)}</span>
                    {onRemoveFile && !uploading && (
                      <button type="button" className="shrink-0 rounded text-muted-foreground hover:text-foreground" aria-label={`Remove ${file.name}`} onClick={() => onRemoveFile(id)}>
                        <X className="size-3" aria-hidden />
                      </button>
                    )}
                  </li>
                )
              })}
            </ul>
          )}
          {(uploadProgress || uploadError) && (
            <p className={cn('mb-2 flex items-center gap-1.5 px-2 text-xs', uploadError ? 'text-destructive' : 'text-muted-foreground')} role={uploadError ? 'alert' : 'status'} data-testid="bot-upload-status">
              {uploadProgress && <Loader2 className="size-3 animate-spin" aria-hidden />}
              {uploadError || uploadProgress}
            </p>
          )}
          <div className="flex items-end gap-2">
          {onAddFiles && (
            <>
              <input
                ref={pickerRef}
                type="file"
                multiple
                hidden
                data-testid="bot-file-input"
                onChange={e => {
                  const picked = Array.from(e.target.files ?? [])
                  if (picked.length > 0) onAddFiles(picked)
                  e.target.value = ''
                }}
              />
              <Button size="sm" variant="ghost" className="shrink-0" aria-label="Attach files" title="Attach files (zip files are extracted in the Bot's computer)" onClick={() => pickerRef.current?.click()} disabled={!canAttach}>
                <Paperclip className="size-3.5" aria-hidden />
              </Button>
            </>
          )}
          <textarea
            ref={ref}
            value={value}
            onChange={e => onChange(e.target.value)}
            onKeyDown={e => {
              if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
                e.preventDefault()
                if (canSend) onSend()
              }
            }}
            onPaste={e => {
              if (!canAttach) return
              const pasted: File[] = []
              for (const item of Array.from(e.clipboardData?.items ?? [])) {
                if (item.kind !== 'file') continue
                const file = item.getAsFile()
                if (file) pasted.push(file)
              }
              if (pasted.length === 0) return
              e.preventDefault()
              onAddFiles?.(pasted)
            }}
            placeholder={files.length > 0 ? `Add a message for ${botName} or press Enter to send the files…` : `Message ${botName}…`}
            aria-label={`Message ${botName}`}
            rows={2}
            disabled={disabled}
            className="max-h-48 min-h-10 flex-1 resize-none bg-transparent px-2 py-1.5 text-sm text-foreground outline-none placeholder:text-muted-foreground"
          />
          {streaming ? (
            <Button size="sm" variant="outline" onClick={onStop} aria-label="Stop"><Square className="size-3.5" aria-hidden /> Stop</Button>
          ) : (
            <Button size="sm" onClick={onSend} disabled={!canSend} aria-label="Send">
              {uploading ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Send className="size-3.5" aria-hidden />} Send
            </Button>
          )}
          </div>
        </div>
      )}
    </div>
  )
})

export default BotComposer
