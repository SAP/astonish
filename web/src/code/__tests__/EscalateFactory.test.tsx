import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

const startCodeProcess = vi.fn()
vi.mock('@/api/code', async (orig) => ({
  ...(await orig<typeof import('@/api/code')>()),
  startCodeProcess: (...a: unknown[]) => startCodeProcess(...a),
  listCodeProcessPacks: vi.fn().mockResolvedValue({ defaultPackId: 'sd', packs: [{ id: 'sd', name: 'SD', version: '1', digest: 'd', tracks: [{ id: 'bug', description: '' }] }] }),
}))

import EscalateFactory from '../EscalateFactory'

describe('EscalateFactory', () => {
  beforeEach(() => { startCodeProcess.mockReset().mockResolvedValue({ run: null, history: [] }) })

  it('starts a run from the conversation without a request when the note is empty', async () => {
    const onStarted = vi.fn()
    render(<EscalateFactory sessionId="s1" onStarted={onStarted} />)
    await userEvent.click(screen.getByTestId('escalate-open'))
    await userEvent.click(screen.getByTestId('escalate-start'))
    await waitFor(() => expect(onStarted).toHaveBeenCalled())
    expect(startCodeProcess).toHaveBeenCalledWith('s1', { fromConversation: true })
  })

  it('sends the note and the track', async () => {
    render(<EscalateFactory sessionId="s1" onStarted={vi.fn()} />)
    await userEvent.click(screen.getByTestId('escalate-open'))
    await userEvent.type(screen.getByLabelText('Factory note'), 'Finish the toggle')
    await screen.findByRole('option', { name: /bug/i })
    await userEvent.selectOptions(screen.getByLabelText('Track'), 'bug')
    await userEvent.click(screen.getByTestId('escalate-start'))
    await waitFor(() => expect(startCodeProcess).toHaveBeenCalledWith('s1', { fromConversation: true, request: 'Finish the toggle', track: 'bug' }))
  })

  it('shows an error and keeps the form open', async () => {
    startCodeProcess.mockRejectedValueOnce(new Error('this session has no conversation to take over'))
    const onStarted = vi.fn()
    render(<EscalateFactory sessionId="s1" onStarted={onStarted} />)
    await userEvent.click(screen.getByTestId('escalate-open'))
    await userEvent.click(screen.getByTestId('escalate-start'))
    expect(await screen.findByRole('alert')).toHaveTextContent('no conversation')
    expect(screen.getByTestId('escalate-start')).toBeInTheDocument()
    expect(onStarted).not.toHaveBeenCalled()
  })

  it('disables Start with the reason', async () => {
    render(<EscalateFactory sessionId="s1" disabledReason="Resume the session first" onStarted={vi.fn()} />)
    await userEvent.click(screen.getByTestId('escalate-open'))
    expect(screen.getByTestId('escalate-start')).toBeDisabled()
    expect(screen.getByText('Resume the session first')).toBeInTheDocument()
  })
})
