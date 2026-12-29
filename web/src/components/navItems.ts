import type { ElementType } from 'react'
import { AppWindow, Bot, Code2, Crosshair, Grid, MessageSquare, Presentation, Rocket, Settings } from 'lucide-react'

/** Studio top-bar navigation, in menu order. */
export interface NavItem {
  view: string
  label: string
  Icon: ElementType<{ size?: number; className?: string }>
}

export const primaryNavItems: NavItem[] = [
  { view: 'chat', label: 'Chat', Icon: MessageSquare },
  { view: 'canvas', label: 'Flows', Icon: Grid },
]

export const secondaryNavItemsAll: NavItem[] = [
  { view: 'bots', label: 'Bots', Icon: Bot },
  { view: 'code', label: 'Code', Icon: Code2 },
  { view: 'apps', label: 'Apps', Icon: AppWindow },
  { view: 'slides', label: 'Slides', Icon: Presentation },
  { view: 'fleet', label: 'Fleets', Icon: Rocket },
  { view: 'drill', label: 'Drill', Icon: Crosshair },
]

export const allCoreNavItemsAll: NavItem[] = [
  ...primaryNavItems,
  ...secondaryNavItemsAll,
  { view: 'settings', label: 'Settings', Icon: Settings },
]

/** Drops the Code tab unless the Code Cloud feature flag is on. */
export function visibleNavItems(items: NavItem[], codeCloudEnabled: boolean): NavItem[] {
  return codeCloudEnabled ? items : items.filter(item => item.view !== 'code')
}
