import { useCallback, useEffect, useLayoutEffect, useRef, type KeyboardEvent } from 'react'
import { ArrowUp, Cloud, FolderGit2, Layers, ListChecks, MessageSquare, Square, type LucideIcon } from 'lucide-react'

import type { CodeProject } from '@/api/code'
import { Switch } from '@/components/ui/switch'
import { cn } from '@/lib/utils'
import { CODE_MODES, CodeMode, codeModeInfo, nextCodeMode, type CodeModeId } from './codeModes'

export type CodeComposerVariant = 'hero' | 'docked'

export interface CodeComposerProps {
  value: string
  onChange: (value: string) => void
  onSubmit: () => void
  mode: CodeModeId
  onModeChange: (mode: CodeModeId) => void
  autoApprove: boolean
  onAutoApproveChange: (value: boolean) => void
  disabled?: boolean
  disabledReason?: string
  busy?: boolean
  onStop?: () => void
  variant: CodeComposerVariant
  autoFocus?: boolean
  /** Hero only: projects offered by the target picker (only those with a published env are listed). */
  projects?: CodeProject[]
  /** Hero only: selected project id ('' = no project, from scratch). */
  projectId?: string
  onProjectChange?: (projectId: string) => void
}

const MODE_ICONS: Record<CodeModeId, LucideIcon> = {
  [CodeMode.Normal]: MessageSquare,
  [CodeMode.Plan]: ListChecks,
}

const MIN_ROWS = 1
const MAX_ROWS = 8
const LINE_HEIGHT_PX = 22

export function ModeSegmentedControl({ mode, onModeChange, disabled }: { mode: CodeModeId; onModeChange: (m: CodeModeId) => void; disabled?: boolean }) {
  return (
    <div role="radiogroup" aria-label="Mode" className="inline-flex items-center rounded-lg bg-muted p-0.5">
      {CODE_MODES.map(m => {
        const Icon = MODE_ICONS[m.id]
        const active = m.id === mode
        return (
          <button
            key={m.id}
            type="button"
            role="radio"
            aria-checked={active}
            title={m.description}
            disabled={disabled}
            onClick={() => onModeChange(m.id)}
            className={cn(
              'inline-flex h-7 items-center gap-1.5 rounded-md px-2.5 text-xs font-medium transition-all outline-none focus-visible:ring-2 focus-visible:ring-ring/50 disabled:pointer-events-none disabled:opacity-50',
              active
                ? 'bg-background text-foreground shadow-sm'
                : 'text-muted-foreground hover:text-foreground',
            )}
          >
            <Icon className={cn('size-3.5', active && 'text-primary')} aria-hidden />
            {m.label}
          </button>
        )
      })}
    </div>
  )
}

/** Target picker: start from scratch or boot from a project's current env. */
export function ProjectTargetPicker({ projects, value, onChange, disabled }: { projects: CodeProject[]; value: string; onChange: (id: string) => void; disabled?: boolean }) {
  const ready = projects.filter(p => p.currentEnv > 0)
  return (
    <label
      className={cn(
        'relative inline-flex items-center gap-1.5 rounded-full border border-[color:var(--border-soft)] bg-background/60 px-2.5 py-1 text-[11px] font-medium text-foreground focus-within:ring-2 focus-within:ring-ring/50',
        disabled && 'opacity-70',
      )}
      title={ready.length === 0 ? 'Publish a session to GitHub to create a project' : 'Start from scratch or from a project environment'}
    >
      <FolderGit2 className="size-3 text-muted-foreground" aria-hidden />
      <select
        aria-label="Project"
        value={value}
        disabled={disabled}
        onChange={e => onChange(e.target.value)}
        className="cursor-pointer appearance-none bg-transparent pr-1 outline-none disabled:cursor-not-allowed"
      >
        <option value="">No project (from scratch)</option>
        {ready.map(p => (
          <option key={p.id} value={p.id}>{`${p.name} · Env v${p.currentEnv}`}</option>
        ))}
      </select>
    </label>
  )
}

function ContextPill({ icon: Icon, children, disabled, title }: { icon: LucideIcon; children: string; disabled?: boolean; title?: string }) {
  return (
    <span
      title={title}
      aria-disabled={disabled || undefined}
      className={cn(
        'inline-flex items-center gap-1.5 rounded-full border border-[color:var(--border-soft)] bg-background/60 px-2.5 py-1 text-[11px] font-medium',
        disabled ? 'cursor-not-allowed text-muted-foreground opacity-70' : 'text-foreground',
      )}
    >
      <Icon className="size-3 text-muted-foreground" aria-hidden />
      {children}
    </span>
  )
}

