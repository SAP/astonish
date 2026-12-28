import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { BotApiError } from '@/api/bots'
import { fromCodeRun } from '@/code/agentView'
import { makeDoneWorksRun, makeTeam, makeWorksRun } from './fixtures'

const deleteBotWork = vi.fn()
vi.mock('@/api/bots', async (orig) => ({
  ...(await orig<typeof import('@/api/bots')>()),
  deleteBotWork: (...a: unknown[]) => deleteBotWork(...a),
}))

import BotWorksBoard from '../BotWorksBoard'

const renderBoard = (run = makeWorksRun(), extra: { onTeamView?: () => void; onOpenWorkRole?: (r: string, w: string) => void } = {}) =>
  render(<BotWorksBoard botId="b1" run={fromCodeRun(run)} leadLabel="Lead" emptyState={<p>empty</p>}
    onTeamView={extra.onTeamView ?? vi.fn()} onOpenWorkRole={extra.onOpenWorkRole} />)

describe('BotWorksBoard', () => {
  beforeEach(() => { deleteBotWork.mockReset() })

  it('groups tasks under their work, with General last and no Delete on it', () => {
    renderBoard()
    const lisbon = screen.getByTestId('bot-work-lisbon')
    expect(within(lisbon).getByText('Lisbon trip')).toBeInTheDocument()
    expect(within(lisbon).getByText('Plan Lisbon')).toBeInTheDocument()
    expect(within(lisbon).queryByText('Plan Porto')).toBeNull()
    expect(within(lisbon).getByText('0 of 1 done')).toBeInTheDocument()
    expect(within(lisbon).getByText('Active')).toBeInTheDocument()
    expect(within(screen.getByTestId('bot-work-porto')).getByText('Plan Porto')).toBeInTheDocument()
    const general = screen.getByTestId('bot-work-general')
    expect(within(general).getByText('General')).toBeInTheDocument()
    expect(within(general).queryByRole('button', { name: /Delete work/ })).toBeNull()
    const cards = screen.getByTestId('bot-works').querySelectorAll('[data-testid^="bot-work-"]:not([data-testid^="bot-work-body"])')
    expect(cards[cards.length - 1]).toHaveAttribute('data-testid', 'bot-work-general')
  })

  it('shows the empty state without items', () => {
    renderBoard(makeWorksRun({ items: [], works: [] }))
    expect(screen.getByText('empty')).toBeInTheDocument()
  })

  it('folds done works and pages them ten at a time', async () => {
    renderBoard(makeDoneWorksRun(12))
    const done = screen.getByTestId('bot-works-done')
    expect(done).toHaveTextContent('Done (12)')
    expect(screen.queryByTestId('bot-work-w1')).toBeNull()
    await userEvent.click(within(done).getByRole('button', { name: /Done \(12\)/ }))
    expect(screen.getByTestId('bot-work-w10')).toBeInTheDocument()
    expect(screen.queryByTestId('bot-work-w11')).toBeNull()
    await userEvent.click(screen.getByTestId('bot-works-more'))
    expect(screen.getByTestId('bot-work-w12')).toBeInTheDocument()
    expect(screen.queryByTestId('bot-works-more')).toBeNull()
  })

  it('deletes a work after confirmation and refreshes the board', async () => {
    const view = makeTeam()
    deleteBotWork.mockResolvedValue(view)
    const onTeamView = vi.fn()
    renderBoard(undefined, { onTeamView })
    await userEvent.click(screen.getByTestId('bot-work-delete-porto'))
    const confirm = screen.getByTestId('bot-work-confirm-porto')
    expect(confirm).toHaveTextContent('removed for good')
    expect(confirm).toHaveTextContent('outputs/porto/')
    await userEvent.click(within(confirm).getByRole('button', { name: 'Cancel' }))
    expect(screen.queryByTestId('bot-work-confirm-porto')).toBeNull()
    expect(deleteBotWork).not.toHaveBeenCalled()
    await userEvent.click(screen.getByTestId('bot-work-delete-porto'))
    await userEvent.click(within(screen.getByTestId('bot-work-confirm-porto')).getByRole('button', { name: /Delete work/ }))
    expect(deleteBotWork).toHaveBeenCalledWith('b1', 'porto')
    expect(onTeamView).toHaveBeenCalledWith(view)
  })

  it('shows the server refusal while an agent works', async () => {
    deleteBotWork.mockRejectedValue(new BotApiError('An agent is working on this work. Wait for its report or ask the Lead to stop it, then delete.', 409))
    const onTeamView = vi.fn()
    renderBoard(undefined, { onTeamView })
    await userEvent.click(screen.getByTestId('bot-work-delete-lisbon'))
    await userEvent.click(within(screen.getByTestId('bot-work-confirm-lisbon')).getByRole('button', { name: /Delete work/ }))
    expect(await screen.findByRole('alert')).toHaveTextContent('An agent is working on this work')
    expect(onTeamView).not.toHaveBeenCalled()
  })

  it('warns while a deleted work\'s files are still to be removed, and uses the pack\'s folder name', async () => {
    renderBoard(makeWorksRun({ pendingWorkCleanups: ['madrid'], artifactsDir: 'deliverables' }))
    expect(screen.getByTestId('bot-works-cleanup')).toHaveTextContent('Files of deleted work madrid could not be removed yet')
    await userEvent.click(screen.getByTestId('bot-work-delete-porto'))
    expect(screen.getByTestId('bot-work-confirm-porto')).toHaveTextContent('deliverables/porto/')
  })

  it("opens a specialist's conversation for one work", async () => {
    const onOpenWorkRole = vi.fn()
    renderBoard(undefined, { onOpenWorkRole })
    await userEvent.click(within(screen.getByTestId('bot-work-lisbon')).getByRole('button', { name: 'Open Researcher conversation' }))
    expect(onOpenWorkRole).toHaveBeenCalledWith('researcher', 'lisbon')
  })
})
