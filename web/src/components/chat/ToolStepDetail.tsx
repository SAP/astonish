import { useEffect, useState } from 'react'
import { Check, Copy, Loader } from 'lucide-react'

import { cn } from '@/lib/utils'
import type { ToolView } from './toolPresentation'

const PANEL = 'max-h-60 overflow-auto rounded-md border border-[color:var(--border-soft)] bg-[color:var(--bg-primary,var(--background))] px-3 py-2 font-mono text-xs leading-relaxed'
const LABEL = 'mb-1 text-[10px] uppercase tracking-wide text-[color:var(--text-muted)]'

/** Copies text to the clipboard; shows a check for a moment. */
export function CopyButton({ text, label = 'Copy' }: { text: string; label?: string }) {
  const [done, setDone] = useState(false)
  useEffect(() => {
    if (!done) return
    const t = window.setTimeout(() => setDone(false), 1200)
    return () => window.clearTimeout(t)
  }, [done])
  return (
    <button
      type="button"
      aria-label={label}
      title={label}
      onClick={() => {
        void navigator.clipboard?.writeText(text).then(() => setDone(true), () => { /* clipboard unavailable */ })
      }}
      className="inline-flex size-6 shrink-0 items-center justify-center rounded text-[color:var(--text-muted)] transition hover:bg-black/5 hover:text-foreground dark:hover:bg-white/10"
    >
      {done ? <Check className="size-3.5" aria-hidden /> : <Copy className="size-3.5" aria-hidden />}
    </button>
  )
}

/** A shell command as a terminal line: $ prompt, the command, a copy button. */
export function CommandBlock({ command, cwd }: { command: string; cwd?: string }) {
  return (
    <div className={cn(PANEL, 'flex items-start gap-2')} aria-label="Command">
      <span className="select-none text-[color:var(--text-muted)]" aria-hidden>$</span>
      <pre className="min-w-0 flex-1 whitespace-pre-wrap break-words text-foreground">{command}</pre>
      <CopyButton text={command} label="Copy command" />
      {cwd && <span className="sr-only">in {cwd}</span>}
    </div>
  )
}

/** The expanded view of one tool step. */
export default function ToolStepDetail({ view, waiting }: { view: ToolView; waiting: boolean }) {
  const wait = waiting && (
    <div className="flex items-center gap-1.5 py-1 text-xs text-[color:var(--text-muted)]">
      <Loader size={12} className="animate-spin" /> Waiting for result…
    </div>
  )
  switch (view.kind) {
    case 'command':
      return (
        <div className="space-y-2" data-testid="tool-step-command">
          {view.cwd && <div className="truncate font-mono text-[11px] text-[color:var(--text-muted)]" title={view.cwd}>{view.cwd}</div>}
          <CommandBlock command={view.command} />
          {view.output !== undefined && (
            <div>
              <div className={cn(LABEL, 'flex items-center justify-between')}>
                <span>Output</span>
                {view.exitCode !== undefined && view.exitCode !== 0 && (
                  <span className="normal-case tracking-normal text-[color:var(--danger)]">exit code {view.exitCode}</span>
                )}
              </div>
              <pre className={cn(PANEL, 'whitespace-pre-wrap break-words text-[color:var(--text-secondary)]')} aria-label="Output">
                {view.output || '(no output)'}
              </pre>
            </div>
          )}
          {wait}
        </div>
      )
    case 'file':
      return (
        <div className="space-y-1" data-testid="tool-step-file">
          <div className="flex items-center gap-2 text-[11px] text-[color:var(--text-muted)]">
            <span className="min-w-0 truncate font-mono text-foreground" title={view.path}>{view.path}</span>
            {view.range && <span className="shrink-0">{view.range}</span>}
          </div>
          {view.content !== undefined && (
            <pre className={cn(PANEL, 'whitespace-pre-wrap break-words text-[color:var(--text-secondary)]')} aria-label="File content">{view.content}</pre>
          )}
          {wait}
        </div>
      )
    case 'search':
      return (
        <div className="space-y-1" data-testid="tool-step-search">
          <div className="text-[11px] text-[color:var(--text-muted)]">
            {view.total ?? view.matches.length} match{(view.total ?? view.matches.length) === 1 ? '' : 'es'}
            {view.where && <> in <span className="font-mono">{view.where}</span></>}
          </div>
          {view.matches.length > 0 && (
            <ul className={cn(PANEL, 'space-y-0.5')} aria-label="Matches">
              {view.matches.slice(0, 200).map((m, i) => (
                <li key={i} className="flex min-w-0 gap-2">
                  <span className="shrink-0 text-[color:var(--text-muted)]">{m.file}{m.line !== undefined ? `:${m.line}` : ''}</span>
                  <span className="min-w-0 truncate text-[color:var(--text-secondary)]">{m.text.trim()}</span>
                </li>
              ))}
            </ul>
          )}
          {wait}
        </div>
      )
    default:
      return (
        <div className="space-y-2">
          {view.fields.length > 0 && (
            <div>
              <div className={LABEL}>Arguments</div>
              <dl className={cn(PANEL, 'space-y-1 font-sans')}>
                {view.fields.map(f => (
                  <div key={f.key} className={cn('min-w-0', f.multiline ? 'space-y-0.5' : 'flex gap-2')}>
                    <dt className="shrink-0 text-[color:var(--text-muted)]">{f.key}</dt>
                    <dd className="min-w-0"><pre className="whitespace-pre-wrap break-words font-mono text-[color:var(--text-secondary)]">{f.value}</pre></dd>
                  </div>
                ))}
              </dl>
            </div>
          )}
          {view.result !== undefined && (
            <div>
              <div className={LABEL}>Result</div>
              <pre className={cn(PANEL, 'whitespace-pre-wrap break-words text-[color:var(--text-secondary)]')}>{view.result}</pre>
            </div>
          )}
          {wait}
        </div>
      )
  }
}
