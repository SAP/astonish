import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { makeBot } from './fixtures'

const listBots = vi.fn()
vi.mock('@/api/bots', async (orig) => ({
  ...(await orig<typeof import('@/api/bots')>()),
  listBots: (...a: unknown[]) => listBots(...a),
}))

import BotRoster, { BOT_ROSTER_EMPTY } from '../BotRoster'

describe('BotRoster', () => {
  beforeEach(() => { listBots.mockReset() })

  it('shows the empty state', async () => {
    listBots.mockResolvedValue([])
    render(<BotRoster onSelect={vi.fn()} onNew={vi.fn()} />)
    expect(await screen.findByText(BOT_ROSTER_EMPTY)).toBeInTheDocument()
    expect(BOT_ROSTER_EMPTY).toBe('No Bots yet. Create one and tell it what it should do.')
  })

  it('renders a status dot per state, a pinned section and the team line', async () => {
    const starting = makeBot({ id: 'b5', name: 'Starter' })
    starting.session = { ...starting.session!, status: 'starting' }
    listBots.mockResolvedValue([
      makeBot({ id: 'b1', name: 'Worker', pinned: true, team: { status: 'running', open: 2, waiting: 0, working: 1 } }),
      makeBot({ id: 'b2', name: 'Asker', team: { status: 'waiting_user', open: 1, waiting: 1, working: 0 } }),
      makeBot({ id: 'b3', name: 'Broken', team: { status: 'interrupted', open: 1, waiting: 0, working: 0 } }),
      makeBot({ id: 'b4', name: 'Sleeper', status: 'paused' }),
      starting,
      makeBot({ id: 'b6', name: 'Idle' }),
    ])
    const onSelect = vi.fn()
    render(<BotRoster onSelect={onSelect} onNew={vi.fn()} />)
    expect(await screen.findByText('Worker')).toBeInTheDocument()
    const state = (id: string) => screen.getByTestId(`bot-dot-${id}`).getAttribute('data-state')
    expect(state('b1')).toBe('working')
    expect(screen.getByTestId('bot-dot-b1').className).toContain('animate-pulse')
    expect(screen.getByTestId('bot-dot-b1').className).toContain('bg-primary')
    expect(state('b2')).toBe('waiting')
    expect(screen.getByTestId('bot-dot-b2').className).toContain('--warning')
    expect(state('b3')).toBe('interrupted')
    expect(screen.getByTestId('bot-dot-b3').className).toContain('bg-destructive')
    expect(state('b4')).toBe('paused')
    expect(state('b5')).toBe('starting')
    expect(state('b6')).toBe('idle')
    expect(screen.getByRole('region', { name: 'Pinned' })).toHaveTextContent('Worker')
    expect(screen.getByTestId('bot-team-line-b1')).toHaveTextContent('1 working · 2 open')
    await userEvent.click(screen.getByText('Asker'))
    expect(onSelect).toHaveBeenCalledWith(expect.objectContaining({ id: 'b2' }))
  })
})
