import { useCallback, useEffect, useLayoutEffect, useRef, useState, type ClipboardEvent, type KeyboardEvent, type ReactNode } from 'react'
import { ArrowUp, Cloud, FolderGit2, Layers, ListChecks, MessageSquare, Square, Workflow, X, type LucideIcon } from 'lucide-react'

import type { AttachmentPayload } from '@/api/studioChat'
import { listCodeProcessPacks, type CodeProcessPacks, type CodeProcessTrack, type CodeProcessTrackInfo, type CodeProject } from '@/api/code'
import { Switch } from '@/components/ui/switch'
import { cn } from '@/lib/utils'
import { imagesFromClipboard, MAX_PASTED_IMAGES } from './pastedImages'
import { CodeMode, availableCodeModes, codeModeInfo, nextCodeMode, type CodeModeId } from './codeModes'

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
  /** Hero only: offer the Factory mode. */
  allowFactory?: boolean
  /** Factory: selected track ('' = Auto). */
  track?: CodeProcessTrack | ''
  onTrackChange?: (track: CodeProcessTrack | '') => void
  /** Factory (hero): selected process ('' = the target's default); the picker shows when onPackChange is set. */
  pack?: string
  onPackChange?: (packId: string) => void
  /** Replaces the mode control (e.g. a "Factory run" pill during a run). */
  modeSlot?: ReactNode
  /** Overrides the mode placeholder. */
  placeholder?: string
  /** Tooltip of the Auto-approve switch (where the tools run). */
  autoApproveHint?: string
  /** Extra toolbar controls before the spacer (the desktop app's model chip). */
  toolbarSlot?: ReactNode
  /**
   * Pasted images (the desktop app). When onImagesChange is set, pasting an
   * image adds it here and the composer shows removable thumbnails; a message
   * may then be only images. Code Cloud passes neither.
   */
  images?: AttachmentPayload[]
  onImagesChange?: (images: AttachmentPayload[]) => void
}

/** The processes offered for a target (the project's, or all for a standalone session). */
function useProcessPacks(projectId = ''): CodeProcessPacks | null {
  const [packs, setPacks] = useState<CodeProcessPacks | null>(null)
  useEffect(() => {
    let cancelled = false
    setPacks(null)
    listCodeProcessPacks(projectId || undefined)
      .then(v => { if (!cancelled) setPacks(v) })
      .catch(() => { /* default process, Auto track */ })
    return () => { cancelled = true }
  }, [projectId])
  return packs
}

/** Tracks of the chosen process pack, else the default one ([] while loading or unavailable). */
function tracksOf(packs: CodeProcessPacks | null, packId = ''): CodeProcessTrackInfo[] {
  if (!packs) return []
  const pack = packs.packs.find(p => p.id === (packId || packs.defaultPackId)) ?? packs.packs[0]
  return pack?.tracks ?? []
}

function trackLabel(id: string): string {
  return id ? id.charAt(0).toUpperCase() + id.slice(1).replace(/[-_]/g, ' ') : 'Auto'
}

const SELECT_CLASS = 'h-7 rounded-md border border-[color:var(--border-soft)] bg-background px-1.5 text-xs text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring/50 disabled:opacity-50'

/** Track picker: Auto plus the tracks the process pack declares. */
export function TrackSelect({ value, onChange, disabled, packId, projectId }: { value: CodeProcessTrack | ''; onChange: (t: CodeProcessTrack | '') => void; disabled?: boolean; packId?: string; projectId?: string }) {
  const tracks = tracksOf(useProcessPacks(projectId), packId)
  return (
    <label className="inline-flex items-center gap-1.5 text-xs text-muted-foreground">
      Track
      <select aria-label="Track" value={value} disabled={disabled} onChange={e => onChange(e.target.value)} className={SELECT_CLASS}>
        <option value="">Auto</option>
        {tracks.map(t => <option key={t.id} value={t.id} title={t.description}>{trackLabel(t.id)}</option>)}
      </select>
    </label>
  )
}

