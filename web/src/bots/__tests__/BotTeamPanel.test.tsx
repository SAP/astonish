import { createPortal } from 'react-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { fromCodeRun } from '@/code/agentView'
import { makeRun, makeTeam } from './fixtures'

const decideBotProposal = vi.fn()
const setBotLeadModel = vi.fn()
const setBotRoleModel = vi.fn()
vi.mock('@/api/bots', async (orig) => ({
  ...(await orig<typeof import('@/api/bots')>()),
  decideBotProposal: (...a: unknown[]) => decideBotProposal(...a),
  setBotLeadModel: (...a: unknown[]) => setBotLeadModel(...a),
  setBotRoleModel: (...a: unknown[]) => setBotRoleModel(...a),
}))
const fetchAvailableProviders = vi.fn()
vi.mock('@/api/studioChat', async (orig) => ({
  ...(await orig<typeof import('@/api/studioChat')>()),
  fetchAvailableProviders: () => fetchAvailableProviders(),
}))
// The model browser: one button that picks gpt-y.
vi.mock('@/components/ProviderModelSelector', () => ({
  default: ({ isOpen, onSelect }: { isOpen: boolean; onSelect: (id: string) => void }) =>
    isOpen ? createPortal(<div role="dialog" data-slot="dialog-content"><button type="button" onClick={() => onSelect('gpt-y')}>pick gpt-y</button></div>, document.body) : null,
}))

import BotTeamPanel, { BOT_TEAM_EMPTY } from '../BotTeamPanel'

const proposal = { id: 'P-1', role: { id: 'writer', name: 'Writer', description: 'Writes', instructions: 'Write **clear** drafts.', toolGroups: ['web'] }, status: 'pending' as const, at: '' }

describe('BotTeamPanel', () => {
  beforeEach(() => {
    decideBotProposal.mockReset().mockResolvedValue(makeTeam())
    setBotLeadModel.mockReset().mockResolvedValue(makeTeam())
    setBotRoleModel.mockReset().mockResolvedValue(makeTeam())
    fetchAvailableProviders.mockReset().mockResolvedValue(['anthropic', 'openai'])
  })

  it('shows the empty state with only the Lead', () => {
    render(<BotTeamPanel botId="b1" run={null} proposals={[]} onOpenRole={vi.fn()} onEditInChat={vi.fn()} onTeamView={vi.fn()} />)
    expect(screen.getByTestId('bot-team-lead')).toHaveTextContent('Lead')
    expect(screen.getByText(BOT_TEAM_EMPTY)).toBeInTheDocument()
    expect(BOT_TEAM_EMPTY).toBe('Only the Lead so far; it will suggest specialists as your requests grow.')
  })

  it('renders roles; Open conversation and Edit in chat call back', async () => {
    const onOpenRole = vi.fn()
    const onEditInChat = vi.fn()
    const approved = { ...proposal, role: { ...proposal.role, id: 'researcher', name: 'Researcher', toolGroups: ['browser'] }, status: 'approved' as const }
    render(<BotTeamPanel botId="b1" run={fromCodeRun(makeRun())} proposals={[approved]} onOpenRole={onOpenRole} onEditInChat={onEditInChat} onTeamView={vi.fn()} />)
    expect(screen.getByTestId('bot-team-role-status-researcher')).toHaveTextContent('running · 2 turns · 1.5k tok')
    // The Lead chooses tools: the panel never shows them.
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

  it('shows a model chip on the Lead and every agent', () => {
    const run = fromCodeRun(makeRun())
    run.pack.roles = [{ id: 'researcher', name: 'Researcher', provider: 'openai', model: 'gpt-x' }, { id: 'writer', name: 'Writer' }]
    const lead = { provider: '', model: '', effectiveProvider: 'anthropic', effectiveModel: 'claude' }
    render(<BotTeamPanel botId="b1" run={run} proposals={[]} lead={lead} onOpenRole={vi.fn()} onEditInChat={vi.fn()} onTeamView={vi.fn()} />)
    expect(screen.getByRole('button', { name: 'Model for Lead: Default · anthropic/claude' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Model for Researcher: openai · gpt-x' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Model for Writer: Default · anthropic/claude' })).toBeInTheDocument()
  })

  it('choosing an agent model saves it and applies the view', async () => {
    const onTeamView = vi.fn()
    const view = makeTeam()
    setBotRoleModel.mockResolvedValue(view)
    const run = fromCodeRun(makeRun())
    run.pack.roles = [{ id: 'researcher', name: 'Researcher', provider: 'openai', model: 'gpt-x' }]
    render(<BotTeamPanel botId="b1" run={run} proposals={[]} onOpenRole={vi.fn()} onEditInChat={vi.fn()} onTeamView={onTeamView} />)
    await userEvent.click(screen.getByRole('button', { name: /Model for Researcher/ }))
    await userEvent.click(await screen.findByTitle('Browse models'))
    await userEvent.click(screen.getByRole('button', { name: 'pick gpt-y' }))
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(setBotRoleModel).toHaveBeenCalledWith('b1', 'researcher', 'openai', 'gpt-y')
    expect(onTeamView).toHaveBeenCalledWith(view)
  })

  it('Use default clears the Lead model', async () => {
    const onTeamView = vi.fn()
    const lead = { provider: 'openai', model: 'gpt-lead', effectiveProvider: 'openai', effectiveModel: 'gpt-lead' }
    render(<BotTeamPanel botId="b1" run={null} proposals={[]} lead={lead} onOpenRole={vi.fn()} onEditInChat={vi.fn()} onTeamView={onTeamView} />)
    await userEvent.click(screen.getByRole('button', { name: 'Model for Lead: openai · gpt-lead' }))
    await userEvent.click(await screen.findByRole('button', { name: /Use default/ }))
    expect(setBotLeadModel).toHaveBeenCalledWith('b1', '', '')
    expect(onTeamView).toHaveBeenCalled()
  })

  it('a failed save shows the error inline on that row', async () => {
    setBotLeadModel.mockRejectedValue(new Error('unknown provider nope'))
    const onTeamView = vi.fn()
    const lead = { provider: 'openai', model: 'gpt-lead', effectiveProvider: 'openai', effectiveModel: 'gpt-lead' }
    render(<BotTeamPanel botId="b1" run={null} proposals={[]} lead={lead} onOpenRole={vi.fn()} onEditInChat={vi.fn()} onTeamView={onTeamView} />)
    await userEvent.click(screen.getByRole('button', { name: /Model for Lead/ }))
    await userEvent.click(await screen.findByRole('button', { name: /Use default/ }))
    const row = screen.getByTestId('bot-team-lead')
    expect(await within(row).findByRole('alert')).toHaveTextContent('unknown provider nope')
    expect(onTeamView).not.toHaveBeenCalled()
  })

  it('shows the empty state when no provider is configured', async () => {
    fetchAvailableProviders.mockResolvedValue([])
    render(<BotTeamPanel botId="b1" run={null} proposals={[]} onOpenRole={vi.fn()} onEditInChat={vi.fn()} onTeamView={vi.fn()} />)
    await userEvent.click(screen.getByRole('button', { name: /Model for Lead/ }))
    expect(await screen.findByTestId('agent-model-picker-empty')).toHaveTextContent('No providers — configure in Settings')
  })
})
