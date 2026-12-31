import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'

import { APP_SECTIONS, AppSection, visibleSections } from '../appSections'
import ChatSidebar from '../ChatSidebar'
import type { PlatformChat } from '../platformChats'
import { PlatformChatsStatus } from '../usePlatformChats'

const chat = (id: string, title: string): PlatformChat => ({ id, title, createdAt: '', updatedAt: new Date().toISOString(), messageCount: 1 })

function renderSidebar(chats: PlatformChat[] = [chat('s1', 'Hello'), chat('s2', 'World')]) {
  const onOpenSettings = vi.fn()
  render(
    <ChatSidebar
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

describe('sections', () => {
  it('lists only built sections; platform ones need a sign-in', () => {
    expect(APP_SECTIONS.map(s => s.label)).toEqual(['Code', 'Chat'])
    expect(visibleSections(false).map(s => s.id)).toEqual([AppSection.Code])
    expect(visibleSections(true).map(s => s.id)).toEqual([AppSection.Code, AppSection.Chat])
  })
})

describe('ChatSidebar', () => {
  it('shows the host and the chats', () => {
    renderSidebar()
    expect(screen.getByRole('complementary', { name: 'Chats' })).toHaveTextContent('p.example')
    expect(screen.getByRole('button', { name: 'session Hello' })).toBeInTheDocument()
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