/** Process picker: the target's default plus the other processes it offers. */
export function ProcessSelect({ projectId, value, onChange, disabled }: { projectId?: string; value: string; onChange: (id: string) => void; disabled?: boolean }) {
  const packs = useProcessPacks(projectId)
  const offered = packs?.packs ?? []
  const def = offered.find(p => p.id === packs?.defaultPackId)
  // A choice the target no longer offers falls back to its default.
  const current = offered.some(p => p.id === value) ? value : ''
  return (
    <label className="inline-flex items-center gap-1.5 text-xs text-muted-foreground">
      Process
      <select aria-label="Process" value={current} disabled={disabled || !packs} onChange={e => onChange(e.target.value)} className={SELECT_CLASS}>
        <option value="">{def ? `Default (${def.name})` : 'Default'}</option>
        {offered.filter(p => p.id !== def?.id).map(p => <option key={p.id} value={p.id} title={p.description}>{p.name}</option>)}
      </select>
    </label>
  )
}

const MODE_ICONS: Record<CodeModeId, LucideIcon> = {
  [CodeMode.Normal]: MessageSquare,
  [CodeMode.Plan]: ListChecks,
  [CodeMode.Factory]: Workflow,
}

const MIN_ROWS = 1
const MAX_ROWS = 8
const LINE_HEIGHT_PX = 22

