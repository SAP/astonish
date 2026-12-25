import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import type { ChatMsg } from '@/components/chat/chatTypes'
import { makeBot, makeRun, makeTeam } from './fixtures'

const chat = {
  messages: [] as ChatMsg[], isStreaming: false, loading: false, error: null, lastUserText: null,
  send: vi.fn(), stop: vi.fn(), answerQuestion: vi.fn(),
}
const roleChat = { ...chat, send: vi.fn() }
const chatCalls: Array<{ sessionId: string; opts: { appName: string; watch?: boolean; readOnly?: boolean } }> = []
vi.mock('@/agents/useAgentChat', () => ({
  default: (sessionId: string, opts: { appName: string; watch?: boolean; readOnly?: boolean }) => {
    chatCalls.push({ sessionId, opts })
    return opts.readOnly ? roleChat : chat
  },
}))

const getBotTeam = vi.fn()
const getBot = vi.fn()
const resumeBot = vi.fn()
vi.mock('@/api/bots', async (orig) => ({
  ...(await orig<typeof import('@/api/bots')>()),
  getBotTeam: (...a: unknown[]) => getBotTeam(...a),
  getBot: (...a: unknown[]) => getBot(...a),
  resumeBot: (...a: unknown[]) => resumeBot(...a),
  listBotRoutines: vi.fn().mockResolvedValue([]),
  listBotFiles: vi.fn().mockResolvedValue({ path: '', entries: [] }),
  readBotFile: vi.fn().mockRejectedValue(new Error('not found')),
}))

import BotWorkspace from '../BotWorkspace'

const renderWs = (bot = makeBot()) => render(<BotWorkspace bot={bot} theme="dark" onChanged={vi.fn()} onDeleted={vi.fn()} />)

describe('BotWorkspace', () => {
  beforeEach(() => {
    chatCalls.length = 0
    chat.send.mockReset()
    window.sessionStorage.clear()
    getBotTeam.mockReset().mockResolvedValue(makeTeam())
    getBot.mockReset().mockResolvedValue(makeBot())
    resumeBot.mockReset().mockResolvedValue(makeBot())
  })

  it('sends Employee messages with appName astonish_bot', async () => {
    renderWs()
    const box = screen.getByPlaceholderText('Message Scout…')
    await userEvent.type(box, 'hello{Enter}')
    expect(chat.send).toHaveBeenCalledWith('hello', {})
    const lead = chatCalls.find(c => c.sessionId === 'sess-b1')
    expect(lead?.opts).toMatchObject({ appName: 'astonish_bot', watch: true })
  })

  it('shows the read-only notice on an agent tab', async () => {
    getBotTeam.mockResolvedValue(makeTeam({ run: makeRun() }))
    renderWs()
    await userEvent.click(await screen.findByRole('tab', { name: /Researcher/ }))
    expect(screen.getByText('Talk to the Employee to give this agent instructions')).toBeInTheDocument()
    expect(screen.queryByRole('textbox', { name: 'Message Scout' })).toBeNull()
    const role = chatCalls.filter(c => c.opts.readOnly).pop()
    expect(role).toMatchObject({ sessionId: 'role-sess', opts: { appName: 'astonish_bot', readOnly: true } })
    expect(window.sessionStorage.getItem('astonish-bot-tab:b1')).toBe('researcher')
  })

  it('shows Paused with Resume when the Bot is paused', async () => {
    renderWs(makeBot({ status: 'paused' }))
    expect(screen.getByTestId('bot-paused')).toHaveTextContent('Paused')
    const buttons = screen.getAllByRole('button', { name: /Resume/ })
    await userEvent.click(buttons[buttons.length - 1])
    expect(resumeBot).toHaveBeenCalledWith('b1')
  })

  it('Activity: empty state', async () => {
    renderWs()
    expect(await screen.findByText('Nothing in progress. Ask Scout for something.')).toBeInTheDocument()
  })

  it('Activity: error with Retry', async () => {
    getBotTeam.mockRejectedValueOnce(new Error('team down'))
    renderWs()
    expect(await screen.findByText('team down')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /Retry/ }))
    await waitFor(() => expect(getBotTeam).toHaveBeenCalledTimes(2))
    expect(await screen.findByText('Nothing in progress. Ask Scout for something.')).toBeInTheDocument()
  })

  it('Activity: populated board with the open-count badge', async () => {
    const run = makeRun({ items: [{ id: 'T-1', kind: 'task', title: 'Find flights', owner: 'researcher', status: 'active', docs: [], loops: 0 }] as never })
    getBotTeam.mockResolvedValue(makeTeam({ run }))
    renderWs()
    expect(await screen.findByText('Find flights')).toBeInTheDocument()
    expect(screen.getByTestId('process-board')).toBeInTheDocument()
    expect(screen.getByRole('tab', { name: /Activity/ })).toHaveTextContent('1')
  })

  it('Activity: external items link to the other Bot and the Code Cloud run', async () => {
    const run = makeRun({ items: [
      { id: 'TK-1', kind: 'TASK', title: 'With Expenses: file receipt', owner: '', status: 'active', docs: [], loops: 0,
        external: { type: 'bot', botId: 'b2', scope: 'team', name: 'Expenses' } },
      { id: 'TK-2', kind: 'TASK', title: 'Code Cloud · shop: coupon', owner: '', status: 'done', docs: [], loops: 0,
        external: { type: 'code', sessionId: 'cs1', projectId: 'p1', name: 'shop', url: 'https://gh.example/t/shop/pull/7' } },
    ] as never })
    getBotTeam.mockResolvedValue(makeTeam({ run }))
    renderWs()
    const bot = await screen.findByTestId('process-item-external-TK-1')
    expect(bot.querySelector('a')).toHaveAttribute('href', '#/bots/team/b2')
    expect(bot).toHaveTextContent('Expenses')
    const code = screen.getByTestId('process-item-external-TK-2')
    expect(code.querySelector('a')).toHaveAttribute('href', '#/code/s/cs1')
    expect(screen.getByTestId('process-item-external-url-TK-2')).toHaveAttribute('href', 'https://gh.example/t/shop/pull/7')
  })
})
