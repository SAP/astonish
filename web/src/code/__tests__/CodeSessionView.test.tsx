import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import type { CodeSession } from '@/api/code'
import type { ChatMsg, PlanMessage } from '@/components/chat/chatTypes'

const chat = {
  messages: [] as ChatMsg[], isStreaming: false, loading: false, error: null, lastUserText: null,
  send: vi.fn(), stop: vi.fn(), approvePlan: vi.fn(), respondApproval: vi.fn(),
}
vi.mock('../useCodeChat', () => ({ default: () => chat }))
vi.mock('../SandboxPanel', () => ({ default: ({ running }: { running: boolean }) => <div data-testid="sandbox">{running ? 'running' : 'stopped'}</div> }))
const deleteCodeSession = vi.fn()
vi.mock('@/api/code', async (orig) => ({
  ...(await orig<typeof import('@/api/code')>()),
  deleteCodeSession: (...a: unknown[]) => deleteCodeSession(...a),
  pauseCodeSession: vi.fn().mockResolvedValue({}),
  resumeCodeSession: vi.fn().mockResolvedValue({}),
}))

import CodeSessionView from '../CodeSessionView'

const now = new Date().toISOString()
const session = (status: CodeSession['status']): CodeSession => ({ id: 's1', title: 'Todo app', status, createdAt: now, updatedAt: now, container: 'astn-sess-s1' })

describe('CodeSessionView', () => {
  beforeEach(() => {
    chat.messages = []
    chat.approvePlan.mockReset()
    deleteCodeSession.mockReset().mockResolvedValue(undefined)
  })

  it('disables the composer and shows the banner when paused', () => {
    render(<CodeSessionView session={session('paused')} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    expect(screen.getByText(/Session paused\. The container is stopped/)).toBeInTheDocument()
    const box = screen.getByLabelText('Message Astonish')
    expect(box).toBeDisabled()
    expect(box).toHaveAttribute('placeholder', 'Session paused — resume to continue')
    expect(screen.getByTestId('sandbox').textContent).toBe('stopped')
  })

  it('requires confirmation before deleting', async () => {
    const onNavigate = vi.fn()
    render(<CodeSessionView session={session('running')} theme="dark" onChanged={vi.fn()} onNavigate={onNavigate} />)
    await userEvent.click(screen.getByRole('button', { name: 'Delete session' }))
    expect(deleteCodeSession).not.toHaveBeenCalled()
    await userEvent.click(screen.getByRole('button', { name: /Delete session and container/ }))
    await waitFor(() => expect(deleteCodeSession).toHaveBeenCalledWith('s1'))
    expect(onNavigate).toHaveBeenCalledWith('/code')
  })

  it('renders the final agent answer as markdown in a bubble', () => {
    chat.messages = [
      { type: 'user', content: 'Create a web tetris game' },
      { type: 'agent', content: 'I built it.\n\n**What I checked:** files\n\n- one\n- two' },
    ] as ChatMsg[]
    render(<CodeSessionView session={session('running')} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    const bubble = screen.getByTestId('code-agent-bubble')
    expect(bubble.querySelector('.chat-bubble-agent .markdown-body')).not.toBeNull()
    expect(bubble.querySelectorAll('li')).toHaveLength(2)
    expect(bubble.querySelector('strong')?.textContent).toBe('What I checked:')
  })

  it('approving the plan card calls approvePlan', async () => {
    chat.messages = [{
      type: 'plan', goal: 'Add index.html', context: 'ctx',
      steps: [{ name: 'write', description: 'Write index.html', files: [], status: 'pending' }],
    } as unknown as PlanMessage]
    render(<CodeSessionView session={session('running')} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    await userEvent.click(screen.getByRole('button', { name: /Approve/ }))
    expect(chat.approvePlan).toHaveBeenCalledWith(true)
  })
})
