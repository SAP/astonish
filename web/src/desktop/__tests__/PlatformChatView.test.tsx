import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'

vi.mock('@tauri-apps/plugin-notification', () => ({
  isPermissionGranted: vi.fn().mockResolvedValue(false), requestPermission: vi.fn(), sendNotification: vi.fn(),
}))
vi.mock('@tauri-apps/plugin-dialog', () => ({ open: vi.fn(), ask: vi.fn() }))
vi.mock('@tauri-apps/api/core', () => ({ invoke: vi.fn() }))
vi.mock('@tauri-apps/api/event', () => ({ listen: vi.fn().mockResolvedValue(() => {}) }))
const modelApi = vi.hoisted(() => ({ platformChatModel: vi.fn() }))
vi.mock('../platformChats', async importOriginal => ({ ...(await importOriginal<typeof import('../platformChats')>()), ...modelApi }))

import type { AgentChatAttachParams, AgentChatTransport } from '@/agents/useAgentChat'
import type { ConnectChatParams } from '@/api/studioChat'
import PlatformChatView, { PLATFORM_CHAT_EMPTY_TEXT, platformExpiredText } from '../PlatformChatView'

interface Fake extends AgentChatTransport {
  turns: ConnectChatParams[]
  attached: AgentChatAttachParams[]
  emit: (type: string, data?: Record<string, unknown>) => void
  emitAttached: (type: string, data?: Record<string, unknown>) => void
}

function fakeTransport(history: Array<Record<string, unknown>> = [], running = false): Fake {
  let live: ConnectChatParams | null = null
  const t: Fake = {
    turns: [],
    attached: [],
    connect: vi.fn((p: ConnectChatParams) => { t.turns.push(p); live = p; return new AbortController() }),
    attach: vi.fn((p: AgentChatAttachParams) => { t.attached.push(p); return new AbortController() }),
    status: vi.fn().mockResolvedValue({ running }),
    stop: vi.fn().mockResolvedValue(undefined),
    history: vi.fn().mockResolvedValue(history),
    emit: (type, data = {}) => act(() => { live?.onEvent(type, data) }),
    emitAttached: (type, data = {}) => act(() => { t.attached[t.attached.length - 1]?.onEvent(type, data) }),
  }
  return t
}

async function send(text: string) {
  await userEvent.type(screen.getByTestId('chat-input'), text)
  await userEvent.click(screen.getByRole('button', { name: 'Send message' }))
}

beforeEach(() => { window.localStorage.clear(); modelApi.platformChatModel.mockReset(); modelApi.platformChatModel.mockResolvedValue(null) })

