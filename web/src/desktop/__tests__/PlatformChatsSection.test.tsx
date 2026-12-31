import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'

import type { PlatformChat } from '../platformChats'
import PlatformChatsSection, { type PlatformChatsSectionProps } from '../PlatformChatsSection'
import { PlatformChatsStatus } from '../usePlatformChats'

const chat = (id: string, title: string): PlatformChat => ({ id, title, createdAt: '', updatedAt: new Date().toISOString(), messageCount: 2 })

function renderSection(over: Partial<PlatformChatsSectionProps> = {}) {
  const props: PlatformChatsSectionProps = {
    status: PlatformChatsStatus.Ready,
    chats: [chat('s1', 'Hello'), chat('s2', 'World')],
    error: null,
    query: '',
    activeChatId: null,
    streamingChatId: null,
    host: 'p.example',
    onOpen: vi.fn(),
    onRetry: vi.fn(),
    ...over,
  }
  const r = render(<PlatformChatsSection {...props} />)
  return { props, ...r }
}

describe('PlatformChatsSection', () => {
  it('renders nothing when the engine has no platform support', () => {
    const { container } = renderSection({ status: PlatformChatsStatus.Hidden })
    expect(container).toBeEmptyDOMElement()
  })

  it('shows skeletons while loading', () => {
    renderSection({ status: PlatformChatsStatus.Loading, chats: [] })
    expect(screen.getByText('Chats')).toBeInTheDocument()
    expect(screen.getByLabelText('Loading chats')).toBeInTheDocument()
  })

  it('shows the error with Retry when listing failed', async () => {
    const { props } = renderSection({ status: PlatformChatsStatus.Failed, chats: [], error: 'Could not reach p.example' })
    expect(screen.getByRole('alert')).toHaveTextContent('Could not reach p.example')
    await userEvent.click(screen.getByRole('button', { name: /Retry/ }))
    expect(props.onRetry).toHaveBeenCalled()
  })

  it('shows "No chats yet" when the list is empty', () => {
    renderSection({ chats: [] })
    expect(screen.getByText('No chats yet')).toBeInTheDocument()
  })

  it('lists chats with a count, opens one, and marks the active one', async () => {
    const { props } = renderSection({ activeChatId: 's2' })
    const list = screen.getByRole('list', { name: 'Platform chats' })
    expect(list.querySelectorAll('li')).toHaveLength(2)
    expect(screen.getByText('2')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'session World' })).toHaveAttribute('aria-current', 'page')
    await userEvent.click(screen.getByRole('button', { name: 'session Hello' }))
    expect(props.onOpen).toHaveBeenCalledWith('s1')
  })

  it('filters by the sidebar search', () => {
    renderSection({ query: 'wor' })
    expect(screen.queryByRole('button', { name: 'session Hello' })).toBeNull()
    expect(screen.getByRole('button', { name: 'session World' })).toBeInTheDocument()
  })

  it('offers no Rename and, without onDelete, no actions menu', () => {
    renderSection()
    expect(screen.queryByRole('button', { name: 'Session actions for Hello' })).toBeNull()
  })

  it('shows a spinner on the chat streaming in this window', () => {
    renderSection({ streamingChatId: 's1' })
    expect(screen.getByRole('button', { name: 'session Hello' })).toContainElement(screen.getByLabelText('Working'))
  })

  it('"+" starts a new chat when connected (also while loading or failed)', async () => {
    const onNew = vi.fn()
    const { rerender, props } = renderSection({ onNew })
    await userEvent.click(screen.getByRole('button', { name: 'New chat' }))
    expect(onNew).toHaveBeenCalledTimes(1)
    rerender(<PlatformChatsSection {...props} status={PlatformChatsStatus.Loading} chats={[]} />)
    expect(screen.getByRole('button', { name: 'New chat' })).toBeInTheDocument()
    rerender(<PlatformChatsSection {...props} status={PlatformChatsStatus.Failed} chats={[]} error="x" />)
    expect(screen.getByRole('button', { name: 'New chat' })).toBeInTheDocument()
  })

  it('without onNew there is no "+"', () => {
    renderSection()
    expect(screen.queryByRole('button', { name: 'New chat' })).toBeNull()
  })

  it('Delete via the actions menu asks first, then calls onDelete; no Rename', async () => {
    const onDelete = vi.fn().mockResolvedValue(undefined)
    renderSection({ onDelete })
    await userEvent.click(screen.getByRole('button', { name: 'Session actions for Hello' }))
    expect(screen.queryByRole('menuitem', { name: /Rename/ })).toBeNull()
    await userEvent.click(await screen.findByRole('menuitem', { name: /Delete/ }))
    expect(onDelete).not.toHaveBeenCalled()
    await userEvent.click(screen.getByRole('button', { name: 'Delete' }))
    expect(onDelete).toHaveBeenCalledWith('s1')
  })

  it('a rejected delete shows the error inline', async () => {
    renderSection({ onDelete: vi.fn().mockRejectedValue(new Error('This chat no longer exists.')) })
    await userEvent.click(screen.getByRole('button', { name: 'Session actions for Hello' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: /Delete/ }))
    await userEvent.click(screen.getByRole('button', { name: 'Delete' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('This chat no longer exists.')
  })

  it('disconnected: one row that opens Connect', async () => {
    const onConnect = vi.fn()
    renderSection({ status: PlatformChatsStatus.Disconnected, chats: [], onConnect, onNew: vi.fn() })
    expect(screen.queryByRole('button', { name: 'New chat' })).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: /Connect to a platform/ }))
    expect(onConnect).toHaveBeenCalled()
  })

  it('expired: names the host and offers Sign in again, without "+"', async () => {
    const onSignIn = vi.fn()
    renderSection({ status: PlatformChatsStatus.Expired, chats: [], onSignIn, onNew: vi.fn() })
    expect(screen.getByText('Signed out of p.example')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'New chat' })).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Sign in again' }))
    expect(onSignIn).toHaveBeenCalled()
  })
})