export function ModeSegmentedControl({ mode, onModeChange, disabled, allowFactory }: { mode: CodeModeId; onModeChange: (m: CodeModeId) => void; disabled?: boolean; allowFactory?: boolean }) {
  return (
    <div role="radiogroup" aria-label="Mode" className="inline-flex items-center rounded-lg bg-muted p-0.5">
      {availableCodeModes(!!allowFactory).map(m => {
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
  allowFactory, track = '', onTrackChange, pack = '', onPackChange, modeSlot, placeholder: placeholderOverride,
  autoApproveHint = 'Tools run inside the isolated container', toolbarSlot,
  images = [], onImagesChange,
}: CodeComposerProps) {
  const factory = allowFactory && mode === CodeMode.Factory
  const textareaRef = useRef<HTMLTextAreaElement>(null)
  const [pasteNote, setPasteNote] = useState<string | null>(null)
  const imageCount = useRef(0)
  const canSend = !disabled && !busy && (value.trim().length > 0 || images.length > 0)

  const onPaste = (e: ClipboardEvent<HTMLTextAreaElement>) => {
    if (!onImagesChange) return
    const hasImage = Array.from(e.clipboardData?.items ?? []).some(i => i.kind === 'file' && i.type.startsWith('image/'))
    if (!hasImage) return
    e.preventDefault()
    const current = images
    void imagesFromClipboard(e.clipboardData, imageCount.current, MAX_PASTED_IMAGES - current.length).then(res => {
      imageCount.current += res.images.length
      if (res.images.length) onImagesChange([...current, ...res.images])
      setPasteNote(res.rejected[0] ?? null)
    }, err => setPasteNote(err instanceof Error ? err.message : String(err)))
  }

  // Grow with the text. A composer measured while hidden (display: none, e.g.
  // the desktop app's inactive section at startup) reads scrollHeight 0 and
  // would be clamped to one row, clipping the placeholder; skip it then and
  // measure again once it has a size.
  const fit = useCallback(() => {
    const el = textareaRef.current
    if (!el || el.clientWidth === 0) return
    el.style.height = 'auto'
    const max = MAX_ROWS * LINE_HEIGHT_PX
    const min = MIN_ROWS * LINE_HEIGHT_PX
    el.style.height = `${Math.min(max, Math.max(min, el.scrollHeight))}px`
    el.style.overflowY = el.scrollHeight > max ? 'auto' : 'hidden'
  }, [])
  useLayoutEffect(() => { fit() }, [value, fit])
  useEffect(() => {
    const el = textareaRef.current
    if (!el || typeof ResizeObserver === 'undefined') return
    let width = el.clientWidth
    const obs = new ResizeObserver(() => {
      if (el.clientWidth !== width) { width = el.clientWidth; fit() }
    })
    obs.observe(el)
    return () => obs.disconnect()
  }, [fit])

  useEffect(() => {
    if (autoFocus && !disabled) textareaRef.current?.focus()
  }, [autoFocus, disabled])

  const submit = useCallback(() => {
    if (canSend) onSubmit()
  }, [canSend, onSubmit])

  const onKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === 'Tab' && e.shiftKey) {
      e.preventDefault()
      if (modeSlot) return
      onModeChange(nextCodeMode(mode, { allowFactory }))
      return
    }
    if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
      e.preventDefault()
      submit()
    }
  }

  const placeholder = disabled && disabledReason ? disabledReason : placeholderOverride ?? codeModeInfo(mode).placeholder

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
          onPaste={onPaste}
          style={{ lineHeight: `${LINE_HEIGHT_PX}px` }}
          className={cn(
            'block w-full resize-none bg-transparent px-4 text-sm text-foreground outline-none placeholder:text-muted-foreground disabled:cursor-not-allowed',
            variant === 'hero' ? 'pt-4 pb-2 min-h-[56px]' : 'pt-3 pb-1',
          )}
        />
        {(images.length > 0 || pasteNote) && (
          <div className="flex flex-wrap items-center gap-2 px-3 pt-1" aria-label="Pasted images">
            {images.map((img, i) => (
              <div key={`${img.filename}-${i}`} className="group relative size-14 overflow-hidden rounded-lg border border-border bg-muted">
                <img src={`data:${img.mimeType};base64,${img.data}`} alt={img.filename} className="size-full object-cover" />
                <button type="button" aria-label={`Remove ${img.filename}`} title="Remove"
                  onClick={() => onImagesChange?.(images.filter((_, j) => j !== i))}
                  className="absolute right-0.5 top-0.5 inline-flex size-4 items-center justify-center rounded-full bg-foreground/80 text-background opacity-90 hover:opacity-100">
                  <X className="size-3" aria-hidden />
                </button>
              </div>
            ))}
            {pasteNote && <span role="alert" className="text-[11px] text-destructive">{pasteNote}</span>}
          </div>
        )}
        {/* Two rows. First the turn's mode and its options (auto-approve, or
            the Factory pickers); then the model, the key hints and Send/Stop.
            The model label (provider · model) can be long: it takes the
            second row's free width and truncates, so nothing wraps. */}
        <div className="flex flex-wrap items-center gap-x-3 gap-y-2 px-3 pt-1" data-testid="composer-settings">
          {modeSlot ?? <ModeSegmentedControl mode={mode} onModeChange={onModeChange} disabled={disabled} allowFactory={allowFactory} />}
          {factory ? (
            <>
              {onPackChange && <ProcessSelect projectId={projectId} value={pack} onChange={onPackChange} disabled={disabled || busy} />}
              <TrackSelect value={track} onChange={t => onTrackChange?.(t)} disabled={disabled || busy} packId={pack} projectId={projectId} />
              <span className="text-[11px] text-muted-foreground">The Orchestrator runs the team</span>
            </>
          ) : !modeSlot && (
            <label
              className="inline-flex cursor-pointer items-center gap-2 text-xs text-muted-foreground select-none"
              title={autoApproveHint}
            >
              <Switch
                checked={autoApprove}
                onCheckedChange={v => onAutoApproveChange(v === true)}
                disabled={disabled}
                aria-label="Auto-approve"
              />
              Auto-approve
            </label>
          )}
        </div>
        <div className="flex items-center gap-3 px-3 pb-3 pt-2" data-testid="composer-actions">
          {toolbarSlot && <div className="flex min-w-0 items-center" data-testid="composer-model">{toolbarSlot}</div>}
          <div className="flex-1" />
          <span className="hidden shrink-0 text-[11px] text-muted-foreground lg:inline" aria-hidden>
            ⏎ send · ⇧⏎ newline · ⇧⇥ mode
          </span>
          {busy && onStop ? (
            <button
              type="button"
              onClick={onStop}
              aria-label="Stop"
              title="Stop"
              className="inline-flex size-9 shrink-0 items-center justify-center rounded-full bg-foreground text-background shadow-sm transition hover:opacity-90"
            >
              <Square className="size-3.5 fill-current" aria-hidden />
            </button>
          ) : (
            <button
              type="button"
              onClick={submit}
              disabled={!canSend}
              aria-label={factory ? 'Start' : 'Send'}
              title={factory ? 'Start' : 'Send'}
              className={cn(
                'inline-flex h-9 shrink-0 items-center justify-center rounded-full bg-primary text-primary-foreground shadow-sm transition hover:bg-primary/90 disabled:cursor-not-allowed disabled:opacity-40',
                factory ? 'gap-1.5 px-3.5 text-xs font-medium' : 'size-9',
              )}
            >
              {factory ? <><Workflow className="size-3.5" aria-hidden /> Start</> : <ArrowUp className="size-4" aria-hidden />}
            </button>
          )}
        </div>
      </div>
    </div>
  )
}
