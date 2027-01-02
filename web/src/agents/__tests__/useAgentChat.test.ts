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
import type { ConnectChatParams } from '@/api/studioChat'
import type { AgentChatAttachParams } from '@/agents/useAgentChat'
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
  const { _streaming, invocationId, ...rest } = m as unknown as Record<string, unknown>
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

  describe('transport', () => {
    const fake = () => ({
      connect: vi.fn((_p: ConnectChatParams) => new AbortController()),
      attach: vi.fn((_p: AgentChatAttachParams) => new AbortController()),
      status: vi.fn().mockResolvedValue({ running: false }),
      stop: vi.fn().mockResolvedValue(undefined),
      history: vi.fn().mockResolvedValue([]),
    })

    it('send goes through transport.connect with the app name and flags', async () => {
      const transport = fake()
      const { result } = renderHook(() => useAgentChat<Opts>('t1', { appName: 'astonish_code', transport, requestFlags: o => ({ autoApprove: o.flag }) }))
      await waitFor(() => expect(result.current.loading).toBe(false))
      act(() => result.current.send('hello', { flag: true }))
      expect(transport.connect).toHaveBeenCalledTimes(1)
      expect(transport.connect.mock.calls[0][0]).toMatchObject({ sessionId: 't1', message: 'hello', appName: 'astonish_code', autoApprove: true })
      expect(connectChat).not.toHaveBeenCalled()
    })

    it('mount restores history from the transport and reattaches when running', async () => {
      const transport = fake()
      transport.history.mockResolvedValue(history)
      transport.status.mockResolvedValue({ running: true })
      const { result } = renderHook(() => useAgentChat<Opts>('t2', { appName: 'astonish_code', transport }))
      await waitFor(() => expect(result.current.loading).toBe(false))
      expect(transport.history).toHaveBeenCalledWith('t2', 'astonish_code')
      expect(transport.status).toHaveBeenCalledWith('t2')
      expect(transport.attach).toHaveBeenCalledTimes(1)
      expect(result.current.isStreaming).toBe(true)
      expect(strip(result.current.messages)).toEqual(strip(historyToAgentMessages(history)))
      const { onEvent, onDone } = transport.attach.mock.calls[0][0] as unknown as { onEvent: OnEvent; onDone: () => void }
      act(() => { onEvent('text', { text: 'More.' }); onEvent('done', {}); onDone() })
      expect(result.current.isStreaming).toBe(false)
      expect(fetchSessionHistory).not.toHaveBeenCalled()
      expect(fetchSessionStatus).not.toHaveBeenCalled()
      expect(connectChatStream).not.toHaveBeenCalled()
    })

    it('historyFetcher keeps precedence over the transport history', async () => {
      const transport = fake()
      const historyFetcher = vi.fn().mockResolvedValue([])
      const { result } = renderHook(() => useAgentChat<Opts>('t3', { appName: 'a', transport, historyFetcher }))
      await waitFor(() => expect(result.current.loading).toBe(false))
      expect(historyFetcher).toHaveBeenCalledWith('t3', 'a')
      expect(transport.history).not.toHaveBeenCalled()
    })

    it('stop goes through transport.stop', async () => {
      const transport = fake()
      const { result } = renderHook(() => useAgentChat<Opts>('t4', { appName: 'a', transport }))
      await waitFor(() => expect(result.current.loading).toBe(false))
      act(() => result.current.send('go', { flag: false }))
      act(() => result.current.stop())
      expect(transport.stop).toHaveBeenCalledWith('t4')
      expect(result.current.isStreaming).toBe(false)
    })

    it('without a transport the Studio APIs are used', async () => {
      fetchSessionStatus.mockResolvedValue({ sessionId: 't5', running: true })
      const { result } = renderHook(() => useAgentChat<Opts>('t5', { appName: 'a' }))
      await waitFor(() => expect(result.current.loading).toBe(false))
      expect(fetchSessionHistory).toHaveBeenCalledWith('t5', 'a')
      expect(fetchSessionStatus).toHaveBeenCalledWith('t5')
      expect(connectChatStream).toHaveBeenCalledTimes(1)
      act(() => result.current.send('hi', { flag: false }))
      expect(connectChat).toHaveBeenCalledTimes(1)
    })
  })

  it('the approval reducer keeps kind, paths and subAgent', () => {
    const folder = applyAgentEvent([], 'approval', { tool: 'read_file', options: ['Allow', 'Deny'], kind: 'folder', paths: ['/tmp/a', '/etc/b'], sub_agent: true })
    expect(folder).toEqual([{ type: 'approval', toolName: 'read_file', options: ['Allow', 'Deny'], kind: 'folder', paths: ['/tmp/a', '/etc/b'], subAgent: true }])
    const tool = applyAgentEvent([], 'approval', { tool: 'shell_command', options: ['Yes', 'No'] })
    expect(tool).toEqual([{ type: 'approval', toolName: 'shell_command', options: ['Yes', 'No'] }])
  })

  it('a top-level plan event (local engine) shows the plan live, and later snapshots update it in place', () => {
    const snap = (sequence: number, status: string) => ({
      plan_id: 'p1', revision: 1, sequence, goal: 'Add index.html',
      document: { context: 'Why' },
      steps: [{ name: 'write', description: 'Write index.html', status }],
    })
    const live = applyAgentEvent([{ type: 'user', content: 'plan it' }], 'plan', { status: 'pending', snapshot: snap(1, 'pending') })
    expect(live).toHaveLength(2)
    expect(live[1]).toMatchObject({ type: 'plan', goal: 'Add index.html', steps: [{ name: 'write', status: 'pending' }] })
    const updated = applyAgentEvent(live, 'plan_snapshot', { snapshot: snap(2, 'running') })
    expect(updated).toHaveLength(2)
    expect(updated[1]).toMatchObject({ type: 'plan', steps: [{ name: 'write', status: 'running' }] })
    expect(historyToAgentMessages([{ type: 'user', content: 'plan it' }, { type: 'plan', snapshot: snap(2, 'running') }])).toEqual(updated)
  })
})

describe('historyToAgentMessages approvals', () => {
  it('restores an approval with its options, kind, paths and args', async () => {
    const { historyToAgentMessages } = await import('../useAgentChat')
    const [m] = historyToAgentMessages([{ type: 'approval', toolName: 'read_file', approvalKind: 'folder', approvalOptions: ['Allow once', 'Deny'], approvalPaths: ['/x'], approvalArgs: { path: '/x' }, content: 'prompt' }])
    expect(m).toEqual({ type: 'approval', toolName: 'read_file', kind: 'folder', options: ['Allow once', 'Deny'], paths: ['/x'], args: { path: '/x' } })
  })
})
