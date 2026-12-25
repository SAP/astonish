import { beforeEach, describe, expect, it, vi } from 'vitest'
import { act, renderHook, waitFor } from '@testing-library/react'

const connectChat = vi.fn()
const connectChatStream = vi.fn()
const fetchSessionHistory = vi.fn()
const fetchSessionStatus = vi.fn()
vi.mock('@/api/studioChat', () => ({
  connectChat: (...args: unknown[]) => connectChat(...args),
  connectChatStream: (...args: unknown[]) => connectChatStream(...args),
  fetchSessionHistory: (...args: unknown[]) => fetchSessionHistory(...args),
  fetchSessionStatus: (...args: unknown[]) => fetchSessionStatus(...args),
  stopChat: vi.fn(),
}))

import useAgentChat, { applyAgentEvent, historyToAgentMessages } from '../useAgentChat'
import type { ChatMsg } from '@/components/chat/chatTypes'

type Opts = { flag: boolean }
type OnEvent = (t: string, d: Record<string, unknown>) => void

const events: Array<[string, Record<string, unknown>]> = [
  ['text', { text: 'Looking ' }], ['text', { text: 'it up' }],
  ['tool_call', { name: 'web_search', args: { q: 'flights' } }],
  ['tool_result', { name: 'web_search', result: 'ok' }],
  ['text', { text: 'Found two.' }],
  ['done', {}],
]
const history = [
  { type: 'user', content: 'Find flights' },
  { type: 'agent', content: 'Looking it up' },
  { type: 'tool_call', toolName: 'web_search', toolArgs: { q: 'flights' } },
  { type: 'tool_result', toolName: 'web_search', toolResult: 'ok' },
  { type: 'artifact', content: '/root/workspace/x' },
  { type: 'agent', content: 'Found two.' },
]
const strip = (msgs: ChatMsg[]) => msgs.map(m => {
  const { _streaming, invocationId, ...rest } = m as Record<string, unknown>
  void _streaming; void invocationId
  return rest
})

describe('useAgentChat', () => {
  beforeEach(() => {
    connectChat.mockReset().mockReturnValue(new AbortController())
    connectChatStream.mockReset().mockImplementation(() => new AbortController())
    fetchSessionHistory.mockReset().mockResolvedValue({ id: 's', title: '', messages: [] })
    fetchSessionStatus.mockReset().mockResolvedValue({ sessionId: 's', running: false })
  })

  it('live events and restored history produce identical messages', async () => {
    const live = renderHook(() => useAgentChat<Opts>('s1', { appName: 'astonish_bots', requestFlags: o => ({ autoApprove: o.flag }) }))
    await waitFor(() => expect(live.result.current.loading).toBe(false))
    act(() => live.result.current.send('Find flights', { flag: true }))
    expect(connectChat.mock.calls[0][0]).toMatchObject({ sessionId: 's1', message: 'Find flights', appName: 'astonish_bots', autoApprove: true })
    const { onEvent, onDone } = connectChat.mock.calls[0][0] as { onEvent: OnEvent; onDone: () => void }
    act(() => { for (const [t, d] of events) onEvent(t, d); onDone() })
    expect(live.result.current.isStreaming).toBe(false)

    fetchSessionHistory.mockResolvedValue({ id: 's2', title: '', messages: history })
    const restored = renderHook(() => useAgentChat<Opts>('s2', { appName: 'astonish_bots' }))
    await waitFor(() => expect(restored.result.current.loading).toBe(false))
    expect(fetchSessionHistory).toHaveBeenCalledWith('s2', 'astonish_bots')
    expect(strip(restored.result.current.messages)).toEqual(strip(live.result.current.messages))
    expect(live.result.current.messages.map(m => m.type)).toEqual(['user', 'agent', 'tool_call', 'tool_result', 'agent'])
  })

  it('the pure reducer and history mapper agree', () => {
    const live = events.reduce<ChatMsg[]>((m, [t, d]) => applyAgentEvent(m, t, d), [{ type: 'user', content: 'Find flights' }])
    expect(strip(historyToAgentMessages(history))).toEqual(strip(live))
  })

  it('uses a custom history fetcher and sends the pending turn once ready', async () => {
    const historyFetcher = vi.fn().mockResolvedValue([])
    let pending: { text: string; opts: Opts } | undefined = { text: 'first', opts: { flag: false } }
    const { result, rerender } = renderHook(({ ready }) => useAgentChat<Opts>('s3', {
      appName: 'astonish_bots', ready, historyFetcher,
      takePendingTurn: () => { const p = pending; pending = undefined; return p },
    }), { initialProps: { ready: false } })
    await waitFor(() => expect(result.current.loading).toBe(false))
    expect(historyFetcher).toHaveBeenCalledWith('s3', 'astonish_bots')
    expect(connectChat).not.toHaveBeenCalled()
    rerender({ ready: true })
    await waitFor(() => expect(connectChat).toHaveBeenCalledTimes(1))
    rerender({ ready: true })
    expect(connectChat).toHaveBeenCalledTimes(1)
  })

  it('readOnly never sends', async () => {
    const { result } = renderHook(() => useAgentChat<Opts>('s4', { appName: 'x', readOnly: true }))
    await waitFor(() => expect(result.current.loading).toBe(false))
    act(() => result.current.send('hi', { flag: true }))
    expect(connectChat).not.toHaveBeenCalled()
  })

  it('reloads the history when reloadKey changes while no stream is open', async () => {
    const view = renderHook(({ k }) => useAgentChat<Opts>('s3', { appName: 'astonish_bot', reloadKey: k }), { initialProps: { k: 'a' } })
    await waitFor(() => expect(view.result.current.loading).toBe(false))
    expect(view.result.current.messages).toEqual([])
    fetchSessionHistory.mockResolvedValue({ id: 's3', title: '', messages: [{ type: 'agent', content: 'Delivered.' }] })
    view.rerender({ k: 'b' })
    await waitFor(() => expect(view.result.current.messages.map(m => (m as { content?: string }).content)).toEqual(['Delivered.']))
  })
})
