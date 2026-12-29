import type { KeyboardEvent, MouseEvent } from 'react'
import { Check, Loader2, Plus } from 'lucide-react'
import type { PluginCard as PluginCardData } from '@/api/plugins'
import { Button } from '@/components/ui/button'
import PluginIcon from './PluginIcon'

interface PluginCardProps {
  plugin: PluginCardData
  busy?: boolean
  onOpen: (key: string) => void
  onEnable: (plugin: PluginCardData) => void
  onDisable: (plugin: PluginCardData) => void
}

/** A compact ChatGPT-style directory row: icon tile, name, one-line description and a trailing action. */
export default function PluginCard({ plugin, busy = false, onOpen, onEnable, onDisable }: PluginCardProps) {
  const name = plugin.display_name || plugin.name
  const stop = (fn: () => void) => (e: MouseEvent) => {
    e.stopPropagation()
    fn()
  }
  const onKey = (e: KeyboardEvent<HTMLDivElement>) => {
    if (e.target !== e.currentTarget) return
    if (e.key === 'Enter' || e.key === ' ') {
      e.preventDefault()
      onOpen(plugin.key)
    }
  }

  return (
    <div
      role="button"
      tabIndex={0}
      data-testid={`plugin-card-${plugin.key}`}
      onClick={() => onOpen(plugin.key)}
      onKeyDown={onKey}
      className="group flex cursor-pointer items-center gap-3 rounded-xl p-3 text-left transition-colors hover:bg-muted focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring/40"
    >
      <PluginIcon name={name} iconDataUri={plugin.icon_data_uri} brandColor={plugin.brand_color} />
      <div className="min-w-0 flex-1">
        <div className="truncate font-medium text-foreground">{name}</div>
        {plugin.short_description && (
          <div className="line-clamp-1 text-sm text-muted-foreground">{plugin.short_description}</div>
        )}
      </div>
      <div className="shrink-0">
        {busy ? (
          <Loader2 className="size-4 animate-spin text-muted-foreground" aria-label="Working" />
        ) : plugin.state === 'available' ? (
          <Button
            variant="ghost"
            size="icon-sm"
            aria-label={`Enable ${name}`}
            onClick={stop(() => onEnable(plugin))}
          >
            <Plus />
          </Button>
        ) : plugin.state === 'enabled' ? (
          <Button
            variant="ghost"
            size="sm"
            aria-label={`Disable ${name}`}
            title="Disable"
            onClick={stop(() => onDisable(plugin))}
            className="group/toggle"
          >
            <Check className="group-hover/toggle:hidden" />
            <span className="hidden group-hover/toggle:inline">Disable</span>
          </Button>
        ) : plugin.state === 'needs_setup' ? (
          <Button variant="outline" size="sm" onClick={stop(() => onOpen(plugin.key))}>
            Finish setup
          </Button>
        ) : plugin.state === 'unsupported' ? (
          <span className="text-xs text-muted-foreground" title={plugin.reason}>Not available in Astonish</span>
        ) : (
          <span className="text-xs text-muted-foreground">Disabled by admin</span>
        )}
      </div>
    </div>
  )
}
