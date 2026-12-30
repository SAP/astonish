import { AlertTriangle, Bot, Cloud } from 'lucide-react'

import { cn } from '@/lib/utils'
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
}

export const PILL = 'inline-flex h-6 max-w-full items-center gap-1.5 rounded-md px-2 text-xs transition outline-none focus-visible:ring-2 focus-visible:ring-ring/50'

/**
 * The window's title bar (the macOS window uses an overlay title bar): the
 * traffic lights on the left (the sidebar shows the app name), the default model in the middle and Connect on
 * the right. Empty space drags the window; a double-click zooms it.
 */
export default function TitleBar({
  config, configError, onOpenModels, onSetup, platform = null, onConnect, onSignOut, onReconnect,
}: TitleBarProps) {
  const tauri = isTauri()
  let middle = null
  if (configError) {
    middle = (
      <button type="button" className={cn(PILL, 'text-destructive hover:bg-[color:var(--item-hover)]')} title={configError} onClick={onOpenModels}>
        <AlertTriangle className="size-3.5 shrink-0" aria-hidden />
        <span className="truncate">The Astonish configuration could not be read</span>
      </button>
    )
  } else if (config && !config.configured) {
    middle = (
      <button type="button" className={cn(PILL, 'text-muted-foreground hover:bg-[color:var(--item-hover)] hover:text-foreground')} onClick={onSetup ?? onOpenModels}>
        <span className="size-1.5 shrink-0 rounded-full bg-[color:var(--warning)]" aria-hidden />
        <span className="truncate">No model configured</span>
        <span className="font-medium text-primary">Set up</span>
      </button>
    )
  } else if (config) {
    middle = (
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
      <div data-tauri-drag-region className="pointer-events-none absolute inset-y-0 left-1/2 flex w-1/2 -translate-x-1/2 items-center justify-center">
        <div className="pointer-events-auto flex min-w-0 max-w-full justify-center">{middle}</div>
      </div>
      <div data-tauri-drag-region className="ml-auto flex min-w-0 items-center">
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
