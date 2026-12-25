import { describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import AgentTabs, { LEAD_TAB } from '../AgentTabs'
import type { AgentTabRole } from '../types'

const roles: AgentTabRole[] = [
  { id: 'researcher', name: 'Researcher', sessionId: 's-r', running: true },
  { id: 'writer', name: 'Writer' },
  { id: 'editor', name: 'Editor', sessionId: 's-e', description: 'Edits drafts' },
]

describe('AgentTabs', () => {
  it('shows the lead first, then the roles in order', () => {
    render(<AgentTabs leadLabel="Employee" roles={roles} selected={LEAD_TAB} onSelect={() => {}} />)
    const tabs = within(screen.getByRole('tablist', { name: 'Agents' })).getAllByRole('tab')
    expect(tabs.map(t => t.textContent)).toEqual(['Employee', 'Researcher', 'Writer', 'Editor'])
    expect(tabs[0]).toHaveAttribute('aria-selected', 'true')
    expect(tabs[0]).toHaveAttribute('title', 'You talk to the Employee; it talks to the team.')
    expect(tabs[3]).toHaveAttribute('title', 'Edits drafts')
  })

  it('disables a role without a session with "Not involved yet"', () => {
    render(<AgentTabs leadLabel="Employee" roles={roles} selected={LEAD_TAB} onSelect={() => {}} />)
    const writer = screen.getByRole('tab', { name: 'Writer' })
    expect(writer).toBeDisabled()
    expect(writer).toHaveAttribute('title', 'Not involved yet')
  })

  it('marks a running role with a pulsing dot', () => {
    render(<AgentTabs leadLabel="Employee" roles={roles} selected={LEAD_TAB} onSelect={() => {}} />)
    const dot = within(screen.getByRole('tab', { name: /Researcher/ })).getByTestId('role-running')
    expect(dot).toHaveClass('animate-pulse')
    expect(within(screen.getByRole('tab', { name: 'Editor' })).queryByTestId('role-running')).toBeNull()
  })

  it('calls onSelect with the role id and the lead id', async () => {
    const onSelect = vi.fn()
    const { rerender } = render(<AgentTabs leadLabel="Employee" leadId="lead" roles={roles} selected="lead" onSelect={onSelect} />)
    await userEvent.click(screen.getByRole('tab', { name: 'Editor' }))
    expect(onSelect).toHaveBeenLastCalledWith('editor')
    rerender(<AgentTabs leadLabel="Employee" leadId="lead" roles={roles} selected="editor" onSelect={onSelect} />)
    await userEvent.click(screen.getByRole('tab', { name: 'Employee' }))
    expect(onSelect).toHaveBeenLastCalledWith('lead')
  })

  it('arrow keys move among enabled tabs and wrap', async () => {
    const onSelect = vi.fn()
    const { rerender } = render(<AgentTabs leadLabel="Employee" roles={roles} selected={LEAD_TAB} onSelect={onSelect} />)
    screen.getByRole('tab', { name: 'Employee' }).focus()
    await userEvent.keyboard('{ArrowRight}')
    expect(onSelect).toHaveBeenLastCalledWith('researcher')
    rerender(<AgentTabs leadLabel="Employee" roles={roles} selected="researcher" onSelect={onSelect} />)
    await userEvent.keyboard('{ArrowRight}')
    // Writer has no session: it is skipped.
    expect(onSelect).toHaveBeenLastCalledWith('editor')
    rerender(<AgentTabs leadLabel="Employee" roles={roles} selected="editor" onSelect={onSelect} />)
    await userEvent.keyboard('{ArrowRight}')
    expect(onSelect).toHaveBeenLastCalledWith(LEAD_TAB)
    rerender(<AgentTabs leadLabel="Employee" roles={roles} selected={LEAD_TAB} onSelect={onSelect} />)
    await userEvent.keyboard('{ArrowLeft}')
    expect(onSelect).toHaveBeenLastCalledWith('editor')
  })
})
