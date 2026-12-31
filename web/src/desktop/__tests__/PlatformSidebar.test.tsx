import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'

import type { PlatformChat } from '../platformChats'
import PlatformSidebar, { PLATFORM_ITEMS, PlatformItem } from '../PlatformSidebar'
import { PlatformChatsStatus } from '../usePlatformChats'

const chat = (id: string, title: string): PlatformChat => ({ id, title, createdAt: '', updatedAt: new Date().toISOString(), messageCount: 1 })

function renderSidebar(chats: PlatformChat[] = [chat('s1', 'Hello'), chat('s2', 'World')]) {
  const onOpenSettings = vi.fn()
  render(
    <PlatformSidebar
      item={PlatformItem.Chat}
      onItemChange={vi.fn()}
      host="p.example"
      onOpenSettings={onOpenSettings}
      chats={{
        status: PlatformChatsStatus.Ready, chats, error: null, activeChatId: null, streamingChatId: null,
        host: 'p.example', onOpen: vi.fn(), onRetry: vi.fn(),
      }}
    />,
  )
  return { onOpenSettings }
}

describe('PlatformSidebar', () => {
  it('lists only the built menu items (Chat for now) with the host', () => {
    renderSidebar()
    expect(PLATFORM_ITEMS.map(i => i.label)).toEqual(['Chat'])
    const menu = screen.getByRole('navigation', { name: 'Platform menu' })
    expect(menu).toHaveTextContent('Chat')
    expect(screen.getByRole('button', { name: 'Chat' })).toHaveAttribute('aria-current', 'page')
    expect(screen.getByRole('complementary', { name: 'Platform' })).toHaveTextContent('p.example')
  })

  it('searches chats', async () => {
    renderSidebar()
    await userEvent.type(screen.getByRole('searchbox', { name: 'Search chats' }), 'wor')
    expect(screen.queryByRole('button', { name: 'session Hello' })).toBeNull()
    expect(screen.getByRole('button', { name: 'session World' })).toBeInTheDocument()
  })

  it('has no search without chats, and opens Settings', async () => {
    const { onOpenSettings } = renderSidebar([])
    expect(screen.queryByRole('searchbox', { name: 'Search chats' })).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Settings' }))
    expect(onOpenSettings).toHaveBeenCalled()
  })
})