describe('PlatformChatView', () => {
  it('shows the header, host pill and empty text', async () => {
    render(<PlatformChatView sessionId="s1" title="" host="p.example" transport={fakeTransport()} />)
    expect(screen.getByRole('heading', { name: 'New session' })).toBeInTheDocument()
    expect(screen.getByTestId('session-context')).toHaveTextContent('p.example')
    expect(await screen.findByText(PLATFORM_CHAT_EMPTY_TEXT)).toBeInTheDocument()
  })

  it('restores the history', async () => {
    const t = fakeTransport([{ type: 'user', content: 'hello there' }, { type: 'agent', content: 'hi back' }])
    render(<PlatformChatView sessionId="s1" title="Hello" host="p.example" transport={t} />)
    expect(await screen.findByText('hello there')).toBeInTheDocument()
    expect(screen.getByText('hi back')).toBeInTheDocument()
    expect(t.history).toHaveBeenCalledWith('s1', 'astonish')
  })

  it('re-attaches to a running turn and streams it; done ends Working and reports the turn', async () => {
    const t = fakeTransport([], true)
    const onTurnDone = vi.fn()
    const onStreamingChange = vi.fn()
    render(<PlatformChatView sessionId="s1" title="Hello" host="p.example" transport={t} onTurnDone={onTurnDone} onStreamingChange={onStreamingChange} />)
    await waitFor(() => expect(t.attach).toHaveBeenCalled())
    expect(t.attached[0].sessionId).toBe('s1')
    t.emitAttached('text', { text: 'still ' })
    t.emitAttached('text', { text: 'working' })
    expect(await screen.findByText('still working')).toBeInTheDocument()
    expect(screen.getByText('Working')).toBeInTheDocument()
    expect(onStreamingChange).toHaveBeenLastCalledWith(true)
    t.emitAttached('done', {})
    await waitFor(() => expect(screen.queryByText('Working')).toBeNull())
    expect(onTurnDone).toHaveBeenCalled()
    expect(onStreamingChange).toHaveBeenLastCalledWith(false)
  })

  it('sends a turn without plan flags and streams the reply', async () => {
    const t = fakeTransport()
    render(<PlatformChatView sessionId="s1" title="Hello" host="p.example" transport={t} />)
    await screen.findByText(PLATFORM_CHAT_EMPTY_TEXT)
    await send('ping')
    expect(t.turns).toHaveLength(1)
    const p = t.turns[0]
    expect(p).toMatchObject({ sessionId: 's1', message: 'ping', appName: 'astonish' })
    expect(p.planMode).toBeUndefined()
    expect(p.graphPlanMode).toBeUndefined()
    expect(p.approvedPlanExecution).toBeUndefined()
    expect(screen.getByTestId('chat-input')).toHaveValue('')
    t.emit('text', { text: 'pong' })
    expect(await screen.findByText('pong')).toBeInTheDocument()
  })

  it('Stop stops the turn on the platform', async () => {
    const t = fakeTransport()
    render(<PlatformChatView sessionId="s1" title="Hello" host="p.example" transport={t} />)
    await screen.findByText(PLATFORM_CHAT_EMPTY_TEXT)
    await send('long task')
    await userEvent.click(screen.getByRole('button', { name: 'Stop' }))
    expect(t.stop).toHaveBeenCalledWith('s1')
  })

  it('restored history and the same events streamed live render the same text (one reducer)', async () => {
    const restored = fakeTransport([{ type: 'user', content: 'q1' }, { type: 'agent', content: 'answer one' }])
    const { unmount } = render(<PlatformChatView sessionId="s1" title="A" host="h" transport={restored} />)
    await screen.findByText('answer one')
    const restoredText = screen.getByText('answer one').textContent
    unmount()

    const live = fakeTransport()
    render(<PlatformChatView sessionId="s1" title="A" host="h" transport={live} />)
    await screen.findByText(PLATFORM_CHAT_EMPTY_TEXT)
    await send('q1')
    live.emit('text', { text: 'answer ' })
    live.emit('text', { text: 'one' })
    live.emit('done', {})
    expect((await screen.findByText('answer one')).textContent).toBe(restoredText)
    expect(screen.getByText('q1')).toBeInTheDocument()
  })

  it('expired: banner with Sign in again, composer disabled with the reason, typed text kept; works again after sign-in', async () => {
    const t = fakeTransport()
    const onSignIn = vi.fn()
    const { rerender } = render(<PlatformChatView sessionId="s1" title="Hello" host="p.example" transport={t} onSignIn={onSignIn} />)
    await screen.findByText(PLATFORM_CHAT_EMPTY_TEXT)
    await userEvent.type(screen.getByTestId('chat-input'), 'keep me')
    rerender(<PlatformChatView sessionId="s1" title="Hello" host="p.example" transport={t} onSignIn={onSignIn} expired />)
    expect(screen.getByRole('status')).toHaveTextContent(platformExpiredText('p.example'))
    await userEvent.click(screen.getByRole('button', { name: 'Sign in again' }))
    expect(onSignIn).toHaveBeenCalled()
    const box = screen.getByTestId('chat-input')
    expect(box).toBeDisabled()
    expect(box).toHaveValue('keep me')
    expect(box).toHaveAttribute('placeholder', platformExpiredText('p.example'))
    expect(t.connect).not.toHaveBeenCalled()

    rerender(<PlatformChatView sessionId="s1" title="Hello" host="p.example" transport={t} onSignIn={onSignIn} />)
    expect(screen.queryByRole('status')).toBeNull()
    expect(screen.getByTestId('chat-input')).toHaveValue('keep me')
    await userEvent.click(screen.getByRole('button', { name: 'Send message' }))
    expect(t.turns).toHaveLength(1)
    expect(t.turns[0].message).toBe('keep me')
  })

  it('has Studio chat\'s toolbar (model, Team / Personal, usage) and composer', async () => {
    modelApi.platformChatModel.mockResolvedValue({ effectiveProvider: 'openai', effectiveModel: 'gpt-4o', pinnedProvider: '', pinnedModel: '', credentialsAvailable: true })
    const t = fakeTransport()
    render(<PlatformChatView sessionId="s1" title="Hello" host="p.example" transport={t} />)
    expect(await screen.findByRole('button', { name: /Model: default/ })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Team' })).toBeInTheDocument()
    expect(screen.getByTitle('Token usage')).toBeInTheDocument()
    expect(screen.getByTestId('chat-input')).toHaveAttribute('placeholder', 'Say hi, or drop a task in here…')
    expect(screen.getByTitle('Attach files (images, PDFs, text files)')).toBeInTheDocument()
    expect(screen.queryByRole('switch', { name: 'Auto-approve' })).toBeNull()
    await send('ping')
    expect(screen.getByTitle('Stop')).toBeVisible()
    expect(screen.getByTestId('chat-input')).toHaveAttribute('placeholder', 'Agent is responding...')
  })
})
