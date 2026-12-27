import { describe, expect, it } from 'vitest'
import { Code2, MessageSquare } from 'lucide-react'
import { allCoreNavItemsAll, visibleNavItems } from '../navItems'

describe('Code Cloud feature flag in the top bar', () => {
  const items = [
    { view: 'chat', label: 'Chat', Icon: MessageSquare },
    { view: 'code', label: 'Code', Icon: Code2 },
  ]

  it('hides the Code tab while the flag is off', () => {
    expect(visibleNavItems(items, false).map(i => i.view)).toEqual(['chat'])
  })

  it('shows the Code tab when the flag is on', () => {
    expect(visibleNavItems(items, true).map(i => i.view)).toEqual(['chat', 'code'])
  })

  it('orders the menu Chat, Flows, Bots, Code, Apps, Slides, Fleets, Drill', () => {
    expect(visibleNavItems(allCoreNavItemsAll, true).map(i => i.label)).toEqual(['Chat', 'Flows', 'Bots', 'Code', 'Apps', 'Slides', 'Fleets', 'Drill', 'Settings'])
  })
})