function selectedEnvLabel(projects: CodeProject[], projectId: string): string {
  const project = projectId ? projects.find(p => p.id === projectId) : undefined
  return project ? `Env v${project.currentEnv} container` : '@base container'
}

export default function CodeComposer({
  value, onChange, onSubmit, mode, onModeChange, autoApprove, onAutoApproveChange,
  disabled, disabledReason, busy, onStop, variant, autoFocus,
  projects = [], projectId = '', onProjectChange,
}: CodeComposerProps) {
  const textareaRef = useRef<HTMLTextAreaElement>(null)
  const canSend = !disabled && !busy && value.trim().length > 0

  useLayoutEffect(() => {
    const el = textareaRef.current
    if (!el) return
    el.style.height = 'auto'
    const max = MAX_ROWS * LINE_HEIGHT_PX
    const min = MIN_ROWS * LINE_HEIGHT_PX
    el.style.height = `${Math.min(max, Math.max(min, el.scrollHeight))}px`
    el.style.overflowY = el.scrollHeight > max ? 'auto' : 'hidden'
  }, [value])

  useEffect(() => {
    if (autoFocus && !disabled) textareaRef.current?.focus()
  }, [autoFocus, disabled])

  const submit = useCallback(() => {
    if (canSend) onSubmit()
  }, [canSend, onSubmit])

  const onKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === 'Tab' && e.shiftKey) {
      e.preventDefault()
      onModeChange(nextCodeMode(mode))
      return
    }
    if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
      e.preventDefault()
      submit()
    }
  }

  const placeholder = disabled && disabledReason ? disabledReason : codeModeInfo(mode).placeholder

  return (
    <div className="w-full">
      {variant === 'hero' && (
        <div className="mb-2 flex flex-wrap items-center gap-2 px-1" aria-label="Session context">
          <ContextPill icon={Cloud}>Cloud sandbox</ContextPill>
          <ProjectTargetPicker projects={projects} value={projectId} onChange={id => onProjectChange?.(id)} disabled={disabled || busy} />
          <ContextPill icon={Layers}>{selectedEnvLabel(projects, projectId)}</ContextPill>
        </div>
      )}
      <div
        className={cn(
          'rounded-2xl border border-border bg-card shadow-sm transition-[border-color,box-shadow] focus-within:border-primary/60 focus-within:ring-2 focus-within:ring-primary/15',
          variant === 'hero' && 'shadow-[var(--shadow-soft)]',
          disabled && 'opacity-80',
        )}
      >
        <textarea
          ref={textareaRef}
          rows={MIN_ROWS}
          value={value}
          disabled={disabled}
          aria-label="Message Astonish"
          placeholder={placeholder}
          onChange={e => onChange(e.target.value)}
          onKeyDown={onKeyDown}
          style={{ lineHeight: `${LINE_HEIGHT_PX}px` }}
          className={cn(
            'block w-full resize-none bg-transparent px-4 text-sm text-foreground outline-none placeholder:text-muted-foreground disabled:cursor-not-allowed',
            variant === 'hero' ? 'pt-4 pb-2 min-h-[56px]' : 'pt-3 pb-1',
          )}
        />
        <div className="flex flex-wrap items-center gap-x-3 gap-y-2 px-3 pb-3 pt-1">
          <ModeSegmentedControl mode={mode} onModeChange={onModeChange} disabled={disabled} />
          <label
            className="inline-flex cursor-pointer items-center gap-2 text-xs text-muted-foreground select-none"
            title="Tools run inside the isolated container"
          >
            <Switch
              checked={autoApprove}
              onCheckedChange={v => onAutoApproveChange(v === true)}
              disabled={disabled}
              aria-label="Auto-approve"
            />
            Auto-approve
          </label>
          <div className="flex-1" />
          <span className="hidden text-[11px] text-muted-foreground md:inline" aria-hidden>
            ⏎ send · ⇧⏎ newline · ⇧⇥ mode
          </span>
          {busy && onStop ? (
            <button
              type="button"
              onClick={onStop}
              aria-label="Stop"
              title="Stop"
              className="inline-flex size-9 items-center justify-center rounded-full bg-foreground text-background shadow-sm transition hover:opacity-90"
            >
              <Square className="size-3.5 fill-current" aria-hidden />
            </button>
          ) : (
            <button
              type="button"
              onClick={submit}
              disabled={!canSend}
              aria-label="Send"
              title="Send"
              className="inline-flex size-9 items-center justify-center rounded-full bg-primary text-primary-foreground shadow-sm transition hover:bg-primary/90 disabled:cursor-not-allowed disabled:opacity-40"
            >
              <ArrowUp className="size-4" aria-hidden />
            </button>
          )}
        </div>
      </div>
    </div>
  )
}
