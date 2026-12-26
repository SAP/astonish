import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { fromCodeRun } from '@/code/agentView'
import { makeRun, makeTeam } from './fixtures'

const decideBotProposal = vi.fn()
vi.mock('@/api/bots', async (orig) => ({
  ...(await orig<typeof import('@/api/bots')>()),
  decideBotProposal: (...a: unknown[]) => decideBotProposal(...a),
}))

import BotTeamPanel, { BOT_TEAM_EMPTY } from '../BotTeamPanel'

const proposal = { id: 'P-1', role: { id: 'writer', name: 'Writer', description: 'Writes', instructions: 'Write **clear** drafts.', toolGroups: ['web'] }, status: 'pending' as const, at: '' }

describe('BotTeamPanel', () => {
  beforeEach(() => { decideBotProposal.mockReset().mockResolvedValue(makeTeam()) })

  it('shows the empty state with only the Employee', () => {
    render(<BotTeamPanel botId="b1" run={null} proposals={[]} onOpenRole={vi.fn()} onEditInChat={vi.fn()} onTeamView={vi.fn()} />)
    expect(screen.getByTestId('bot-team-lead')).toHaveTextContent('Employee')
    expect(screen.getByText(BOT_TEAM_EMPTY)).toBeInTheDocument()
    expect(BOT_TEAM_EMPTY).toBe('Only the Employee so far; it will suggest specialists as your requests grow.')
  })

  it('renders roles; Open conversation and Edit in chat call back', async () => {
    const onOpenRole = vi.fn()
    const onEditInChat = vi.fn()
    const approved = { ...proposal, role: { ...proposal.role, id: 'researcher', name: 'Researcher', toolGroups: ['browser'] }, status: 'approved' as const }
    render(<BotTeamPanel botId="b1" run={fromCodeRun(makeRun())} proposals={[approved]} onOpenRole={onOpenRole} onEditInChat={onEditInChat} onTeamView={vi.fn()} />)
    expect(screen.getByTestId('bot-team-role-status-researcher')).toHaveTextContent('running · 2 turns · 1.5k tok')
    // The Employee chooses tools and model: the panel never shows them.
    expect(screen.queryByText('browser')).toBeNull()
    expect(screen.queryByLabelText('Tool groups')).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Open conversation' }))
    expect(onOpenRole).toHaveBeenCalledWith('researcher')
    await userEvent.click(screen.getByRole('button', { name: 'Edit in chat' }))
    expect(onEditInChat).toHaveBeenCalledWith('Please update the Researcher: ')
  })

  it('shows how a specialist works, collapsed until asked', async () => {
    const run = fromCodeRun(makeRun())
    run.pack.roles = [{ id: 'researcher', name: 'Researcher', description: 'Finds sources', instructions: 'Search primary sources.\n\n- Cite every claim' }]
    render(<BotTeamPanel botId="b1" run={run} proposals={[]} onOpenRole={vi.fn()} onEditInChat={vi.fn()} onTeamView={vi.fn()} />)
    expect(screen.getByText('Finds sources')).toBeInTheDocument()
    expect(screen.queryByTestId('role-brief-text-researcher')).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: /How it works/ }))
    const text = screen.getByTestId('role-brief-text-researcher')
    expect(text).toHaveTextContent('Search primary sources.')
    expect(text).toHaveTextContent('Cite every claim')
  })

  it('a role without instructions has no How it works toggle', () => {
    const run = fromCodeRun(makeRun())
    run.pack.roles = [{ id: 'researcher', name: 'Researcher' }]
    render(<BotTeamPanel botId="b1" run={run} proposals={[]} onOpenRole={vi.fn()} onEditInChat={vi.fn()} onTeamView={vi.fn()} />)
    expect(screen.queryByRole('button', { name: /How it works/ })).toBeNull()
  })

  it('a proposal shows how the specialist would work, not its tools', async () => {
    render(<BotTeamPanel botId="b1" run={null} proposals={[proposal]} onOpenRole={vi.fn()} onEditInChat={vi.fn()} onTeamView={vi.fn()} />)
    expect(screen.queryByText('web')).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: /How it works/ }))
    expect(screen.getByTestId('role-brief-text-proposal-P-1')).toHaveTextContent('Write clear drafts.')
  })

  it('Approve and Skip decide a pending proposal', async () => {
    const onTeamView = vi.fn()
    render(<BotTeamPanel botId="b1" run={null} proposals={[proposal]} onOpenRole={vi.fn()} onEditInChat={vi.fn()} onTeamView={onTeamView} />)
    await userEvent.click(screen.getByRole('button', { name: /Approve/ }))
    expect(decideBotProposal).toHaveBeenCalledWith('b1', 'P-1', 'approve')
    expect(onTeamView).toHaveBeenCalled()
    await userEvent.click(screen.getByRole('button', { name: /Skip/ }))
    expect(decideBotProposal).toHaveBeenCalledWith('b1', 'P-1', 'reject')
  })
})
