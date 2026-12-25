import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import type { CodeProcessGate } from '@/api/code'

const getCodeProcessGate = vi.fn()
const decideCodeProcessGate = vi.fn()
const getCodeProcess = vi.fn()
vi.mock('@/api/code', async (orig) => ({
  ...(await orig<typeof import('@/api/code')>()),
  getCodeProcessGate: (...a: unknown[]) => getCodeProcessGate(...a),
  decideCodeProcessGate: (...a: unknown[]) => decideCodeProcessGate(...a),
  getCodeProcess: (...a: unknown[]) => getCodeProcess(...a),
}))

import { CodeApiError } from '@/api/code'
import ProcessGateCard from '../ProcessGateCard'
import { lineDiff } from '../gateDiff'

const gate: CodeProcessGate = {
  id: 'G-2', spec: 'requirements', kind: 'REQ', kindLabel: 'Requirements', item: 'REQ-1', status: 'pending',
  reason: 'The requirements must be approved before development starts.', approver: 'requester', blocks: ['CODE'],
  documents: [{ path: 'docs/c/requirements.md', exists: true, changed: true }], raisedAt: '2026-01-01T00:00:00Z',
}
const view = { run: null, history: [] }

describe('ProcessGateCard', () => {
  beforeEach(() => {
    for (const m of [getCodeProcessGate, decideCodeProcessGate, getCodeProcess]) m.mockReset()
  })

  it('shows what needs approval and the changes since the last approval', async () => {
    getCodeProcessGate.mockResolvedValue({ gate, documents: [{ path: 'docs/c/requirements.md', exists: true, text: 'a\nc', approvedText: 'a\nb' }] })
    render(<ProcessGateCard sessionId="s1" gate={gate} onDecided={vi.fn()} />)
    const card = screen.getByTestId('process-gate-card')
    expect(card).toHaveTextContent('Approval needed · Requirements')
    expect(card).toHaveTextContent('G-2')
    expect(card).toHaveTextContent('Approver: requester')
    expect(card).toHaveTextContent('must be approved before development')
    expect(card).toHaveTextContent('requirements.md· changed since approval')
    await userEvent.click(screen.getByTestId('process-gate-toggle'))
    const diff = await screen.findByTestId('process-gate-diff')
    expect(getCodeProcessGate).toHaveBeenCalledWith('s1', 'G-2')
    expect(within(diff).getByText('− b', { exact: false })).toHaveAttribute('data-diff', 'del')
    expect(within(diff).getByText('+ c', { exact: false })).toHaveAttribute('data-diff', 'add')
  })

  it('a first approval shows the full document, and a failed load offers Retry', async () => {
    getCodeProcessGate.mockRejectedValueOnce(new Error('offline'))
    render(<ProcessGateCard sessionId="s1" gate={{ ...gate, documents: [{ path: 'docs/c/requirements.md', exists: true, new: true }] }} onDecided={vi.fn()} />)
    expect(screen.getByTestId('process-gate-toggle')).toHaveTextContent('Show document')
    await userEvent.click(screen.getByTestId('process-gate-toggle'))
    expect(await screen.findByTestId('process-gate-detail-error')).toHaveTextContent('offline')
    getCodeProcessGate.mockResolvedValue({ gate, documents: [{ path: 'docs/c/requirements.md', exists: true, text: '# Requirements', approvedText: '' }] })
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(await screen.findByTestId('process-gate-diff')).toHaveTextContent('# Requirements')
    expect(screen.queryByTestId('process-gate-truncated')).not.toBeInTheDocument()
  })

  it('says when only the start of a long document is shown', async () => {
    getCodeProcessGate.mockResolvedValue({ gate, documents: [{ path: 'docs/c/requirements.md', exists: true, text: 'a\nc', approvedText: 'a\nb', truncated: true }] })
    render(<ProcessGateCard sessionId="s1" gate={gate} onDecided={vi.fn()} />)
    await userEvent.click(screen.getByTestId('process-gate-toggle'))
    expect(await screen.findByTestId('process-gate-truncated')).toHaveTextContent('Only the start of the document is shown')
  })

  it('Approve decides the gate', async () => {
    decideCodeProcessGate.mockResolvedValue(view)
    const onDecided = vi.fn()
    render(<ProcessGateCard sessionId="s1" gate={gate} onDecided={onDecided} />)
    await userEvent.click(screen.getByTestId('process-gate-approve'))
    expect(decideCodeProcessGate).toHaveBeenCalledWith('s1', 'G-2', { decision: 'approve' })
    await waitFor(() => expect(onDecided).toHaveBeenCalledWith(view))
  })

  it('Request changes needs feedback before Send', async () => {
    decideCodeProcessGate.mockResolvedValue(view)
    render(<ProcessGateCard sessionId="s1" gate={gate} onDecided={vi.fn()} />)
    await userEvent.click(screen.getByTestId('process-gate-request-changes'))
    const send = screen.getByTestId('process-gate-send')
    expect(send).toBeDisabled()
    await userEvent.type(screen.getByLabelText('What should change?'), '   ')
    expect(send).toBeDisabled()
    await userEvent.type(screen.getByLabelText('What should change?'), 'Add guest checkout')
    expect(send).toBeEnabled()
    await userEvent.click(send)
    expect(decideCodeProcessGate).toHaveBeenCalledWith('s1', 'G-2', { decision: 'request_changes', feedback: 'Add guest checkout' })
  })

  it('a gate decided elsewhere says so and reloads the view', async () => {
    decideCodeProcessGate.mockRejectedValue(new CodeApiError('this approval was already decided', 409))
    getCodeProcess.mockResolvedValue(view)
    const onDecided = vi.fn()
    render(<ProcessGateCard sessionId="s1" gate={gate} onDecided={onDecided} />)
    await userEvent.click(screen.getByTestId('process-gate-approve'))
    expect(await screen.findByTestId('process-gate-error')).toHaveTextContent('This approval was already decided')
    await waitFor(() => expect(onDecided).toHaveBeenCalledWith(view))
  })
})

describe('lineDiff', () => {
  it('marks kept, removed and added lines', () => {
    expect(lineDiff('a\nb\nc', 'a\nc\nd')).toEqual([
      { kind: 'same', text: 'a' }, { kind: 'del', text: 'b' }, { kind: 'same', text: 'c' }, { kind: 'add', text: 'd' },
    ])
    expect(lineDiff('', 'x')).toEqual([{ kind: 'add', text: 'x' }])
    expect(lineDiff('x', 'x')).toEqual([{ kind: 'same', text: 'x' }])
  })

  it('falls back for very long texts', () => {
    const long = Array.from({ length: 1501 }, (_, i) => String(i)).join('\n')
    const d = lineDiff(long, 'y')
    expect(d.length).toBe(1502)
    expect(d[1501]).toEqual({ kind: 'add', text: 'y' })
  })
})
