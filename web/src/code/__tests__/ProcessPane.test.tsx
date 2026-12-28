import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import type { CodeProcessItem, CodeProcessPack, CodeProcessRun, CodeProcessView } from '@/api/code'

const getCodeProcess = vi.fn()
const startCodeProcess = vi.fn()
const pauseCodeProcess = vi.fn()
const continueCodeProcess = vi.fn()
const cancelCodeProcess = vi.fn()
vi.mock('@/api/code', async (orig) => ({
  ...(await orig<typeof import('@/api/code')>()),
  getCodeProcess: (...a: unknown[]) => getCodeProcess(...a),
  startCodeProcess: (...a: unknown[]) => startCodeProcess(...a),
  pauseCodeProcess: (...a: unknown[]) => pauseCodeProcess(...a),
  continueCodeProcess: (...a: unknown[]) => continueCodeProcess(...a),
  cancelCodeProcess: (...a: unknown[]) => cancelCodeProcess(...a),
  listCodeProcessPacks: vi.fn().mockResolvedValue({ defaultPackId: 'desk', packs: [{ id: 'desk', name: 'Desk', version: '1', digest: 'd', tracks: [{ id: 'piece', description: '' }] }] }),
}))

import { fmtElapsed } from '@/agents/format'
import ProcessPane from '../ProcessPane'
import { PROCESS_POLL_ACTIVE_MS, PROCESS_POLL_IDLE_MS } from '../processPoll'

const usage = { inputTokens: 12000, outputTokens: 3400, seconds: 180 }
// A pack the UI has never heard of: every label must come from it.
const pack: CodeProcessPack = {
  id: 'desk', name: 'Writing desk', version: '3', digest: 'abc123def456', rules: 'A Check item cannot be assigned until a Draft item is done.',
  roles: [{ id: 'writer', name: 'Writer' }, { id: 'reviewer', name: 'Reviewer' }],
  kinds: [{ id: 'DRAFT', label: 'Draft', prefix: 'DRAFT', owner: 'writer', work: true }, { id: 'CHECK', label: 'Check', prefix: 'CHK', owner: 'reviewer', review: true }],
}
function item(id: string, kind: string, status: CodeProcessItem['status'], extra: Partial<CodeProcessItem> = {}): CodeProcessItem {
  return { id, kind, title: `${kind} item`, owner: kind === 'DRAFT' ? 'writer' : 'reviewer', status, docs: [], loops: 0, ...extra }
}
function run(partial: Partial<CodeProcessRun> = {}): CodeProcessRun {
  return {
    id: 'r1', version: 2, pack, request: 'Write a haiku', track: 'piece', flags: [], feature: 'haiku', featureDir: 'docs/haiku',
    branch: 'astonish/haiku', status: 'running', waitingUser: false, inbox: 0, orchTurns: 2, usage, standalone: false, delivered: false,
    startedAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:00:00Z',
    roles: { writer: { sessionId: 'w1', status: 'running', usage, turns: 2 }, reviewer: { status: 'idle', usage: { inputTokens: 0, outputTokens: 0, seconds: 0 }, turns: 0 } },
    handoffs: [], refusals: [],
    items: [
      item('DRAFT-1', 'DRAFT', 'done', { docs: [{ path: 'docs/haiku/draft.md', exists: true }] }),
      item('DRAFT-2', 'DRAFT', 'active', { parent: 'DRAFT-1', loops: 1 }),
      item('CHK-1', 'CHECK', 'blocked'),
      item('CHK-2', 'CHECK', 'open'),
    ],
    ...partial,
  }
}
const view = (r: CodeProcessRun | null, history: CodeProcessView['history'] = []): CodeProcessView => ({ run: r, history })
const props = { sessionId: 's1', visible: true, running: true }

