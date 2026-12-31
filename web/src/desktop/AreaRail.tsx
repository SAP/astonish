import { Code2, Layers } from 'lucide-react'
import type { ComponentType } from 'react'

import { cn } from '@/lib/utils'

/** The window's two areas (decision D10 in docs/architecture/desktop-app.md). */
export const DesktopArea = {
  /** Code Local (and later Code Cloud): repositories and Code sessions. */
  Code: 'code',
  /** Everything else on the connected platform: Chat, later Flows, Bots, … */
  Platform: 'platform',
} as const
export type DesktopAreaId = typeof DesktopArea[keyof typeof DesktopArea]

export function isDesktopArea(v: unknown): v is DesktopAreaId {
  return v === DesktopArea.Code || v === DesktopArea.Platform
}

interface AreaItem {
  id: DesktopAreaId
  label: string
  shortcut: string
  icon: ComponentType<{ className?: string; 'aria-hidden'?: boolean }>
}

export const AREA_ITEMS: readonly AreaItem[] = [
  { id: DesktopArea.Code, label: 'Code', shortcut: '⌘1', icon: Code2 },
  { id: DesktopArea.Platform, label: 'Platform', shortcut: '⌘2', icon: Layers },
]

export interface AreaRailProps {
  area: DesktopAreaId
  onChange: (area: DesktopAreaId) => void
  /** A platform chat streams (shown on the Platform button while elsewhere). */
  platformBusy?: boolean
}

/** The narrow rail on the window's left edge that switches between areas. */
export default function AreaRail({ area, onChange, platformBusy = false }: AreaRailProps) {
  return (
    <nav aria-label="Areas" className="flex w-12 shrink-0 flex-col items-center gap-1 border-r border-border bg-[color:var(--sidebar-background)] py-2.5">
      {AREA_ITEMS.map(item => {
        const active = item.id === area
        const Icon = item.icon
        return (
          <button
            key={item.id}
            type="button"
            aria-label={item.label}
            aria-current={active ? 'page' : undefined}
            title={`${item.label} (${item.shortcut})`}
            onClick={() => onChange(item.id)}
            className={cn(
              'relative flex w-10 flex-col items-center gap-0.5 rounded-lg py-1.5 text-[10px] font-medium outline-none transition focus-visible:ring-2 focus-visible:ring-ring/50',
              active ? 'bg-[color:var(--item-active)] text-foreground' : 'text-muted-foreground hover:bg-[color:var(--item-hover)] hover:text-foreground',
            )}
          >
            <Icon className="size-4" aria-hidden />
            {item.label}
            {item.id === DesktopArea.Platform && platformBusy && !active && (
              <span className="absolute right-1.5 top-1 size-1.5 rounded-full bg-primary" aria-label="A chat is working" />
            )}
          </button>
        )
      })}
    </nav>
  )
}
