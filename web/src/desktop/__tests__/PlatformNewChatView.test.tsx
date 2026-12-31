import { act, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'

vi.mock('@tauri-apps/plugin-notification', () => ({
  isPermissionGranted: vi.fn().mockResolvedValue(false), requestPermission: vi.fn(), sendNotification: vi.fn(),
}))
vi.mock('@tauri-apps/plugin-dialog', () => ({ open: vi.fn(), ask: vi.fn() }))
vi.mock('@tauri-apps/api/core', () => ({ invoke: vi.fn() }))
vi.mock('@tauri-apps/api/event', () => ({ listen: vi.fn().mockResolvedValue(() => {}) }))

import type { AgentChatTransport } from '@/agents/useAgentChat'
import type { ConnectChatParams } from '@/api/studioChat'
import PlatformNewChatView, { NOT_STARTED_TEXT } from '../PlatformNewChatView'

interface Fake extends AgentChatTransport {
  turns: ConnectChatParams[]
  ctrls: AbortController[]
}

function fakeTransport(): Fake {
  const t: Fake = {
    turns: [],
    ctrls: [],
    connect: vi.fn((p: ConnectChatParams) => {
      const c = new AbortController()
      t.turns.push(p); t.ctrls.push(c)
      return c
    }),
    attach: vi.fn(() => new AbortController()),
    status: vi.fn().mockResolvedValue({ running: false }),
    stop: vi.fn().mockResolvedValue(undefined),
    history: vi.fn().mockResolvedValue([]),
  }
  return t
}

const box = () => screen.getByTestId('chat-input')
async function send(text: string) {
  await userEvent.type(box(), text)
  await userEvent.click(screen.getByRole('button', { name: 'Send message' }))
}

beforeEach(() => { window.localStorage.clear() })

describe('PlatformNewChatView', () => {
  it('starts a chat with an empty session id and no plan flags', async () => {
    const t = fakeTransport()
    render(<PlatformNewChatView host="p.example" onCreated={vi.fn()} transport={t} />)
    expect(screen.getByRole('heading', { name: 'New chat' })).toBeInTheDocument()
    // Studio chat's home until the first message.
    expect(screen.getByRole('heading', { name: /Hello, there\./ })).toBeInTheDocument()
    await send('hello')
    expect(t.turns).toHaveLength(1)
    expect(t.turns[0]).toMatchObject({ sessionId: '', message: 'hello', appName: 'astonish' })
    expect(t.turns[0].planMode).toBeUndefined()
    expect(t.turns[0].graphPlanMode).toBeUndefined()
    expect(screen.getByText('hello')).toBeInTheDocument()
    expect(screen.getByText('Starting…')).toBeInTheDocument()
    expect(box()).toHaveValue('')
  })

  it('hands over on the session event and stops watching', async () => {
    const t = fakeTransport()
    const onCreated = vi.fn()
    render(<PlatformNewChatView host="p.example" onCreated={onCreated} transport={t} />)
    await send('hello')
    act(() => { t.turns[0].onEvent('text', { text: 'ignored' }) })
    expect(onCreated).not.toHaveBeenCalled()
    act(() => { t.turns[0].onEvent('session', { sessionId: 'c1', isNew: true }) })
    expect(onCreated).toHaveBeenCalledWith('c1', 'team')
    expect(t.ctrls[0].signal.aborted).toBe(true)
    // An abort-caused error after the handover changes nothing.
    act(() => { t.turns[0].onError?.(new Error('aborted')) })
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('shows the error and gives the text back when the turn fails before the id', async () => {
    const t = fakeTransport()
    render(<PlatformNewChatView host="p.example" onCreated={vi.fn()} transport={t} />)
    await send('hello')
    act(() => { t.turns[0].onError?.(new Error('Could not reach p.example')) })
    expect(screen.getByRole('alert')).toHaveTextContent('Could not reach p.example')
    expect(box()).toHaveValue('hello')
    expect(screen.queryByText('Starting…')).toBeNull()
  })

  it('fails when the stream ends without a session event', async () => {
    const t = fakeTransport()
    render(<PlatformNewChatView host="p.example" onCreated={vi.fn()} transport={t} />)
    await send('hello')
    act(() => { t.turns[0].onDone?.() })
    expect(screen.getByRole('alert')).toHaveTextContent(NOT_STARTED_TEXT)
    expect(box()).toHaveValue('hello')
  })

  it('Stop while starting goes back to idle with the text', async () => {
    const t = fakeTransport()
    render(<PlatformNewChatView host="p.example" onCreated={vi.fn()} transport={t} />)
    await send('hello')
    await userEvent.click(screen.getByRole('button', { name: 'Stop' }))
    expect(box()).toHaveValue('hello')
    expect(screen.queryByText('Starting…')).toBeNull()
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('Stop before the id arrived still stops the chat the platform created, and refreshes the list', async () => {
    const t = fakeTransport()
    const onCreated = vi.fn()
    const onChanged = vi.fn()
    render(<PlatformNewChatView host="p.example" onCreated={onCreated} onChanged={onChanged} transport={t} />)
    await send('hello')
    await userEvent.click(screen.getByRole('button', { name: 'Stop' }))
    expect(box()).toHaveValue('hello')
    // The stream is kept open to learn the id; the platform announces it late.
    expect(t.ctrls[0].signal.aborted).toBe(false)
    await act(async () => { t.turns[0].onEvent('session', { sessionId: 'c9', isNew: true }) })
    expect(t.stop).toHaveBeenCalledWith('c9')
    expect(onCreated).not.toHaveBeenCalled()
    expect(t.ctrls[0].signal.aborted).toBe(true)
    await vi.waitFor(() => expect(onChanged).toHaveBeenCalled())
    // A second session event is ignored (stopped once).
    act(() => { t.turns[0].onEvent('session', { sessionId: 'c9' }) })
    expect(t.stop).toHaveBeenCalledTimes(1)
  })

  it('an error before the id refreshes the list (the platform may have created the chat)', async () => {
    const t = fakeTransport()
    const onChanged = vi.fn()
    render(<PlatformNewChatView host="p.example" onCreated={vi.fn()} onChanged={onChanged} transport={t} />)
    await send('hello')
    act(() => { t.turns[0].onError?.(new Error('Could not reach p.example')) })
    expect(onChanged).toHaveBeenCalled()
  })

  it('sends the chosen memory scope and hands it over', async () => {
    const t = fakeTransport()
    const onCreated = vi.fn()
    render(<PlatformNewChatView host="p.example" onCreated={onCreated} transport={t} />)
    await userEvent.click(screen.getByRole('button', { name: 'Team' }))
    expect(screen.getByRole('button', { name: 'Personal' })).toBeInTheDocument()
    await send('private')
    act(() => { t.turns[0].onEvent('session', { sessionId: 'c2' }) })
    expect(onCreated).toHaveBeenCalledWith('c2', 'personal')
  })

  it('shows Studio chat\'s home with the user\'s name; a suggestion fills the composer', async () => {
    render(<PlatformNewChatView host="p.example" onCreated={vi.fn()} userDisplayName="Dev Admin" transport={fakeTransport()} />)
    expect(screen.getByRole('heading', { name: /Hello, Dev\./ })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Generate a Report' }))
    expect(box()).toHaveValue('Generate a Report')
  })
})
