import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import ActivityBoard, { AGENT_RECOVERED_SHOW_MS } from '../ActivityBoard'
import { AgentItemGroup, groupItems, type AgentItemView, type AgentPackView, type AgentRunView } from '../types'

const usage = { inputTokens: 0, outputTokens: 0, seconds: 0 }
const pack: AgentPackView = {
  id: 'assistant', name: 'Assistant', version: '1', digest: 'd', rules: '',
  roles: [{ id: 'researcher', name: 'Researcher' }],
  kinds: [{ id: 'TASK', label: 'Task', prefix: 'T' }],
}
function item(id: string, status: AgentItemView['status'], extra: Partial<AgentItemView> = {}): AgentItemView {
  return { id, kind: 'TASK', title: `${id} title`, owner: 'researcher', status, docs: [], loops: 0, ...extra }
}
function run(partial: Partial<AgentRunView> = {}): AgentRunView {
  return {
    id: 'r1', pack, request: 'Find flights', status: 'running', waitingUser: false, usage,
    startedAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:00:00Z',
    roles: { researcher: { sessionId: 's', status: 'running', usage, turns: 1 } },
    handoffs: [],
    items: [
      item('T-1', 'active'), item('T-2', 'waiting_user'), item('T-3', 'blocked'),
      item('T-4', 'open'), item('T-5', 'done'), item('T-6', 'cancelled'),
    ],
    ...partial,
  }
}
const empty = <p data-testid="empty">Nothing yet</p>

describe('groupItems', () => {
  it('groups in display order and omits empty groups', () => {
    expect(groupItems(run()).map(g => g.group)).toEqual([
      AgentItemGroup.InProgress, AgentItemGroup.WaitingOnYou, AgentItemGroup.Blocked,
      AgentItemGroup.Open, AgentItemGroup.Done, AgentItemGroup.Cancelled,
    ])
    expect(groupItems(run({ items: [item('a', 'assigned'), item('b', 'done')] })).map(g => g.label)).toEqual(['In progress', 'Done'])
  })
})

describe('ActivityBoard', () => {
  afterEach(() => { vi.useRealTimers() })

  it('renders each group, with Cancelled collapsed', async () => {
    render(<ActivityBoard run={run()} leadLabel="Lead" emptyState={empty} />)
    const groups = within(screen.getByTestId('process-board')).getAllByRole('region').map(r => r.getAttribute('aria-label'))
    expect(groups).toEqual(['In progress', 'Waiting on you', 'Blocked', 'Open', 'Done', 'Cancelled'])
    expect(screen.getByText('Waiting on you · 1')).toBeInTheDocument()
    expect(screen.queryByTestId('process-item-T-6')).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Cancelled (1)' }))
    expect(screen.getByTestId('process-item-T-6')).toBeInTheDocument()
  })

  it('shows the loading skeleton, the error with Retry, and the empty slot', async () => {
    const onRetry = vi.fn()
    const { rerender } = render(<ActivityBoard loading emptyState={empty} />)
    expect(screen.getByRole('status', { name: 'Loading activity' })).toBeInTheDocument()
    rerender(<ActivityBoard error="boom" onRetry={onRetry} emptyState={empty} />)
    expect(screen.getByRole('alert')).toHaveTextContent('boom')
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(onRetry).toHaveBeenCalled()
    rerender(<ActivityBoard run={run({ items: [] })} emptyState={empty} />)
    expect(screen.getByTestId('empty')).toBeInTheDocument()
    expect(screen.queryByTestId('process-board')).toBeNull()
  })

  it('shows restarted and redirected badges with the lead name', () => {
    render(<ActivityBoard
      run={run({
        items: [item('T-1', 'assigned'), item('T-2', 'assigned')],
        handoffs: [
          { id: 'H-1', role: 'researcher', items: ['T-1'], status: 'pending', attempt: 1, recoveries: 1 },
          { id: 'H-2', role: 'researcher', items: ['T-2'], status: 'pending', attempt: 1, redirect: 'Use trains' },
        ],
      })}
      leadLabel="Lead"
      emptyState={empty}
    />)
    expect(within(screen.getByTestId('process-item-T-1')).getByTestId('process-item-restarted')).toHaveTextContent('restarted (attempt 2)')
    expect(within(screen.getByTestId('process-item-T-2')).getByTestId('process-item-redirected')).toHaveTextContent('redirected by the Lead')
  })

  it('shows Interrupted: reason with the action slot', () => {
    render(<ActivityBoard run={run({ status: 'interrupted', interruptReason: 'model quota' })} emptyState={empty} interruptActions={<button type="button">Continue</button>} />)
    expect(screen.getByTestId('process-interrupted')).toHaveTextContent('Interrupted: model quota')
    expect(screen.getByRole('button', { name: 'Continue' })).toBeInTheDocument()
  })

  it('the recovered row disappears 10 minutes after recoveredAt', () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-01-01T12:00:00Z'))
    const recoveredAt = new Date(Date.now() - 60_000).toISOString()
    render(<ActivityBoard
      run={run({ recoveredAt, handoffs: [{ id: 'H-1', role: 'researcher', items: ['T-1'], status: 'running', attempt: 2, recoveries: 1 }] })}
      emptyState={empty}
    />)
    expect(screen.getByTestId('process-recovered')).toHaveTextContent('Recovered after a server restart · 1 handoff restarted')
    act(() => { vi.advanceTimersByTime(AGENT_RECOVERED_SHOW_MS - 2 * 60_000) })
    expect(screen.getByTestId('process-recovered')).toBeInTheDocument()
    act(() => { vi.advanceTimersByTime(2 * 60_000) })
    expect(screen.queryByTestId('process-recovered')).toBeNull()
  })
})

describe('Code Cloud external card', () => {
  it('shows the project, Normal mode and the Code Cloud link', () => {
    render(<ActivityBoard run={run({ items: [item('T-9', 'active', { owner: '', external: { type: 'code', sessionId: 'cs1', projectId: 'p1', name: 'shop', mode: 'normal', state: 'working' } })] })} emptyState={empty} />)
    expect(screen.getByTestId('process-item-external-target-T-9')).toHaveTextContent('shop')
    expect(screen.getByTestId('process-item-external-mode-T-9')).toHaveTextContent('Normal')
    expect(screen.getByTestId('process-item-external-state-T-9')).toHaveAttribute('data-state', 'working')
    expect(screen.getByRole('link', { name: /Open in Code Cloud/ })).toHaveAttribute('href', '#/code/s/cs1')
  })
})
