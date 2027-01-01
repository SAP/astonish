import { beforeEach, describe, expect, it, vi } from 'vitest'
import { act, renderHook, waitFor } from '@testing-library/react'

import type { ConnectChatParams } from '@/api/studioChat'
import type { AgentChatAttachParams } from '@/agents/useAgentChat'
import type { ChatMsg, PlanSnapshot } from '@/components/chat/chatTypes'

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

import useCodeChat, { CODE_WATCH_POLL_MS, PLAN_APPROVAL_MESSAGE, applyCodeEvent, historyToCodeMessages } from '../useCodeChat'
import { buildChronologicalActivityRenderIndex } from '@/components/chat/toolActivity'
import { setPendingTurn } from '../pendingTurn'
import { CodeMode } from '../codeModes'

function snapshot(sequence: number, status: 'pending' | 'running' = 'pending'): PlanSnapshot {
  return {
    plan_id: 'p1', revision: 1, sequence, goal: 'Add index.html',
    document: { context: 'ctx', what_not_to_do: 'none', verification: 'curl' },
    steps: [{ name: 'write', description: 'Write index.html', details: 'd', files: [], status }],
  } as unknown as PlanSnapshot
}

function run(events: Array<[string, Record<string, unknown>]>): ChatMsg[] {
  return events.reduce<ChatMsg[]>((m, [t, d]) => applyCodeEvent(m, t, d), [])
}

describe('applyCodeEvent', () => {
  it('segments text across tool boundaries', () => {
    const msgs = run([
      ['text', { text: 'Hello ' }], ['text', { text: 'world' }],
      ['tool_call', { name: 'shell_command', args: { command: 'ls' } }],
      ['tool_result', { name: 'shell_command', result: 'ok' }],
      ['text', { text: 'Done' }], ['done', {}],
    ])
    expect(msgs.map(m => m.type)).toEqual(['agent', 'tool_call', 'tool_result', 'agent'])
    expect((msgs[0] as { content: string }).content).toBe('Hello world')
    expect((msgs[3] as { content: string }).content).toBe('Done')
  })

  it('keeps one plan per plan_id across snapshots', () => {
    const msgs = run([
      ['subtask_progress', { event_type: 'plan_snapshot', snapshot: snapshot(1) }],
      ['subtask_progress', { event_type: 'plan_snapshot', snapshot: snapshot(2, 'running') }],
    ])
    const plans = msgs.filter(m => m.type === 'plan')
    expect(plans).toHaveLength(1)
    expect((plans[0] as { steps: { status: string }[] }).steps[0].status).toBe('running')
  })

  it('live reducer and history restore yield the same plan message', () => {
    const live = run([['subtask_progress', { event_type: 'plan_snapshot', snapshot: snapshot(2) }]])
    const restored = historyToCodeMessages([
      { type: 'plan', snapshot: snapshot(1) },
      { type: 'plan', snapshot: snapshot(2) },
    ])
    expect(restored).toEqual(live)
  })

  it('setup checklist snapshots upsert one executing plan and restore identically', () => {
    const checklist = (sequence: number, statuses: string[], lifecycle = 'executing'): PlanSnapshot => ({
      plan_id: 'setup-checklist-s1', revision: 1, sequence, goal: 'Set up the environment — astonish',
      document: { plan_id: 'setup-checklist-s1', revision: 1, sequence, lifecycle },
      steps: [
        { name: 'install-go', description: 'Install Go 1.26.1', status: statuses[0] },
        { name: 'build', description: 'Run make build-all', status: statuses[1] },
      ],
    }) as unknown as PlanSnapshot
    const live = run([
      ['subtask_progress', { event_type: 'plan_snapshot', snapshot: checklist(1, ['pending', 'pending']) }],
      ['subtask_progress', { event_type: 'plan_snapshot', snapshot: checklist(2, ['running', 'pending']) }],
      ['subtask_progress', { event_type: 'plan_snapshot', snapshot: checklist(3, ['complete', 'running']) }],
    ])
    const plans = live.filter(m => m.type === 'plan')
    expect(plans).toHaveLength(1)
    expect((plans[0] as { steps: { status: string }[] }).steps.map(s => s.status)).toEqual(['complete', 'running'])
    const restored = historyToCodeMessages([{ type: 'plan', snapshot: checklist(3, ['complete', 'running']) }])
    expect(restored).toEqual(live)
  })

  it('keeps ask_user questions live and on restore, identically', () => {
    const question = { questionId: 'q-1', kind: 'select', prompt: 'Which remote?', options: [{ id: 'a', label: 'Publish' }] }
    const live = run([
      ['tool_call', { name: 'ask_user', args: {} }],
      ['tool_result', { name: 'ask_user', result: { questionId: 'q-1' } }],
      ['chat_question', question],
    ])
    expect(live[live.length - 1]).toMatchObject({ type: 'chat_question', questionId: 'q-1', prompt: 'Which remote?' })
    const restored = historyToCodeMessages([
      { type: 'tool_call', toolName: 'ask_user', toolArgs: {} },
      { type: 'tool_result', toolName: 'ask_user', toolResult: { questionId: 'q-1' } },
      { type: 'chat_question', QuestionID: 'q-1', QuestionKind: 'select', Prompt: 'Which remote?', Options: question.options },
    ])
    expect(restored[restored.length - 1]).toEqual(live[live.length - 1])
  })
})

