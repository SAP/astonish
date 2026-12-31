import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'

import type { LocalSession } from '../localEngine'
import { READ_ONLY_TEXT } from '../localTransport'
import SidebarSessionRow, { STOP_FIRST_TEXT } from '../SidebarSessionRow'

const session = (over: Partial<LocalSession> = {}): LocalSession => ({
  id: 's1', title: 'Fix the build', updatedAt: new Date().toISOString(), messageCount: 2, working: false, readOnly: false, ...over,
})

function renderRow(over: Partial<Parameters<typeof SidebarSessionRow>[0]> = {}) {
  const props = {
    session: session(),
    repoName: 'anvil',
    active: false,
    working: false,
    onOpen: vi.fn(),
    onRename: vi.fn().mockResolvedValue(undefined),
    onDelete: vi.fn().mockResolvedValue(undefined),
    ...over,
  }
  render(<SidebarSessionRow {...props} />)
  return props
}

async function openMenu(title = 'Fix the build') {
  await userEvent.click(screen.getByRole('button', { name: `Session actions for ${title}` }))
}

describe('SidebarSessionRow', () => {
  it('without onRename and onDelete there is no actions menu (platform chats so far)', () => {
    renderRow({ onRename: undefined, onDelete: undefined })
    expect(screen.queryByRole('button', { name: 'Session actions for Fix the build' })).toBeNull()
  })

  it('with only onDelete the menu has Delete but no Rename', async () => {
    renderRow({ onRename: undefined })
    await openMenu()
    expect(await screen.findByRole('menuitem', { name: /Delete/ })).toBeInTheDocument()
    expect(screen.queryByRole('menuitem', { name: /Rename/ })).toBeNull()
  })

  it('opens the session on click', async () => {
    const p = renderRow()
    await userEvent.click(screen.getByRole('button', { name: 'session Fix the build' }))
    expect(p.onOpen).toHaveBeenCalled()
  })

  it('renames inline: preselected input, Enter saves the trimmed title', async () => {
    const p = renderRow()
    await openMenu()
    await userEvent.click(await screen.findByRole('menuitem', { name: /Rename/ }))
    const input = screen.getByRole('textbox', { name: 'Session title' }) as HTMLInputElement
    expect(input).toHaveValue('Fix the build')
    expect(input.selectionStart).toBe(0)
    expect(input.selectionEnd).toBe('Fix the build'.length)
    await userEvent.clear(input)
    await userEvent.type(input, '  Ship it  {Enter}')
    await waitFor(() => expect(p.onRename).toHaveBeenCalledTimes(1))
    expect(p.onRename).toHaveBeenCalledWith('Ship it')
    expect(await screen.findByRole('button', { name: 'session Fix the build' })).toBeInTheDocument()
  })

  it('blur saves; Escape cancels without saving', async () => {
    const p = renderRow()
    await openMenu()
    await userEvent.click(await screen.findByRole('menuitem', { name: /Rename/ }))
    let input = screen.getByRole('textbox', { name: 'Session title' })
    await userEvent.type(input, ' more')
    await userEvent.keyboard('{Escape}')
    expect(screen.queryByRole('textbox', { name: 'Session title' })).toBeNull()
    expect(p.onRename).not.toHaveBeenCalled()

    await openMenu()
    await userEvent.click(await screen.findByRole('menuitem', { name: /Rename/ }))
    input = screen.getByRole('textbox', { name: 'Session title' })
    await userEvent.clear(input)
    await userEvent.type(input, 'Blurred')
    act(() => { input.blur() })
    await waitFor(() => expect(p.onRename).toHaveBeenCalledWith('Blurred'))
  })

  it('an empty title is refused and the input stays open', async () => {
    const p = renderRow()
    await openMenu()
    await userEvent.click(await screen.findByRole('menuitem', { name: /Rename/ }))
    const input = screen.getByRole('textbox', { name: 'Session title' })
    await userEvent.clear(input)
    await userEvent.type(input, '   {Enter}')
    expect(p.onRename).not.toHaveBeenCalled()
    expect(screen.getByRole('textbox', { name: 'Session title' })).toBeInTheDocument()
  })

  it('a failed rename shows the error inline and returns to the row', async () => {
    renderRow({ onRename: vi.fn().mockRejectedValue(new Error('disk full')) })
    await openMenu()
    await userEvent.click(await screen.findByRole('menuitem', { name: /Rename/ }))
    await userEvent.type(screen.getByRole('textbox', { name: 'Session title' }), 'x{Enter}')
    expect(await screen.findByRole('alert')).toHaveTextContent('disk full')
    expect(screen.getByRole('button', { name: 'session Fix the build' })).toBeInTheDocument()
  })

  it('delete asks inline; Cancel keeps the session, Delete calls onDelete', async () => {
    const p = renderRow()
    await openMenu()
    await userEvent.click(await screen.findByRole('menuitem', { name: /Delete/ }))
    expect(screen.getByText('Delete this session?')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(p.onDelete).not.toHaveBeenCalled()
    expect(screen.getByRole('button', { name: 'session Fix the build' })).toBeInTheDocument()

    let resolve: () => void = () => {}
    vi.mocked(p.onDelete).mockReturnValue(new Promise<void>(r => { resolve = r }))
    await openMenu()
    await userEvent.click(await screen.findByRole('menuitem', { name: /Delete/ }))
    await userEvent.click(screen.getByRole('button', { name: 'Delete' }))
    expect(p.onDelete).toHaveBeenCalledTimes(1)
    expect(screen.getByRole('button', { name: 'Delete' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Cancel' })).toBeDisabled()
    await act(async () => { resolve() })
  })

  it('a failed delete shows the error inline', async () => {
    renderRow({ onDelete: vi.fn().mockRejectedValue(new Error(STOP_FIRST_TEXT)) })
    await openMenu()
    await userEvent.click(await screen.findByRole('menuitem', { name: /Delete/ }))
    await userEvent.click(screen.getByRole('button', { name: 'Delete' }))
    expect(await screen.findByRole('alert')).toHaveTextContent(STOP_FIRST_TEXT)
  })

  it('Delete is disabled while working; both items are disabled when read-only', async () => {
    renderRow({ working: true })
    await openMenu()
    const del = await screen.findByRole('menuitem', { name: /Delete/ })
    expect(del).toHaveAttribute('data-disabled')
    expect(del).toHaveAttribute('title', STOP_FIRST_TEXT)
    expect(screen.getByRole('menuitem', { name: /Rename/ })).not.toHaveAttribute('data-disabled')
  })

  it('read-only disables Rename and Delete', async () => {
    renderRow({ session: session({ readOnly: true }) })
    await openMenu()
    const rename = await screen.findByRole('menuitem', { name: /Rename/ })
    expect(rename).toHaveAttribute('data-disabled')
    expect(rename).toHaveAttribute('title', READ_ONLY_TEXT)
    expect(screen.getByRole('menuitem', { name: /Delete/ })).toHaveAttribute('data-disabled')
  })

  it('untitled sessions use the New session label', () => {
    renderRow({ session: session({ title: '' }) })
    expect(screen.getByRole('button', { name: 'session New session' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Session actions for New session' })).toBeInTheDocument()
  })

  it('focus moves to Cancel in the delete confirmation and back to the menu after', async () => {
    renderRow()
    await openMenu()
    await userEvent.click(await screen.findByRole('menuitem', { name: /Delete/ }))
    expect(screen.getByRole('button', { name: 'Cancel' })).toHaveFocus()
    await userEvent.keyboard('{Escape}')
    await waitFor(() => expect(screen.getByRole('button', { name: 'Session actions for Fix the build' })).toHaveFocus())
  })
})
