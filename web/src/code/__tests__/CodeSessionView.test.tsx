import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import type { CodeSession } from '@/api/code'
import type { ChatMsg, PlanMessage } from '@/components/chat/chatTypes'

const chat = {
  messages: [] as ChatMsg[], isStreaming: false, loading: false, error: null, lastUserText: null,
  send: vi.fn(), stop: vi.fn(), approvePlan: vi.fn(), respondApproval: vi.fn(), answerQuestion: vi.fn(),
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

  it('renders an ask_user question and sends the chosen answer', async () => {
    chat.answerQuestion.mockReset()
    chat.messages = [
      { type: 'user', content: 'commit and push' },
      { type: 'tool_call', toolName: 'ask_user', toolArgs: {} },
      { type: 'tool_result', toolName: 'ask_user', toolResult: {} },
      { type: 'chat_question', questionId: 'q-1', kind: 'select', prompt: 'No GitHub remote yet. How should I push?', options: [{ id: 'publish', label: 'Use Publish to GitHub' }, { id: 'skip', label: 'Skip the push' }] },
    ] as ChatMsg[]
    render(<CodeSessionView session={session('running')} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    expect(screen.getByTestId('code-question')).toBeInTheDocument()
    expect(screen.getByText('No GitHub remote yet. How should I push?')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('radio', { name: /Use Publish to GitHub/ }))
    expect(chat.answerQuestion).toHaveBeenCalledWith('q-1', 'Use Publish to GitHub', expect.anything(), true)
  })

  it('shows an answered question as plain text, not a picker', () => {
    chat.messages = [
      { type: 'chat_question', questionId: 'q-1', kind: 'yesno', prompt: 'Push now?', options: [] },
      { type: 'user', content: 'Yes' },
    ] as ChatMsg[]
    render(<CodeSessionView session={session('running')} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    expect(screen.queryByTestId('code-question')).toBeNull()
    expect(screen.getByText('Push now?')).toBeInTheDocument()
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

  it('shows Publish to GitHub for standalone sessions, disabled while paused', () => {
    const { unmount } = render(<CodeSessionView session={session('running')} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    expect(screen.getByText('standalone')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Publish to GitHub/ })).toBeEnabled()
    unmount()
    render(<CodeSessionView session={session('paused')} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    const btn = screen.getByRole('button', { name: /Publish to GitHub/ })
    expect(btn).toBeDisabled()
    expect(btn.parentElement).toHaveAttribute('title', 'Resume the session to publish')
  })

  it('shows the project pill and hides Publish for project sessions', () => {
    const { unmount } = render(<CodeSessionView session={{ ...session('running'), projectId: 'p1', envVersion: 2, role: 'project' }} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    expect(screen.getByText('project · Env v2')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Publish to GitHub/ })).not.toBeInTheDocument()
    unmount()
    render(<CodeSessionView session={{ ...session('running'), projectId: 'p1', role: 'origin' }} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    expect(screen.getByText('project · origin')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Publish to GitHub/ })).not.toBeInTheDocument()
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
