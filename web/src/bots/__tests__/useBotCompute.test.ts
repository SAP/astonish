import { describe, expect, it } from 'vitest'
import { act, renderHook } from '@testing-library/react'

import type { AgentRunView } from '@/agents/types'
import type { ChatMsg } from '@/components/chat/chatTypes'
import useBotCompute, { leadHumanRequest, roleHumanRequest } from '../useBotCompute'

const call = (toolName: string, toolArgs: unknown = {}) => ({ type: 'tool_call', toolName, toolArgs }) as unknown as ChatMsg
const user = (content: string) => ({ type: 'user', content }) as unknown as ChatMsg

function runWith(actions: string[], status: 'running' | 'done' = 'running'): AgentRunView {
  return { handoffs: [{ id: 'H-1', role: 'researcher', items: ['TK-1'], status, attempt: 1, progress: { actions, updatedAt: '' } }] } as unknown as AgentRunView
}

describe('useBotCompute', () => {
  it('finds the Employee request until the user replies', () => {
    const asked = [user('go'), call('browser_navigate'), call('browser_request_human', { reason: 'Log in to YouTube' })]
    expect(leadHumanRequest(asked)).toMatchObject({ reason: 'Log in to YouTube', from: 'lead' })
    expect(leadHumanRequest([...asked, user('done')])).toBeNull()
  })

  it("finds a running specialist's request from its progress sample", () => {
    expect(roleHumanRequest(runWith(['browser_navigate: https://x', 'browser_request_human: Solve the CAPTCHA']))).toMatchObject({ reason: 'Solve the CAPTCHA', from: 'researcher' })
    expect(roleHumanRequest(runWith(['browser_request_human: Solve the CAPTCHA'], 'done'))).toBeNull()
  })

  it('a running handoff that has not used the browser is not browser activity', () => {
    const { result, rerender } = renderHook(({ r }) => useBotCompute([], r, false), { initialProps: { r: null as AgentRunView | null } })
    rerender({ r: runWith(['shell_command: python3 check.py']) })
    rerender({ r: runWith(['shell_command: python3 check.py', 'edit_file: TK-29.md']) })
    expect(result.current.signal).toBe(0)
    rerender({ r: runWith(['edit_file: TK-29.md', 'browser_navigate: https://x']) })
    expect(result.current.signal).toBe(1)
  })

  it('signals new browser activity but not history, and Done hides the request', () => {
    const history = [call('browser_navigate')]
    const { result, rerender } = renderHook(({ m, r }) => useBotCompute(m, r, false), { initialProps: { m: history, r: null as AgentRunView | null } })
    expect(result.current.signal).toBe(0)
    rerender({ m: history, r: runWith(['browser_snapshot']) })
    expect(result.current.signal).toBe(1)
    rerender({ m: history, r: runWith(['browser_snapshot', 'browser_request_human: Approve the login']) })
    expect(result.current.request?.reason).toBe('Approve the login')
    act(() => result.current.dismiss())
    expect(result.current.request).toBeNull()
  })
})
