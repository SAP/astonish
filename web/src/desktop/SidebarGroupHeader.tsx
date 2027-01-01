import { ChevronDown, ChevronRight } from 'lucide-react'
import type { ReactNode } from 'react'

export interface SidebarGroupHeaderProps {
  /** The group title ("Local", "Cloud"). */
  label: string
  icon: ReactNode
  collapsed: boolean
  onToggle?: () => void
  /** Number shown after the title (hidden when 0). */
  count?: number
  /** Buttons on the right (add, menu). */
  action?: ReactNode
}

/** The collapsible header of a Code tab sidebar group (Local, Cloud). */
export default function SidebarGroupHeader({ label, icon, collapsed, onToggle, count = 0, action }: SidebarGroupHeaderProps) {
  const Chevron = collapsed ? ChevronRight : ChevronDown
  return (
    <div className="flex items-center justify-between gap-1 px-2 pt-4 pb-1.5">
      <button
        type="button"
        aria-expanded={!collapsed}
        aria-label={`${label} group`}
        onClick={onToggle}
        disabled={!onToggle}
        className="flex min-w-0 flex-1 items-center gap-1.5 rounded text-left text-[11px] font-semibold uppercase tracking-wide text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/50 disabled:hover:text-muted-foreground"
      >
        <span className="flex size-3.5 shrink-0 items-center justify-center" aria-hidden>{icon}</span>
        <span className="truncate">{label}</span>
        {onToggle && <Chevron className="size-3 shrink-0" aria-hidden />}
      </button>
      {count > 0 && <span className="text-[11px] tabular-nums text-muted-foreground">{count}</span>}
      {action}
    </div>
  )
}
