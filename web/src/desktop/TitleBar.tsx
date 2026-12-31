import { AlertTriangle, Bot, Cloud } from 'lucide-react'

import { cn } from '@/lib/utils'
import { sectionShortcut, type AppSectionId, type AppSectionInfo } from './appSections'
import type { ConfigSummary } from './localEngine'
import { isTauri } from './localEngine'
import AccountMenu from './AccountMenu'
import { PlatformState, type PlatformInfo } from './localPlatform'

export const TITLE_BAR_HEIGHT = 38

export interface TitleBarProps {
  /** null while the configuration loads (nothing shown in the middle). */
  config?: ConfigSummary | null
  configError?: string | null
  /** Opens Settings at Models & providers. */
  onOpenModels?: () => void
  /** Opens the guided setup (no model configured). */
  onSetup?: () => void
  /** The platform connection; null while unknown (nothing shown on the right). */
  platform?: PlatformInfo | null
  /** Opens the Connect dialog. */
  onConnect?: () => void
  /** Signs out of the platform; the account menu shows only when set. */
  onSignOut?: () => Promise<void>
  /** Opens the Connect dialog pre-filled (expired session); falls back to onConnect. */
  onReconnect?: () => void
  /** The window's sections (Code, plus platform ones while signed in); the
   *  tabs show in the middle when there is more than one. */
  sections?: AppSectionInfo[]
  section?: AppSectionId
  onSectionChange?: (section: AppSectionId) => void
  /** A section with work running while another one shows (a dot on its tab). */
  busySection?: AppSectionId | null
}

export const PILL = 'inline-flex h-6 max-w-full items-center gap-1.5 rounded-md px-2 text-xs transition outline-none focus-visible:ring-2 focus-visible:ring-ring/50'

/**
 * The window's title bar (the macOS window uses an overlay title bar): the
 * traffic lights on the left, the section tabs (Code, Chat, …) in the
 * middle, and the default model and Connect / the account on the right.
 * Empty space drags the window; a double-click zooms it.
 */
export default function TitleBar({
  config, configError, onOpenModels, onSetup, platform = null, onConnect, onSignOut, onReconnect,
  sections = [], section, onSectionChange, busySection = null,
}: TitleBarProps) {
  const tauri = isTauri()
  let model = null
  if (configError) {
    model = (
      <button type="button" className={cn(PILL, 'text-destructive hover:bg-[color:var(--item-hover)]')} title={configError} onClick={onOpenModels}>
        <AlertTriangle className="size-3.5 shrink-0" aria-hidden />
        <span className="truncate">The Astonish configuration could not be read</span>
      </button>
    )
  } else if (config && !config.configured) {
    model = (
      <button type="button" className={cn(PILL, 'text-muted-foreground hover:bg-[color:var(--item-hover)] hover:text-foreground')} onClick={onSetup ?? onOpenModels}>
        <span className="size-1.5 shrink-0 rounded-full bg-[color:var(--warning)]" aria-hidden />
        <span className="truncate">No model configured</span>
        <span className="font-medium text-primary">Set up</span>
      </button>
    )
  } else if (config) {
    model = (
      <button type="button" aria-label={`Model: ${config.defaultProvider} · ${config.defaultModel || 'default'}`}
        title="Default model — change it in Settings › Models & providers"
        className={cn(PILL, 'text-muted-foreground hover:bg-[color:var(--item-hover)] hover:text-foreground')} onClick={onOpenModels}>
        <Bot className="size-3.5 shrink-0" aria-hidden />
        <span className="truncate font-medium text-foreground">{config.defaultProvider} · {config.defaultModel || 'default'}</span>
      </button>
    )
  }
  return (
    <header
      data-tauri-drag-region
      data-testid="title-bar"
      style={{ height: TITLE_BAR_HEIGHT }}
      className={cn(
        'relative flex shrink-0 select-none items-center border-b border-[color:var(--border-soft)] bg-[color:var(--header-background)] pr-2',
        tauri ? 'pl-20' : 'pl-3',
      )}
    >
      {sections.length > 1 && (
        <div data-tauri-drag-region className="pointer-events-none absolute inset-y-0 left-1/2 flex -translate-x-1/2 items-center justify-center">
          <nav aria-label="Sections" className="pointer-events-auto flex items-center gap-0.5">
            {sections.map((s, i) => {
              const active = s.id === section
              const Icon = s.icon
              return (
                <button
                  key={s.id}
                  type="button"
                  aria-current={active ? 'page' : undefined}
                  title={`${s.label} (${sectionShortcut(i)})`}
                  onClick={() => onSectionChange?.(s.id)}
                  className={cn(PILL, 'relative h-7 px-2.5 text-[13px]',
                    active ? 'bg-[color:var(--item-active)] font-medium text-foreground' : 'text-muted-foreground hover:bg-[color:var(--item-hover)] hover:text-foreground')}
                >
                  <Icon className="size-3.5 shrink-0" aria-hidden />
                  {s.label}
                  {busySection === s.id && !active && (
                    <>
                      <span className="absolute right-1 top-1 size-1.5 rounded-full bg-primary" aria-hidden />
                      <span className="sr-only">, working</span>
                    </>
                  )}
                </button>
              )
            })}
          </nav>
        </div>
      )}
      <div data-tauri-drag-region className={cn('ml-auto flex min-w-0 items-center gap-1', sections.length > 1 && 'max-w-[30%]')}>
        {model && <div className="flex min-w-0">{model}</div>}
        {platform && platform.state === PlatformState.Disconnected && (
          <button type="button" title="Sign in to an Astonish platform" aria-label="Connect to a platform" onClick={onConnect}
            className={cn(PILL, 'border border-[color:var(--border-soft)] text-foreground hover:bg-[color:var(--item-hover)]')}>
            <Cloud className="size-3.5" aria-hidden /> Connect
          </button>
        )}
        {platform && platform.state !== PlatformState.Disconnected && onSignOut && (
          <AccountMenu platform={platform} onSignOut={onSignOut} onReconnect={onReconnect ?? onConnect} />
        )}
      </div>
    </header>
  )
}
