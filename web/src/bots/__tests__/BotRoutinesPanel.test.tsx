import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import type { BotRoutine } from '@/api/bots'

const listBotRoutines = vi.fn()
const testBotRoutine = vi.fn()
const pauseBotRoutine = vi.fn()
const setBotRoutineNotify = vi.fn()
const deleteBotRoutine = vi.fn()
vi.mock('@/api/bots', async (orig) => ({
  ...(await orig<typeof import('@/api/bots')>()),
  listBotRoutines: (...a: unknown[]) => listBotRoutines(...a),
  testBotRoutine: (...a: unknown[]) => testBotRoutine(...a),
  pauseBotRoutine: (...a: unknown[]) => pauseBotRoutine(...a),
  setBotRoutineNotify: (...a: unknown[]) => setBotRoutineNotify(...a),
  deleteBotRoutine: (...a: unknown[]) => deleteBotRoutine(...a),
}))
const listLinkedChannels = vi.fn()
vi.mock('@/api/channelLink', () => ({ listLinkedChannels: () => listLinkedChannels() }))

import BotRoutinesPanel from '../BotRoutinesPanel'

const routine: BotRoutine = {
  id: 'r1', jobId: 'j1', name: 'Morning digest', instruction: 'Summarize news', whenText: 'Every weekday at 8:00',
  cron: '0 8 * * 1-5', tz: 'UTC', paused: false, nextRun: '2026-12-25T08:00:00Z', notify: false, notifyChannels: [],
  history: [
    { runAt: '2026-12-24T08:00:00Z', status: 'ok' },
    { runAt: '2026-12-23T08:00:00Z', status: 'failed', reason: 'model timeout' },
  ],
}

describe('BotRoutinesPanel', () => {
  beforeEach(() => {
    listBotRoutines.mockReset()
    testBotRoutine.mockReset().mockResolvedValue(routine)
    pauseBotRoutine.mockReset().mockResolvedValue({ ...routine, paused: true })
    setBotRoutineNotify.mockReset().mockResolvedValue({ ...routine, notify: true })
    deleteBotRoutine.mockReset().mockResolvedValue(undefined)
    listLinkedChannels.mockReset().mockResolvedValue([
      { id: 'c1', channel_type: 'telegram', enabled: true, verified: true },
      { id: 'c2', channel_type: 'email', enabled: true, verified: true },
    ])
  })

  it('shows the empty state', async () => {
    listBotRoutines.mockResolvedValue([])
    render(<BotRoutinesPanel botId="b1" botName="Scout" visible />)
    expect(await screen.findByText('No routines. Ask Scout to do something on a schedule.')).toBeInTheDocument()
  })

  it('renders history rows; Test and Pause call the API', async () => {
    listBotRoutines.mockResolvedValue([routine])
    render(<BotRoutinesPanel botId="b1" botName="Scout" visible />)
    expect(await screen.findByText('Every weekday at 8:00')).toBeInTheDocument()
    const rows = screen.getAllByTestId('bot-routine-run')
    expect(rows).toHaveLength(2)
    expect(within(rows[1]).getByText('failed')).toBeInTheDocument()
    expect(within(rows[1]).getByText('model timeout')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /Test/ }))
    expect(testBotRoutine).toHaveBeenCalledWith('b1', 'r1')
    await userEvent.click(screen.getByRole('button', { name: /Pause/ }))
    expect(pauseBotRoutine).toHaveBeenCalledWith('b1', 'r1')
    expect(await screen.findByText('Paused')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Resume/ })).toBeInTheDocument()
  })

  it('results go to the conversation by default; channels are opt-in', async () => {
    listBotRoutines.mockResolvedValue([routine])
    render(<BotRoutinesPanel botId="b1" botName="Scout" visible />)
    expect(await screen.findByText('Results: this conversation with Scout')).toBeInTheDocument()
    const box = screen.getByRole('checkbox', { name: 'Also send results to my linked channels' })
    expect(box).not.toBeChecked()
    await userEvent.click(box)
    expect(setBotRoutineNotify).toHaveBeenCalledWith('b1', 'r1', true, [])
    expect(await screen.findByText('Results: this conversation and your linked channels')).toBeInTheDocument()
    // Narrowing to one channel sends only that type.
    await userEvent.click(await screen.findByRole('checkbox', { name: 'Email' }))
    expect(setBotRoutineNotify).toHaveBeenLastCalledWith('b1', 'r1', true, ['telegram'])
  })

  it('Delete asks first; Cancel keeps the routine, confirming removes it', async () => {
    listBotRoutines.mockResolvedValue([routine])
    render(<BotRoutinesPanel botId="b1" botName="Scout" visible />)
    await userEvent.click(await screen.findByRole('button', { name: 'Delete routine Morning digest' }))
    expect(screen.getByTestId('bot-routine-confirm-r1')).toHaveTextContent('stops running for good')
    await userEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(screen.queryByTestId('bot-routine-confirm-r1')).not.toBeInTheDocument()
    expect(deleteBotRoutine).not.toHaveBeenCalled()
    await userEvent.click(screen.getByRole('button', { name: 'Delete routine Morning digest' }))
    await userEvent.click(screen.getByRole('button', { name: 'Delete routine' }))
    expect(deleteBotRoutine).toHaveBeenCalledWith('b1', 'r1')
    expect(await screen.findByTestId('bot-routines-empty')).toBeInTheDocument()
  })

  it('shows a delete failure and keeps the routine', async () => {
    listBotRoutines.mockResolvedValue([routine])
    deleteBotRoutine.mockRejectedValue(new Error('routine not found'))
    render(<BotRoutinesPanel botId="b1" botName="Scout" visible />)
    await userEvent.click(await screen.findByRole('button', { name: 'Delete routine Morning digest' }))
    await userEvent.click(screen.getByRole('button', { name: 'Delete routine' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('routine not found')
    expect(screen.getByTestId('bot-routine-r1')).toBeInTheDocument()
  })
})
