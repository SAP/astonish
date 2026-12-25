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

const proposal = { id: 'P-1', role: { id: 'writer', name: 'Writer', description: 'Writes', toolGroups: ['web'] }, status: 'pending' as const, at: '' }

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
    expect(screen.getByText('browser')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Open conversation' }))
    expect(onOpenRole).toHaveBeenCalledWith('researcher')
    await userEvent.click(screen.getByRole('button', { name: 'Edit in chat' }))
    expect(onEditInChat).toHaveBeenCalledWith('Please update the Researcher: ')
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
