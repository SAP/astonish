import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { BotApiError } from '@/api/bots'
import { fromCodeRun } from '@/code/agentView'
import { makeDoneWorksRun, makeItem, makeTeam, makeWorksRun } from './fixtures'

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

  it("uses the pack's folder name in the confirmation", async () => {
    renderBoard(makeWorksRun({ artifactsDir: 'deliverables' }))
    await userEvent.click(screen.getByTestId('bot-work-delete-porto'))
    expect(screen.getByTestId('bot-work-confirm-porto')).toHaveTextContent('deliverables/porto/')
  })

  it("opens a specialist's conversation for one work", async () => {
    const onOpenWorkRole = vi.fn()
    renderBoard(undefined, { onOpenWorkRole })
    await userEvent.click(within(screen.getByTestId('bot-work-lisbon')).getByRole('button', { name: 'Open Researcher conversation' }))
    expect(onOpenWorkRole).toHaveBeenCalledWith('researcher', 'lisbon')
  })

  describe('Code Cloud requests', () => {
    const code = (id: string, status: Parameters<typeof makeItem>[2], external: Record<string, unknown>) =>
      ({ ...makeItem(id, undefined, status, `Code Cloud · ${id}`), owner: '', external: { type: 'code', sessionId: `cs-${id}`, ...external } })

    it('lists them on top with target, mode, state and the link', () => {
      const run = makeWorksRun()
      run.items = [...run.items, code('TK-9', 'active', { name: 'new session', mode: 'factory', process: 'software-dev', state: 'needs_approval', note: 'gates:G-1' }) as never]
      renderBoard(run)
      const section = screen.getByTestId('bot-code-requests')
      const works = screen.getByTestId('bot-works')
      expect(works.firstElementChild).toBe(section)
      expect(within(section).getByTestId('process-item-external-target-TK-9')).toHaveTextContent('New session')
      expect(within(section).getByTestId('process-item-external-mode-TK-9')).toHaveTextContent('Factory · software-dev')
      const state = within(section).getByTestId('process-item-external-state-TK-9')
      expect(state).toHaveTextContent('Needs your approval')
      expect(state).toHaveAttribute('data-state', 'needs_approval')
      expect(within(section).getByRole('link', { name: /Open in Code Cloud/ })).toHaveAttribute('href', '#/code/s/cs-TK-9')
    })

    it('is hidden without Code Cloud requests', () => {
      renderBoard()
      expect(screen.queryByTestId('bot-code-requests')).toBeNull()
    })

    it('shows done and failed states and folds older finished requests', async () => {
      const run = makeWorksRun({ items: [
        code('TK-1', 'done', { mode: 'normal', state: 'done' }),
        code('TK-2', 'cancelled', { mode: 'normal', state: 'failed' }),
        code('TK-3', 'done', { mode: 'normal', state: 'done' }),
        code('TK-4', 'done', { mode: 'normal', state: 'delivered' }),
        code('TK-5', 'active', { mode: 'normal', state: 'working' }),
      ] as never, works: [] })
      renderBoard(run)
      const section = screen.getByTestId('bot-code-requests')
      const rows = within(section).getAllByTestId(/^process-item-TK-\d$/).map(el => el.getAttribute('data-testid'))
      expect(rows).toEqual(['process-item-TK-5', 'process-item-TK-4', 'process-item-TK-3', 'process-item-TK-2'])
      expect(within(section).getByTestId('process-item-external-state-TK-2')).toHaveTextContent('Failed')
      expect(within(section).getByTestId('process-item-external-state-TK-4')).toHaveTextContent('Delivered')
      expect(within(section).getByTestId('process-item-external-mode-TK-5')).toHaveTextContent('Normal')
      await userEvent.click(within(section).getByTestId('bot-code-requests-earlier'))
      expect(within(section).getByTestId('process-item-external-state-TK-1')).toHaveTextContent('Done')
    })
  })
})
