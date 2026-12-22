import { describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import type { CodeProcessRun } from '@/api/code'
import RoleSelector, { ORCHESTRATOR_TAB } from '../RoleSelector'

const usage = { inputTokens: 0, outputTokens: 0, seconds: 0 }
// The test-only two-role pack: nothing about it is built into the UI.
const twoRole = {
  id: 'r1', version: 2, request: 'Write a haiku', track: 'piece', flags: [], feature: 'haiku', featureDir: 'docs/haiku',
  status: 'running', waitingUser: false, items: [], handoffs: [], refusals: [], inbox: 0, orchTurns: 1, usage,
  delivered: false, standalone: true, startedAt: '', updatedAt: '',
  pack: {
    id: 'two-role', name: 'Writing desk', version: '1', digest: 'd', rules: '',
    roles: [{ id: 'writer', name: 'Writer' }, { id: 'reviewer', name: 'Reviewer' }],
    kinds: [],
  },
  roles: {
    writer: { sessionId: 'sw', status: 'running', usage, turns: 1 },
    reviewer: { status: 'idle', usage, turns: 0 },
  },
} as unknown as CodeProcessRun

describe('RoleSelector', () => {
  it('shows exactly the Orchestrator and the pack roles, in pack order', () => {
    render(<RoleSelector run={twoRole} selected={ORCHESTRATOR_TAB} onSelect={() => {}} />)
    const tabs = within(screen.getByRole('tablist', { name: 'Agents' })).getAllByRole('tab')
    expect(tabs.map(t => t.textContent)).toEqual(['Orchestrator', 'Writer', 'Reviewer'])
    expect(tabs[0]).toHaveAttribute('aria-selected', 'true')
  })

  it('disables roles without a session and marks running roles', () => {
    render(<RoleSelector run={twoRole} selected={ORCHESTRATOR_TAB} onSelect={() => {}} />)
    const reviewer = screen.getByRole('tab', { name: 'Reviewer' })
    expect(reviewer).toBeDisabled()
    expect(reviewer).toHaveAttribute('title', 'Not involved yet')
    expect(within(screen.getByRole('tab', { name: /Writer/ })).getByTestId('role-running')).toBeInTheDocument()
  })

  it('selects a role and back', async () => {
    const onSelect = vi.fn()
    const { rerender } = render(<RoleSelector run={twoRole} selected={ORCHESTRATOR_TAB} onSelect={onSelect} />)
    await userEvent.click(screen.getByRole('tab', { name: /Writer/ }))
    expect(onSelect).toHaveBeenLastCalledWith('writer')
    rerender(<RoleSelector run={twoRole} selected="writer" onSelect={onSelect} />)
    expect(screen.getByRole('tab', { name: /Writer/ })).toHaveAttribute('aria-selected', 'true')
    await userEvent.click(screen.getByRole('tab', { name: 'Orchestrator' }))
    expect(onSelect).toHaveBeenLastCalledWith(ORCHESTRATOR_TAB)
  })

  it('falls back to the role id when the pack has no name', () => {
    const run = { ...twoRole, pack: { ...twoRole.pack, roles: [{ id: 'scribe', name: '' }] }, roles: { scribe: { sessionId: 'x', status: 'idle', usage, turns: 1 } } } as unknown as CodeProcessRun
    render(<RoleSelector run={run} selected={ORCHESTRATOR_TAB} onSelect={() => {}} />)
    expect(screen.getByRole('tab', { name: 'scribe' })).toBeEnabled()
  })
})