describe('ProcessPane', () => {
  beforeEach(() => {
    for (const m of [getCodeProcess, startCodeProcess, pauseCodeProcess, continueCodeProcess, cancelCodeProcess]) m.mockReset()
  })
  afterEach(() => { vi.useRealTimers() })

  it('shows a spinner while loading, then the error with Retry', async () => {
    let reject!: (e: Error) => void
    getCodeProcess.mockImplementationOnce(() => new Promise((_, r) => { reject = r }))
    render(<ProcessPane {...props} />)
    expect(screen.getByRole('status', { name: 'Loading process' })).toBeInTheDocument()
    await act(async () => { reject(new Error('boom')) })
    expect(await screen.findByRole('alert')).toHaveTextContent('boom')
    getCodeProcess.mockResolvedValue(view(null))
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(await screen.findByText('No process run in this session.')).toBeInTheDocument()
  })

  it('empty state offers a start form with the pack tracks, disabled while stopped or streaming', async () => {
    getCodeProcess.mockResolvedValue(view(null))
    const { rerender } = render(<ProcessPane {...props} running={false} />)
    expect(await screen.findByText('Resume the session first')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Start' })).toBeDisabled()
    rerender(<ProcessPane {...props} streaming />)
    expect(screen.getByText('Wait for the agent to finish')).toBeInTheDocument()
    rerender(<ProcessPane {...props} />)
    startCodeProcess.mockResolvedValue(view(run()))
    await userEvent.type(screen.getByRole('textbox', { name: 'Factory request' }), 'Write a haiku')
    await screen.findByRole('option', { name: 'Piece' })
    await userEvent.selectOptions(screen.getByRole('combobox', { name: 'Track' }), 'piece')
    getCodeProcess.mockResolvedValue(view(run()))
    await userEvent.click(screen.getByRole('button', { name: 'Start' }))
    expect(startCodeProcess).toHaveBeenCalledWith('s1', { request: 'Write a haiku', track: 'piece' })
    expect(await screen.findByTestId('process-item-CHK-1')).toBeInTheDocument()
  })

  it('renders the board grouped by status with labels from the pack', async () => {
    getCodeProcess.mockResolvedValue(view(run()))
    const onOpenFile = vi.fn()
    render(<ProcessPane {...props} onOpenFile={onOpenFile} />)
    expect(await screen.findByText('Write a haiku')).toBeInTheDocument()
    expect(screen.getByText('desk@3')).toBeInTheDocument()
    expect(screen.getByText('#abc123def456')).toBeInTheDocument()
    expect(screen.getByText('docs/haiku/')).toBeInTheDocument()
    expect(screen.getByText('astonish/haiku')).toBeInTheDocument()
    expect(screen.getByTestId('process-usage')).toHaveTextContent('12k in · 3.4k out tokens · 3 min')
    const groups = within(screen.getByTestId('process-board')).getAllByRole('region').map(r => r.getAttribute('aria-label'))
    expect(groups).toEqual(['In progress', 'Blocked', 'Open', 'Done'])
    const d2 = screen.getByTestId('process-item-DRAFT-2')
    expect(within(d2).getByText('Draft')).toBeInTheDocument()
    expect(within(d2).getByText('Writer')).toBeInTheDocument()
    expect(within(d2).getByText('for DRAFT-1')).toBeInTheDocument()
    expect(within(d2).getByText('sent back 1×')).toBeInTheDocument()
    expect(within(screen.getByTestId('process-item-CHK-1')).getByText('Check')).toBeInTheDocument()
    await userEvent.click(within(screen.getByTestId('process-item-DRAFT-1')).getByRole('button', { name: /draft\.md/ }))
    expect(onOpenFile).toHaveBeenCalledWith('docs/haiku/draft.md')

    pauseCodeProcess.mockResolvedValue(view(run({ status: 'paused' })))
    await userEvent.click(screen.getByRole('button', { name: 'Pause' }))
    expect(await screen.findByText('Paused')).toBeInTheDocument()
  })

  it('lists the pack roles with status and an Open button for roles with a session', async () => {
    getCodeProcess.mockResolvedValue(view(run()))
    const onOpenRole = vi.fn()
    render(<ProcessPane {...props} onOpenRole={onOpenRole} />)
    const roles = await screen.findByTestId('process-roles')
    expect(within(roles).getAllByRole('listitem').map(li => li.dataset.testid)).toEqual(['process-role-writer', 'process-role-reviewer'])
    expect(within(screen.getByTestId('process-role-writer')).getByText('working')).toBeInTheDocument()
    expect(within(screen.getByTestId('process-role-reviewer')).getByText('not involved yet')).toBeInTheDocument()
    expect(within(screen.getByTestId('process-role-reviewer')).queryByRole('button')).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Open Writer' }))
    expect(onOpenRole).toHaveBeenCalledWith('writer')
  })

  it('shows the last refusal and the waiting-user state', async () => {
    getCodeProcess.mockResolvedValue(view(run({ status: 'waiting_user', waitingUser: true, lastRefusal: { rule: 'rules[0].requires', reason: 'Nothing to check without a draft.' } })))
    render(<ProcessPane {...props} />)
    expect(await screen.findByTestId('process-waiting-user')).toHaveTextContent('Waiting for your reply to the Orchestrator')
    expect(screen.getByTestId('process-last-refusal')).toHaveTextContent('Last refused: Nothing to check without a draft.')
    expect(screen.getByRole('button', { name: 'Pause' })).toBeInTheDocument()
  })

  it('an empty board says so', async () => {
    getCodeProcess.mockResolvedValue(view(run({ items: [] })))
    render(<ProcessPane {...props} />)
    expect(await screen.findByTestId('process-board-empty')).toBeInTheDocument()
  })

  it('cancel needs a second click', async () => {
    getCodeProcess.mockResolvedValue(view(run()))
    render(<ProcessPane {...props} />)
    await userEvent.click(await screen.findByRole('button', { name: 'Cancel' }))
    expect(cancelCodeProcess).not.toHaveBeenCalled()
    cancelCodeProcess.mockResolvedValue(view(run({ status: 'cancelled' })))
    await userEvent.click(screen.getByRole('button', { name: 'Cancel run' }))
    expect(await screen.findByText('Cancelled')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Start a new run' })).toBeInTheDocument()
  })

  it('interrupted shows Continue, disabled while the container is stopped', async () => {
    getCodeProcess.mockResolvedValue(view(run({ status: 'interrupted' })))
    const { rerender } = render(<ProcessPane {...props} running={false} />)
    expect(await screen.findByText('Interrupted: the server restarted while agents worked')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Continue' })).toBeDisabled()
    rerender(<ProcessPane {...props} />)
    continueCodeProcess.mockResolvedValue(view(run()))
    await userEvent.click(screen.getByRole('button', { name: 'Continue' }))
    expect(continueCodeProcess).toHaveBeenCalledWith('s1')
    expect(await screen.findByRole('button', { name: 'Pause' })).toBeInTheDocument()
  })

  it('an interrupted run with a reason says why, and Continue resumes it', async () => {
    getCodeProcess.mockResolvedValue(view(run({ status: 'interrupted', interruptReason: 'recovery refused: the owner is no longer a member of the team' })))
    render(<ProcessPane {...props} />)
    expect(await screen.findByTestId('process-interrupted')).toHaveTextContent('Interrupted: recovery refused: the owner is no longer a member of the team')
    continueCodeProcess.mockResolvedValue(view(run()))
    await userEvent.click(screen.getByRole('button', { name: 'Continue' }))
    expect(continueCodeProcess).toHaveBeenCalledWith('s1')
  })

  it('shows a recent recovery, restarted badges and collapsed cancelled items', async () => {
    const recoveredAt = new Date(Date.now() - 60_000).toISOString()
    getCodeProcess.mockResolvedValue(view(run({
      recoveredAt, recoveries: 1,
      handoffs: [{ id: 'H-2', role: 'writer', items: ['DRAFT-2'], status: 'pending', attempt: 1, interrupted: true, recoveries: 1 }],
      items: [
        item('DRAFT-1', 'DRAFT', 'done'),
        item('DRAFT-2', 'DRAFT', 'assigned'),
        item('CHK-1', 'CHECK', 'cancelled', { answer: 'cancelled: duplicate review' }),
      ],
    })))
    render(<ProcessPane {...props} />)
    expect(await screen.findByTestId('process-recovered')).toHaveTextContent('Recovered after a server restart · 1 handoff restarted')
    expect(within(screen.getByTestId('process-item-DRAFT-2')).getByTestId('process-item-restarted')).toHaveTextContent('restarted (attempt 2)')
    expect(within(screen.getByTestId('process-item-DRAFT-1')).queryByTestId('process-item-restarted')).toBeNull()
    const groups = within(screen.getByTestId('process-board')).getAllByRole('region').map(r => r.getAttribute('aria-label'))
    expect(groups).toEqual(['In progress', 'Done', 'Cancelled'])
    expect(screen.queryByTestId('process-item-CHK-1')).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Cancelled (1)' }))
    expect(within(screen.getByTestId('process-item-CHK-1')).getByTestId('process-item-answer')).toHaveTextContent('cancelled: duplicate review')
  })

  it('a working agent shows elapsed time, last action and files changed', async () => {
    getCodeProcess.mockResolvedValue(view(run({
      handoffs: [{
        id: 'H-2', role: 'writer', items: ['DRAFT-2'], status: 'running', attempt: 1, elapsedSeconds: 12 * 60 + 5,
        progress: { actions: ['shell_command: npm test', 'edit_file: src/auth.ts'], changes: ' src/auth.ts | 40 +++\n 7 files changed, 40 insertions(+)', updatedAt: '2026-01-01T00:00:00Z' },
      }],
    })))
    render(<ProcessPane {...props} />)
    const status = await screen.findByTestId('process-role-status-writer')
    expect(status).toHaveTextContent('working · 12 min · edit_file: src/auth.ts · 7 files changed')
    expect(status.getAttribute('title')).toContain('shell_command: npm test')
  })

  it('a working agent without progress shows only its elapsed time, and stopping when asked', async () => {
    getCodeProcess.mockResolvedValue(view(run({
      handoffs: [{ id: 'H-2', role: 'writer', items: ['DRAFT-2'], status: 'running', attempt: 2, elapsedSeconds: 200, stopRequested: 'redirect', stopReason: 'Use API keys', recoveries: 1, interrupted: true }],
    })))
    render(<ProcessPane {...props} />)
    expect(await screen.findByTestId('process-role-status-writer')).toHaveTextContent('working · 3 min · stopping…')
    const row = within(screen.getByTestId('process-item-DRAFT-2'))
    expect(row.getByTestId('process-item-stopping')).toHaveTextContent('stopping…')
    expect(row.getByTestId('process-item-stopping')).toHaveAttribute('title', 'Use API keys')
    expect(row.queryByTestId('process-item-restarted')).toBeNull()
  })

  it('a redirected item shows the badge with the correction as title', async () => {
    getCodeProcess.mockResolvedValue(view(run({
      handoffs: [{ id: 'H-2', role: 'writer', items: ['DRAFT-2'], status: 'pending', attempt: 1, redirects: 1, redirect: 'Use API keys, not OAuth', recoveries: 1 }],
      items: [item('DRAFT-2', 'DRAFT', 'assigned')],
    })))
    render(<ProcessPane {...props} />)
    const badge = await screen.findByTestId('process-item-redirected')
    expect(badge).toHaveTextContent('redirected by the Orchestrator')
    expect(badge).toHaveAttribute('title', 'Use API keys, not OAuth')
    expect(screen.queryByTestId('process-item-restarted')).toBeNull()
  })

  it('a pending gate shows the approval card instead of the waiting banner, and decided gates under Approvals', async () => {
    const gate = (id: string, status: 'pending' | 'approved' | 'changes_requested' | 'superseded', extra = {}) => ({
      id, spec: 'draft', kind: 'DRAFT', kindLabel: 'Draft', item: 'DRAFT-1', status, reason: 'The draft must be approved.', approver: 'editor',
      blocks: ['CHECK'], documents: [{ path: 'docs/haiku/draft.md', exists: true, changed: true }], raisedAt: '2026-01-01T00:00:00Z',
      decidedAt: status === 'pending' ? undefined : '2026-01-02T00:00:00Z', ...extra,
    })
    getCodeProcess.mockResolvedValue(view(run({
      status: 'waiting_user', waitingUser: true,
      gates: [gate('G-1', 'changes_requested', { feedback: 'Shorter' }), gate('G-2', 'superseded'), gate('G-3', 'pending')],
      pendingGates: 1,
    })))
    render(<ProcessPane {...props} />)
    const section = await screen.findByTestId('process-gates')
    const card = within(section).getByTestId('process-gate-card')
    expect(card).toHaveAttribute('data-gate', 'G-3')
    expect(card).toHaveTextContent('Approval needed · Draft')
    expect(card).toHaveTextContent('Approver: editor')
    expect(card).toHaveTextContent('changed since approval')
    expect(screen.queryByTestId('process-waiting-user')).toBeNull()
    expect(within(screen.getByTestId('process-item-DRAFT-1')).getByTestId('process-item-awaiting-approval')).toHaveAttribute('title', 'Gate G-3')
    await userEvent.click(screen.getByTestId('process-gate-history'))
    const list = screen.getByTestId('process-gate-history-list')
    expect(list).toHaveTextContent('Draft · changes requested: Shorter')
    expect(list).toHaveTextContent('Draft · replaced by a newer version')
  })

  it('without gates the waiting banner and board are unchanged', async () => {
    getCodeProcess.mockResolvedValue(view(run({ status: 'waiting_user', waitingUser: true })))
    render(<ProcessPane {...props} />)
    expect(await screen.findByTestId('process-waiting-user')).toBeInTheDocument()
    expect(screen.queryByTestId('process-gates')).toBeNull()
    expect(screen.queryByTestId('process-gate-history')).toBeNull()
    expect(screen.queryByTestId('process-item-awaiting-approval')).toBeNull()
  })

  it('formats elapsed time', () => {
    expect(fmtElapsed(30)).toBe('<1 min')
    expect(fmtElapsed(180)).toBe('3 min')
    expect(fmtElapsed(3 * 3600 + 25 * 60)).toBe('3h 25m')
  })

  it('an old recovery is not shown', async () => {
    getCodeProcess.mockResolvedValue(view(run({ recoveredAt: '2020-01-01T00:00:00Z', recoveries: 1 })))
    render(<ProcessPane {...props} />)
    await screen.findByTestId('process-board')
    expect(screen.queryByTestId('process-recovered')).toBeNull()
  })

  it('failed shows the error and a prefilled new-run form', async () => {
    getCodeProcess.mockResolvedValue(view(run({ status: 'failed', error: 'the Orchestrator took too many turns' })))
    render(<ProcessPane {...props} />)
    expect(await screen.findByRole('alert')).toHaveTextContent('Failed: the Orchestrator took too many turns')
    await userEvent.click(screen.getByRole('button', { name: 'Start a new run' }))
    expect(screen.getByRole('textbox', { name: 'Factory request' })).toHaveValue('Write a haiku')
  })

  it('delivered links the PR, or says in the sandbox for standalone sessions', async () => {
    getCodeProcess.mockResolvedValue(view(run({ status: 'delivered', prUrl: 'https://github.com/o/r/pull/1' })))
    const { unmount } = render(<ProcessPane {...props} />)
    expect(await screen.findByTestId('process-pr-link')).toHaveAttribute('href', 'https://github.com/o/r/pull/1')
    unmount()
    getCodeProcess.mockResolvedValue(view(run({ status: 'delivered', standalone: true, branch: undefined })))
    render(<ProcessPane {...props} />)
    expect(await screen.findByTestId('process-delivered')).toHaveTextContent('Delivered in the sandbox')
  })

  it('shows the Delivery Dossier under a delivered run, and none for runs without one', async () => {
    const dossier = { delivery: 1, request: 'Write a haiku', track: 'piece', pack: 'Writing desk', packVersion: '3', packDigest: 'd', outcome: 'in_place' as const,
      startedAt: '2026-01-01T00:00:00Z', deliveredAt: '2026-01-01T00:10:00Z', leadSeconds: 600, usage, orchestrator: { turns: 2, usage },
      items: [{ id: 'DRAFT-1', kind: 'DRAFT', kindLabel: 'Draft', title: 'Draft item', ownerName: 'Writer' }] }
    getCodeProcess.mockResolvedValue(view(run({ status: 'delivered', standalone: true, dossier })))
    const { unmount } = render(<ProcessPane {...props} />)
    const card = await screen.findByTestId('dossier-card')
    expect(card).toHaveTextContent('Delivered in the sandbox')
    expect(card).toHaveTextContent('Draft item')
    unmount()
    getCodeProcess.mockResolvedValue(view(run({ status: 'delivered' })))
    render(<ProcessPane {...props} />)
    await screen.findByTestId('process-delivered')
    expect(screen.queryByTestId('dossier-card')).toBeNull()
  })

  it('scrolls to the Dossier when the chat link asks for it', async () => {
    const dossier = { delivery: 1, request: 'Write a haiku', track: 'piece', pack: 'Writing desk', packVersion: '3', packDigest: 'd', outcome: 'in_place' as const,
      startedAt: '', deliveredAt: '', leadSeconds: 60, usage, orchestrator: { turns: 1, usage } }
    const scroll = vi.fn()
    Element.prototype.scrollIntoView = scroll
    getCodeProcess.mockResolvedValue(view(run({ status: 'delivered', standalone: true, dossier })))
    const { rerender } = render(<ProcessPane {...props} />)
    await screen.findByTestId('process-dossier')
    expect(scroll).not.toHaveBeenCalled()
    rerender(<ProcessPane {...props} dossierSignal={1} />)
    await waitFor(() => expect(scroll).toHaveBeenCalled())
  })

  it('expands an earlier run\'s dossier', async () => {
    const dossier = { delivery: 1, request: 'Older request', track: 'piece', pack: 'Writing desk', packVersion: '3', packDigest: 'd', outcome: 'in_place' as const,
      startedAt: '2026-01-01T00:00:00Z', deliveredAt: '2026-01-01T00:10:00Z', leadSeconds: 600, usage, orchestrator: { turns: 1, usage },
      items: [{ id: 'DRAFT-9', kind: 'DRAFT', kindLabel: 'Draft', title: 'Old draft' }] }
    getCodeProcess.mockResolvedValue(view(null, [{ id: 'old', request: 'Older request', status: 'delivered', dossier }]))
    render(<ProcessPane {...props} />)
    await userEvent.click(await screen.findByRole('button', { name: /Earlier runs \(1\)/ }))
    expect(screen.queryByTestId('dossier-card')).toBeNull()
    await userEvent.click(screen.getByTestId('history-dossier-toggle'))
    expect(screen.getByTestId('dossier-card')).toHaveTextContent('Old draft')
  })

  it('lists earlier runs collapsed', async () => {
    getCodeProcess.mockResolvedValue(view(null, [{ id: 'old', request: 'Older request', status: 'delivered', finishedAt: '2026-01-01T00:00:00Z' }]))
    render(<ProcessPane {...props} />)
    const toggle = await screen.findByRole('button', { name: /Earlier runs \(1\)/ })
    expect(screen.queryByText('Older request')).toBeNull()
    await userEvent.click(toggle)
    expect(screen.getByText('Older request')).toBeInTheDocument()
  })

  it('polls every 3 s while running and every 15 s otherwise', async () => {
    vi.useFakeTimers()
    getCodeProcess.mockResolvedValue(view(run()))
    render(<ProcessPane {...props} />)
    await act(async () => { await Promise.resolve() })
    expect(getCodeProcess).toHaveBeenCalledTimes(1)
    await act(async () => { vi.advanceTimersByTime(PROCESS_POLL_ACTIVE_MS) })
    expect(getCodeProcess).toHaveBeenCalledTimes(2)
    getCodeProcess.mockResolvedValue(view(run({ status: 'delivered' })))
    await act(async () => { vi.advanceTimersByTime(PROCESS_POLL_ACTIVE_MS) })
    await act(async () => { await Promise.resolve() })
    const n = getCodeProcess.mock.calls.length
    await act(async () => { vi.advanceTimersByTime(PROCESS_POLL_ACTIVE_MS) })
    expect(getCodeProcess).toHaveBeenCalledTimes(n)
    await act(async () => { vi.advanceTimersByTime(PROCESS_POLL_IDLE_MS) })
    expect(getCodeProcess.mock.calls.length).toBeGreaterThan(n)
    vi.useRealTimers()
    await waitFor(() => expect(screen.getByTestId('process-delivered')).toBeInTheDocument())
  })
})
