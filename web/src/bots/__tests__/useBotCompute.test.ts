import { describe, expect, it, vi } from 'vitest'
import { act, renderHook, waitFor } from '@testing-library/react'

import type { BotHandoff } from '@/api/bots'
import type { AgentRunView } from '@/agents/types'
import type { ChatMsg } from '@/components/chat/chatTypes'
import useBotCompute, { BOT_HANDOFF_DONE_TIMEOUT_MS, BOT_HANDOFF_LIST_TIMEOUT_MS } from '../useBotCompute'

const call = (toolName: string) => ({ type: 'tool_call', toolName, toolArgs: {} }) as unknown as ChatMsg

function runWith(actions: string[], status: 'running' | 'done' = 'running'): AgentRunView {
  return { handoffs: [{ id: 'H-1', role: 'researcher', items: ['TK-1'], status, attempt: 1, progress: { actions, updatedAt: '' } }] } as unknown as AgentRunView
}

const handoff = (sessionId: string, reason: string, id = `${sessionId}-h`): BotHandoff => ({ id, sessionId, reason, created: '' })

describe('useBotCompute', () => {
  it('a running handoff that has not used the browser is not browser activity', () => {
    const api = { list: vi.fn().mockResolvedValue([]), finish: vi.fn() }
    const { result, rerender } = renderHook(({ r }) => useBotCompute('b1', [], r, false, false, api), { initialProps: { r: null as AgentRunView | null } })
    rerender({ r: runWith(['shell_command: python3 check.py']) })
    rerender({ r: runWith(['shell_command: python3 check.py', 'edit_file: TK-29.md']) })
    expect(result.current.signal).toBe(0)
    rerender({ r: runWith(['edit_file: TK-29.md', 'browser_navigate: https://x']) })
    expect(result.current.signal).toBe(1)
  })

  it('signals new browser activity but not history', () => {
    const api = { list: vi.fn().mockResolvedValue([]), finish: vi.fn() }
    const history = [call('browser_navigate')]
    const { result, rerender } = renderHook(({ m }) => useBotCompute('b1', m, null, false, false, api), { initialProps: { m: history } })
    expect(result.current.signal).toBe(0)
    rerender({ m: [...history, call('browser_snapshot')] })
    expect(result.current.signal).toBe(1)
  })

  it('shows the live handoff from the server and Done ends exactly that session', async () => {
    const api = { list: vi.fn().mockResolvedValue([handoff('role-sess', 'Log in to YouTube'), handoff('main', 'older')]), finish: vi.fn().mockResolvedValue(undefined) }
    const { result } = renderHook(() => useBotCompute('b1', [], null, false, true, api))
    await waitFor(() => expect(result.current.request?.reason).toBe('Log in to YouTube'))
    expect(result.current.request?.sessionId).toBe('role-sess')
    api.list.mockResolvedValue([handoff('main', 'older')])
    await act(async () => { await result.current.finish() })
    expect(api.finish).toHaveBeenCalledWith('b1', { id: 'role-sess-h', sessionId: 'role-sess' }, expect.objectContaining({ signal: expect.any(AbortSignal) }))
    await waitFor(() => expect(result.current.request?.sessionId).toBe('main'))
  })

  it('a failed Done keeps the card and reports the error', async () => {
    const api = { list: vi.fn().mockResolvedValue([handoff('role-sess', 'Solve the CAPTCHA')]), finish: vi.fn().mockRejectedValue(new Error('browser handoff not found')) }
    const { result } = renderHook(() => useBotCompute('b1', [], null, false, true, api))
    await waitFor(() => expect(result.current.request).not.toBeNull())
    await act(async () => { await result.current.finish() })
    expect(result.current.finishError).toBe('browser handoff not found')
    expect(result.current.request?.sessionId).toBe('role-sess')
  })

  it('no live handoff means no card, even after a browser_request_human in history', async () => {
    const api = { list: vi.fn().mockResolvedValue([]), finish: vi.fn() }
    const { result } = renderHook(() => useBotCompute('b1', [call('browser_request_human')], null, false, true, api))
    await waitFor(() => expect(api.list).toHaveBeenCalled())
    expect(result.current.request).toBeNull()
  })

  it('a handoff replaced in the same session is a new card; Done targets the one shown', async () => {
    const api = { list: vi.fn().mockResolvedValue([handoff('role-sess', 'Log in', 'h1')]), finish: vi.fn().mockRejectedValue(new Error('browser handoff not found')) }
    const { result, rerender } = renderHook(({ s }) => useBotCompute('b1', [], null, false, true, api), { initialProps: { s: 0 } })
    await waitFor(() => expect(result.current.request?.id).toBe('h1'))
    // The agent replaced its handoff; the next read shows the new one.
    api.list.mockResolvedValue([handoff('role-sess', 'Solve the CAPTCHA', 'h2')])
    await act(async () => { await result.current.finish() })
    expect(api.finish).toHaveBeenCalledWith('b1', { id: 'h1', sessionId: 'role-sess' }, expect.objectContaining({ signal: expect.any(AbortSignal) }))
    rerender({ s: 1 })
    await waitFor(() => expect(result.current.request?.id).toBe('h2'))
    expect(result.current.request?.reason).toBe('Solve the CAPTCHA')
  })

  it('a poll that started before Done and answers after it does not bring the card back', async () => {
    let resolveSlow: (v: BotHandoff[]) => void = () => {}
    const api = {
      list: vi.fn().mockResolvedValue([handoff('role-sess', 'Log in', 'h1')]),
      finish: vi.fn().mockResolvedValue(undefined),
    }
    const { result, rerender } = renderHook(({ m }) => useBotCompute('b1', m, null, false, true, api), { initialProps: { m: [] as ChatMsg[] } })
    await waitFor(() => expect(result.current.request?.id).toBe('h1'))
    // New browser activity starts a poll that is slow (it read h1 before Done).
    api.list.mockImplementationOnce(() => new Promise<BotHandoff[]>(res => { resolveSlow = res }))
    rerender({ m: [call('browser_snapshot')] })
    await waitFor(() => expect(api.list).toHaveBeenCalledTimes(2))
    api.list.mockResolvedValue([])
    await act(async () => { await result.current.finish() })
    expect(result.current.request).toBeNull()
    await act(async () => { resolveSlow([handoff('role-sess', 'Log in', 'h1')]) })
    expect(result.current.request).toBeNull()
  })

  it('pending and error state belong to the card they were for', async () => {
    const api = { list: vi.fn().mockResolvedValue([handoff('role-sess', 'Log in', 'h1')]), finish: vi.fn().mockRejectedValue(new Error('browser handoff not found')) }
    const { result } = renderHook(() => useBotCompute('b1', [], null, false, true, api))
    await waitFor(() => expect(result.current.request?.id).toBe('h1'))
    api.list.mockResolvedValue([handoff('role-sess', 'Solve the CAPTCHA', 'h2')])
    await act(async () => { await result.current.finish() })
    await waitFor(() => expect(result.current.request?.id).toBe('h2'))
    expect(result.current.finishError).toBeNull()
    expect(result.current.finishing).toBe(false)
  })

  it('replies slower than the poll interval still apply (polls do not supersede each other)', async () => {
    vi.useFakeTimers()
    try {
      const slow = (list: BotHandoff[]) => () => new Promise<BotHandoff[]>(res => setTimeout(() => res(list), 10_000))
      const api = { list: vi.fn(slow([handoff('role-sess', 'Log in', 'h1')])), finish: vi.fn() }
      const { result } = renderHook(() => useBotCompute('b1', [], null, false, true, api))
      // Several poll ticks pass while the first reply is still on its way.
      await act(async () => { await vi.advanceTimersByTimeAsync(12_000) })
      expect(result.current.request?.id).toBe('h1')
      // Every later reply is slow as well; the replacement still shows.
      api.list.mockImplementation(slow([handoff('role-sess', 'Solve the CAPTCHA', 'h2')]))
      await act(async () => { await vi.advanceTimersByTimeAsync(30_000) })
      expect(result.current.request?.id).toBe('h2')
      // One poll at a time: no pile-up of requests.
      expect(api.list.mock.calls.length).toBeLessThanOrEqual(5)
    } finally {
      vi.useRealTimers()
    }
  })

  it('a poll started during Done cannot overwrite the list read after it', async () => {
    let resolveDone: () => void = () => {}
    const api = {
      list: vi.fn().mockResolvedValue([handoff('role-sess', 'Log in', 'h1')]),
      finish: vi.fn(() => new Promise<void>(res => { resolveDone = res })),
    }
    const { result, rerender } = renderHook(({ m }) => useBotCompute('b1', m, null, false, true, api), { initialProps: { m: [] as ChatMsg[] } })
    await waitFor(() => expect(result.current.request?.id).toBe('h1'))
    let finishing: Promise<void> = Promise.resolve()
    act(() => { finishing = result.current.finish() })
    // While Done is pending, browser activity asks for a refresh: it is not
    // started (Done owns the slot), so nothing can land after the post-Done
    // read.
    const callsBefore = api.list.mock.calls.length
    rerender({ m: [call('browser_snapshot')] })
    await act(async () => { await Promise.resolve() })
    expect(api.list.mock.calls.length).toBe(callsBefore)
    // Done finishes; the post-Done read shows the replacement and owns it.
    api.list.mockResolvedValue([handoff('role-sess', 'Solve the CAPTCHA', 'h2')])
    await act(async () => { resolveDone(); await finishing })
    await waitFor(() => expect(result.current.request?.id).toBe('h2'))
    expect(api.list.mock.calls.length).toBe(callsBefore + 1)
  })

  it('reports a process-local handoff registry from the server', async () => {
    const api = { list: vi.fn().mockResolvedValue({ handoffs: [], processLocal: true }), finish: vi.fn() }
    const { result } = renderHook(() => useBotCompute('b1', [], null, false, true, api))
    await waitFor(() => expect(result.current.processLocal).toBe(true))
  })

  it('a Done that never answers is aborted at its deadline and polling resumes', async () => {
    vi.useFakeTimers()
    try {
      let signal: AbortSignal | undefined
      const api = {
        list: vi.fn().mockResolvedValue([handoff('role-sess', 'Log in', 'h1')]),
        finish: vi.fn((_b: string, _h: unknown, opts?: { signal?: AbortSignal }) => {
          signal = opts?.signal
          return new Promise<void>((_res, rej) => { opts?.signal?.addEventListener('abort', () => rej(new Error('aborted'))) })
        }),
      }
      const { result } = renderHook(() => useBotCompute('b1', [], null, false, true, api))
      await act(async () => { await vi.advanceTimersByTimeAsync(10) })
      expect(result.current.request?.id).toBe('h1')
      let finishing: Promise<void> = Promise.resolve()
      act(() => { finishing = result.current.finish() })
      const callsBefore = api.list.mock.calls.length
      api.list.mockResolvedValue([handoff('role-sess', 'Solve the CAPTCHA', 'h2')])
      await act(async () => { await vi.advanceTimersByTimeAsync(BOT_HANDOFF_DONE_TIMEOUT_MS + 10); await finishing })
      expect(signal?.aborted).toBe(true)
      expect(result.current.finishing).toBe(false)
      expect(api.list.mock.calls.length).toBeGreaterThan(callsBefore)
      expect(result.current.request?.id).toBe('h2')
    } finally {
      vi.useRealTimers()
    }
  })

  it('a list request that never answers is aborted at its deadline and the next poll runs', async () => {
    vi.useFakeTimers()
    try {
      const signals: AbortSignal[] = []
      const api = {
        list: vi.fn((_b: string, opts?: { signal?: AbortSignal }) => {
          if (opts?.signal) signals.push(opts.signal)
          if (signals.length === 1) {
            return new Promise<BotHandoff[]>((_res, rej) => { opts?.signal?.addEventListener('abort', () => rej(new Error('aborted'))) })
          }
          return Promise.resolve([handoff('role-sess', 'Log in', 'h1')])
        }),
        finish: vi.fn(),
      }
      const { result } = renderHook(() => useBotCompute('b1', [], null, false, true, api))
      await act(async () => { await vi.advanceTimersByTimeAsync(BOT_HANDOFF_LIST_TIMEOUT_MS + 5_000) })
      expect(signals[0]?.aborted).toBe(true)
      expect(api.list.mock.calls.length).toBeGreaterThan(1)
      expect(result.current.request?.id).toBe('h1')
    } finally {
      vi.useRealTimers()
    }
  })
})
