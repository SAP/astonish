import { beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import type { ChatMsg } from '@/components/chat/chatTypes'
import { makeBot, makeRun, makeTeam, makeWorksRun } from './fixtures'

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
const uploadBotFile = vi.fn()
const deleteBotWork = vi.fn()
const fetchBotBrowserStatus = vi.fn()
vi.mock('@/api/bots', async (orig) => ({
  ...(await orig<typeof import('@/api/bots')>()),
  getBotTeam: (...a: unknown[]) => getBotTeam(...a),
  getBot: (...a: unknown[]) => getBot(...a),
  resumeBot: (...a: unknown[]) => resumeBot(...a),
  uploadBotFile: (...a: unknown[]) => uploadBotFile(...a),
  deleteBotWork: (...a: unknown[]) => deleteBotWork(...a),
  fetchBotBrowserStatus: (...a: unknown[]) => fetchBotBrowserStatus(...a),
  listBotRoutines: vi.fn().mockResolvedValue([]),
  listBotFiles: vi.fn().mockResolvedValue({ path: '', entries: [] }),
  readBotFile: vi.fn().mockRejectedValue(new Error('not found')),
  readBotFileContent: vi.fn().mockRejectedValue(new Error('not found')),
}))

import BotWorkspace from '../BotWorkspace'

const renderWs = (bot = makeBot()) => render(<BotWorkspace bot={bot} theme="dark" onChanged={vi.fn()} onDeleted={vi.fn()} />)

describe('BotWorkspace', () => {
  beforeEach(() => {
    chatCalls.length = 0
    chat.send.mockReset()
    window.sessionStorage.clear()
    getBotTeam.mockReset().mockResolvedValue(makeTeam())
    fetchBotBrowserStatus.mockReset().mockResolvedValue({ state: 'stopped', view_available: false })
    getBot.mockReset().mockResolvedValue(makeBot())
    resumeBot.mockReset().mockResolvedValue(makeBot())
    uploadBotFile.mockReset()
  })

  it('pasted and attached files are uploaded to the Bot, then the Lead gets their paths', async () => {
    uploadBotFile
      .mockResolvedValueOnce({ name: 'shot.png', path: '/root/workspace/uploads/shot.png', relPath: 'uploads/shot.png', size: 3 })
      .mockResolvedValueOnce({ name: 'data.zip', path: '/root/workspace/uploads/data.zip', relPath: 'uploads/data.zip', size: 4,
        extractedTo: '/root/workspace/uploads/data', extractedRelPath: 'uploads/data', extractedFiles: 2 })
    renderWs()
    const box = screen.getByPlaceholderText('Message Scout…')
    const shot = new File(['png'], 'shot.png', { type: 'image/png' })
    fireEvent.paste(box, { clipboardData: { items: [{ kind: 'file', getAsFile: () => shot }] } })
    const zip = new File(['PK..'], 'data.zip', { type: 'application/zip' })
    await userEvent.upload(screen.getByTestId('bot-file-input'), zip)
    const list = screen.getByRole('list', { name: 'Attached files' })
    expect(list).toHaveTextContent('shot.png')
    expect(list).toHaveTextContent('data.zip')
    await userEvent.type(box, 'analyse these{Enter}')
    await waitFor(() => expect(chat.send).toHaveBeenCalledTimes(1))
    expect(uploadBotFile).toHaveBeenNthCalledWith(1, 'b1', shot)
    expect(uploadBotFile).toHaveBeenNthCalledWith(2, 'b1', zip)
    const sent = chat.send.mock.calls[0][0] as string
    expect(sent).toContain('analyse these')
    expect(sent).toContain('/root/workspace/uploads/shot.png')
    expect(sent).toContain('/root/workspace/uploads/data.zip (zip extracted to /root/workspace/uploads/data, 2 files)')
    expect(screen.queryByRole('list', { name: 'Attached files' })).toBeNull()
  })

  it('files alone can be sent, and a failed upload keeps the draft and the file', async () => {
    uploadBotFile.mockRejectedValueOnce(new Error('container is not running'))
    renderWs()
    const doc = new File(['x'], 'notes.txt', { type: 'text/plain' })
    await userEvent.upload(screen.getByTestId('bot-file-input'), doc)
    await userEvent.click(screen.getByRole('button', { name: 'Send' }))
    expect(await screen.findByText(/Could not upload notes.txt: container is not running/)).toBeInTheDocument()
    expect(chat.send).not.toHaveBeenCalled()
    expect(screen.getByRole('list', { name: 'Attached files' })).toHaveTextContent('notes.txt')
    uploadBotFile.mockResolvedValueOnce({ name: 'notes.txt', path: '/root/workspace/uploads/notes.txt', relPath: 'uploads/notes.txt', size: 1 })
    await userEvent.click(screen.getByRole('button', { name: 'Send' }))
    await waitFor(() => expect(chat.send).toHaveBeenCalledTimes(1))
    expect(chat.send.mock.calls[0][0]).toContain('Please take a look at the attached files.')
    expect(chat.send.mock.calls[0][0]).toContain('/root/workspace/uploads/notes.txt')
  })

  it('a file can be removed before sending', async () => {
    renderWs()
    await userEvent.upload(screen.getByTestId('bot-file-input'), new File(['x'], 'a.txt'))
    await userEvent.click(screen.getByRole('button', { name: 'Remove a.txt' }))
    expect(screen.queryByRole('list', { name: 'Attached files' })).toBeNull()
    expect(screen.getByRole('button', { name: 'Send' })).toBeDisabled()
  })

  it('sends Lead messages with appName astonish_bot', async () => {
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
    expect(screen.getByText('Talk to the Lead to give this agent instructions')).toBeInTheDocument()
    expect(screen.queryByRole('textbox', { name: 'Message Scout' })).toBeNull()
    const role = chatCalls.filter(c => c.opts.readOnly).pop()
    expect(role).toMatchObject({ sessionId: 'role-sess', opts: { appName: 'astonish_bot', readOnly: true } })
    expect(window.sessionStorage.getItem('astonish-bot-tab:b1')).toBe('researcher')
  })

  it('opens the role session of its current work and shows the work', async () => {
    const run = makeRun({ roles: { researcher: {
      sessionId: 'role-sess', sessions: { trip: 'role-trip' }, work: 'trip',
      status: 'idle', usage: { inputTokens: 10, outputTokens: 5, seconds: 1 }, turns: 1,
    } } })
    getBotTeam.mockResolvedValue(makeTeam({ run }))
    renderWs()
    await userEvent.click(await screen.findByRole('tab', { name: /^Team/ }))
    expect(await screen.findByTestId('bot-team-role-status-researcher')).toHaveTextContent(/work trip/)
    await userEvent.click(await screen.findByRole('tab', { name: /Researcher/ }))
    const role = chatCalls.filter(c => c.opts.readOnly).pop()
    expect(role).toMatchObject({ sessionId: 'role-trip', opts: { appName: 'astonish_bot', readOnly: true } })
  })

  it("opens a work's own specialist conversation from the works board", async () => {
    const run = makeWorksRun({ roles: { researcher: {
      sessionId: '', sessions: { lisbon: 'role-lisbon', porto: 'role-porto' }, work: 'porto',
      status: 'idle', usage: { inputTokens: 1, outputTokens: 1, seconds: 1 }, turns: 2,
    } } })
    getBotTeam.mockResolvedValue(makeTeam({ run }))
    renderWs()
    const lisbon = await screen.findByTestId('bot-work-lisbon')
    await userEvent.click(within(lisbon).getByRole('button', { name: 'Open Researcher conversation' }))
    await waitFor(() => expect(chatCalls.filter(c => c.opts.readOnly).pop()).toMatchObject({ sessionId: 'role-lisbon' }))
    expect(screen.getByTestId('bot-role-work')).toHaveTextContent('Lisbon trip')
    // Choosing the tab directly goes back to the role's current work.
    await userEvent.click(screen.getByRole('tab', { name: /Lead/ }))
    await userEvent.click(screen.getByRole('tab', { name: /Researcher/ }))
    await waitFor(() => expect(chatCalls.filter(c => c.opts.readOnly).pop()).toMatchObject({ sessionId: 'role-porto' }))
    expect(screen.queryByTestId('bot-role-work')).toBeNull()
  })

  it('goes back to the role\'s current conversation when the opened work is deleted', async () => {
    const roles = { researcher: {
      sessionId: '', sessions: { lisbon: 'role-lisbon', porto: 'role-porto' }, work: 'porto',
      status: 'idle' as const, usage: { inputTokens: 1, outputTokens: 1, seconds: 1 }, turns: 2,
    } }
    const run = makeWorksRun({ roles })
    getBotTeam.mockResolvedValue(makeTeam({ run }))
    renderWs()
    const lisbon = await screen.findByTestId('bot-work-lisbon')
    await userEvent.click(within(lisbon).getByRole('button', { name: 'Open Researcher conversation' }))
    await waitFor(() => expect(screen.getByTestId('bot-role-work')).toHaveTextContent('Lisbon trip'))
    // lisbon is deleted from the Activity panel: the team view no longer lists it.
    const after = makeWorksRun({ roles: { researcher: { ...roles.researcher, sessions: { porto: 'role-porto' } } }, updatedAt: '2026-12-28T00:00:00Z' })
    after.works = (after.works ?? []).filter(w => w.id !== 'lisbon')
    after.items = after.items.filter(it => it.work !== 'lisbon')
    deleteBotWork.mockResolvedValue(makeTeam({ run: after }))
    getBotTeam.mockResolvedValue(makeTeam({ run: after }))
    await userEvent.click(within(screen.getByTestId('bot-work-lisbon')).getByTestId('bot-work-delete-lisbon'))
    await userEvent.click(within(screen.getByTestId('bot-work-confirm-lisbon')).getByRole('button', { name: /Delete work/ }))
    await waitFor(() => expect(screen.queryByTestId('bot-role-work')).toBeNull())
    await waitFor(() => expect(chatCalls.filter(c => c.opts.readOnly).pop()).toMatchObject({ sessionId: 'role-porto' }))
  })

  it("shows the agent's brief above its conversation", async () => {
    const run = makeRun()
    run.pack.roles = [{ id: 'researcher', name: 'Researcher', description: 'Finds sources', instructions: 'Search primary sources first.' }]
    getBotTeam.mockResolvedValue(makeTeam({ run }))
    renderWs()
    await userEvent.click(await screen.findByRole('tab', { name: /Researcher/ }))
    const header = await screen.findByTestId('bot-role-header')
    expect(header).toHaveTextContent('Finds sources')
    await userEvent.click(within(header).getByRole('button', { name: /How it works/ }))
    expect(within(header).getByText('Search primary sources first.')).toBeInTheDocument()
  })

  it('shows Paused with Resume when the Bot is paused', async () => {
    renderWs(makeBot({ status: 'paused' }))
    expect(screen.getByTestId('bot-paused')).toHaveTextContent('Paused')
    const buttons = screen.getAllByRole('button', { name: /Resume/ })
    await userEvent.click(buttons[buttons.length - 1])
    expect(resumeBot).toHaveBeenCalledWith('b1')
  })

  it('a working specialist that does not use the browser leaves the panel on Activity', async () => {
    const run = (actions: string[]) => makeRun({ handoffs: [{ id: 'H-1', role: 'researcher', items: ['T-1'], status: 'running', attempt: 1, progress: { actions, updatedAt: '' } }] as never })
    vi.useFakeTimers({ shouldAdvanceTime: true })
    try {
      getBotTeam.mockResolvedValue(makeTeam({ run: run(['shell_command: ls']) }))
      renderWs()
      await screen.findByRole('tab', { name: /Activity/ })
      getBotTeam.mockResolvedValue(makeTeam({ run: run(['shell_command: ls', 'edit_file: notes.md']) }))
      await act(async () => { await vi.advanceTimersByTimeAsync(3500) })
      await waitFor(() => expect(getBotTeam.mock.calls.length).toBeGreaterThan(1))
    } finally {
      vi.useRealTimers()
    }
    expect(screen.getByRole('tab', { name: /Activity/ })).toHaveAttribute('aria-selected', 'true')
    expect(screen.getByRole('tab', { name: /Computer/ })).toHaveAttribute('aria-selected', 'false')
  })

  it('the Computer pane reads the browser status through the Bot route', async () => {
    renderWs()
    await userEvent.click(await screen.findByRole('tab', { name: /Computer/ }))
    await waitFor(() => expect(fetchBotBrowserStatus).toHaveBeenCalledWith('b1'))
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
    // The Code Cloud request is listed on top and in its work card.
    const code = within(screen.getByTestId('bot-code-requests')).getByTestId('process-item-external-TK-2')
    expect(code.querySelector('a')).toHaveAttribute('href', '#/code/s/cs1')
    expect(within(screen.getByTestId('bot-code-requests')).getByTestId('process-item-external-url-TK-2')).toHaveAttribute('href', 'https://gh.example/t/shop/pull/7')
    expect(screen.getAllByTestId('process-item-TK-2')).toHaveLength(2)
  })
})