describe('historyToCodeMessages grouping', () => {
  it('drops artifact receipts so interleaved tool results stay in one fold', () => {
    const restored = historyToCodeMessages([
      { type: 'user', content: 'Create a web tetris game' },
      { type: 'agent', content: 'Writing files' },
      ...['a', 'b', 'c', 'd'].map(f => ({ type: 'tool_call', toolName: 'write_file', toolArgs: { path: f } })),
      ...['a', 'b', 'c', 'd'].flatMap(f => [
        { type: 'tool_result', toolName: 'write_file', toolResult: 'ok' },
        { type: 'artifact', content: `/root/workspace/${f}` },
      ]),
      { type: 'tool_call', toolName: 'shell_command', toolArgs: { command: 'ls' } },
      { type: 'tool_result', toolName: 'shell_command', toolResult: 'ok' },
      { type: 'agent', content: 'Done' },
    ])
    expect(restored.some(m => m.type === 'artifact')).toBe(false)
    const { activityByStart } = buildChronologicalActivityRenderIndex(restored)
    expect(activityByStart.size).toBe(1)
    const [fold] = [...activityByStart.values()]
    expect(fold.steps).toHaveLength(5)
  })
})

describe('useCodeChat', () => {
  beforeEach(() => {
    connectChat.mockReset().mockReturnValue(new AbortController())
    connectChatStream.mockReset().mockImplementation(() => new AbortController())
    fetchSessionHistory.mockReset().mockResolvedValue({ id: 's', title: '', messages: [] })
    fetchSessionStatus.mockReset().mockResolvedValue({ sessionId: 's', running: false })
  })

  it.each([
    [CodeMode.Normal, {}, ['planMode', 'graphPlanMode']],
    [CodeMode.Plan, { graphPlanMode: true }, ['planMode']],
  ] as const)('send in %s mode passes the Code Cloud app and mode flags', async (mode, flags, absent) => {
    const { result } = renderHook(() => useCodeChat('s1'))
    await waitFor(() => expect(result.current.loading).toBe(false))
    act(() => result.current.send('build it', { mode, autoApprove: true }))
    const params = connectChat.mock.calls[0][0]
    expect(params).toMatchObject({ sessionId: 's1', message: 'build it', appName: 'astonish_cloud', autoApprove: true, ...flags })
    for (const key of absent) expect(params[key]).toBeUndefined()
    expect(result.current.messages[0]).toEqual({ type: 'user', content: 'build it' })
  })

  it('approvePlan sends the TUI approval text with approvedPlanExecution', async () => {
    const { result } = renderHook(() => useCodeChat('s2'))
    await waitFor(() => expect(result.current.loading).toBe(false))
    act(() => result.current.approvePlan(false))
    expect(connectChat.mock.calls[0][0]).toMatchObject({ message: PLAN_APPROVAL_MESSAGE, approvedPlanExecution: true, autoApprove: false })
    expect(connectChat.mock.calls[0][0].planMode).toBeUndefined()
  })

  it('holds the pending first turn until the session is ready', async () => {
    setPendingTurn({ sessionId: 's4', text: 'later', mode: CodeMode.Normal, autoApprove: true })
    const { result, rerender } = renderHook(({ ready }) => useCodeChat('s4', undefined, { ready }), { initialProps: { ready: false } })
    await waitFor(() => expect(result.current.loading).toBe(false))
    expect(connectChat).not.toHaveBeenCalled()
    rerender({ ready: true })
    await waitFor(() => expect(connectChat).toHaveBeenCalledTimes(1))
    expect(connectChat.mock.calls[0][0]).toMatchObject({ message: 'later' })
    rerender({ ready: true })
    expect(connectChat).toHaveBeenCalledTimes(1)
  })

  it('sends the pending first turn exactly once', async () => {
    setPendingTurn({ sessionId: 's3', text: 'first', mode: CodeMode.Plan, autoApprove: true })
    const { result, rerender } = renderHook(() => useCodeChat('s3'))
    rerender()
    await waitFor(() => expect(result.current.loading).toBe(false))
    expect(connectChat).toHaveBeenCalledTimes(1)
    expect(connectChat.mock.calls[0][0]).toMatchObject({ message: 'first', graphPlanMode: true })
    expect(fetchSessionHistory).not.toHaveBeenCalled()
  })

  it('sends the mode as modelMode and the pending first-turn model', async () => {
    setPendingTurn({ sessionId: 's7', text: 'first', mode: CodeMode.Plan, autoApprove: true, provider: 'anthropic', model: 'claude-4' })
    const { result } = renderHook(() => useCodeChat('s7'))
    await waitFor(() => expect(result.current.loading).toBe(false))
    expect(connectChat.mock.calls[0][0]).toMatchObject({ message: 'first', modelMode: 'plan', provider: 'anthropic', model: 'claude-4' })
    act(() => result.current.send('next', { mode: CodeMode.Normal, autoApprove: true }))
    const next = connectChat.mock.calls[1][0] as ConnectChatParams
    expect(next.modelMode).toBe('normal')
    expect(next.provider).toBeUndefined()
    expect(next.model).toBeUndefined()
  })

  it('a late onDone from an aborted stream does not end the next stream', async () => {
    const { result } = renderHook(() => useCodeChat('s6'))
    await waitFor(() => expect(result.current.loading).toBe(false))
    act(() => result.current.send('first', { mode: CodeMode.Normal, autoApprove: true }))
    const first = connectChat.mock.calls[0][0] as { onDone: () => void }
    act(() => result.current.send('second', { mode: CodeMode.Normal, autoApprove: true }))
    expect(result.current.isStreaming).toBe(true)
    act(() => first.onDone())
    expect(result.current.isStreaming).toBe(true)
    const second = connectChat.mock.calls[1][0] as { onDone: () => void }
    act(() => second.onDone())
    expect(result.current.isStreaming).toBe(false)
  })

  it('watch attaches to a server-started turn and reloads history when it ends', async () => {
    vi.useFakeTimers()
    try {
      const { result } = renderHook(() => useCodeChat('s5', undefined, { watch: true }))
      await act(async () => { await Promise.resolve(); await Promise.resolve() })
      expect(connectChatStream).not.toHaveBeenCalled()
      fetchSessionStatus.mockResolvedValue({ sessionId: 's5', running: true })
      await act(async () => { vi.advanceTimersByTime(CODE_WATCH_POLL_MS); await Promise.resolve(); await Promise.resolve() })
      expect(connectChatStream).toHaveBeenCalledTimes(1)
      expect(result.current.isStreaming).toBe(true)
      // While attached, ticks do not attach again.
      await act(async () => { vi.advanceTimersByTime(CODE_WATCH_POLL_MS); await Promise.resolve() })
      expect(connectChatStream).toHaveBeenCalledTimes(1)
      const { onEvent, onDone } = connectChatStream.mock.calls[0][0] as { onEvent: (t: string, d: Record<string, unknown>) => void; onDone: () => void }
      act(() => onEvent('text', { text: 'live role work' }))
      expect(result.current.messages.at(-1)).toMatchObject({ type: 'agent', content: 'live role work' })
      fetchSessionHistory.mockResolvedValue({ id: 's5', title: '', messages: [{ type: 'user', content: 'handoff' }, { type: 'agent', content: 'live role work' }] })
      fetchSessionStatus.mockResolvedValue({ sessionId: 's5', running: false })
      await act(async () => { onDone(); await Promise.resolve(); await Promise.resolve() })
      expect(result.current.isStreaming).toBe(false)
      expect(result.current.messages.map(m => m.type)).toEqual(['user', 'agent'])
    } finally {
      vi.useRealTimers()
    }
  })

  it('readOnly never sends', async () => {
    setPendingTurn({ sessionId: 's6', text: 'nope', mode: CodeMode.Normal, autoApprove: true })
    const { result } = renderHook(() => useCodeChat('s6', undefined, { readOnly: true }))
    await waitFor(() => expect(result.current.loading).toBe(false))
    act(() => result.current.send('hello', { mode: CodeMode.Normal, autoApprove: true }))
    act(() => result.current.approvePlan(true))
    expect(connectChat).not.toHaveBeenCalled()
    expect(result.current.messages).toEqual([])
  })

  it('an empty session id loads nothing', async () => {
    const { result } = renderHook(() => useCodeChat('', undefined, { watch: true, readOnly: true }))
    await waitFor(() => expect(result.current.loading).toBe(false))
    expect(fetchSessionHistory).not.toHaveBeenCalled()
  })

  it('passes the transport and app name through', async () => {
    const transport = {
      connect: vi.fn((_p: ConnectChatParams) => new AbortController()),
      attach: vi.fn((_p: AgentChatAttachParams) => new AbortController()),
      status: vi.fn().mockResolvedValue({ running: false }),
      stop: vi.fn().mockResolvedValue(undefined),
      history: vi.fn().mockResolvedValue([]),
    }
    const { result } = renderHook(() => useCodeChat('l1', undefined, { transport, appName: 'astonish_code' }))
    await waitFor(() => expect(result.current.loading).toBe(false))
    expect(transport.history).toHaveBeenCalledWith('l1', 'astonish_code')
    act(() => result.current.send('build it', { mode: CodeMode.Plan, autoApprove: false }))
    expect(transport.connect.mock.calls[0][0]).toMatchObject({ sessionId: 'l1', appName: 'astonish_code', graphPlanMode: true })
    expect(connectChat).not.toHaveBeenCalled()
    expect(fetchSessionHistory).not.toHaveBeenCalled()
  })
})
