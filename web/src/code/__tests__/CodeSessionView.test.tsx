import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import type { CodeProject, CodeSession, CodeSetupStep } from '@/api/code'
import type { ChatMsg, PlanMessage } from '@/components/chat/chatTypes'

const chat = {
  messages: [] as ChatMsg[], isStreaming: false, loading: false, error: null, lastUserText: null,
  send: vi.fn(), stop: vi.fn(), approvePlan: vi.fn(), respondApproval: vi.fn(), answerQuestion: vi.fn(),
}
vi.mock('../useCodeChat', () => ({ default: () => chat }))
vi.mock('../SandboxPanel', () => ({ default: ({ running, source, plan, focus, browserSignal }: { running: boolean; source?: string; plan?: { goal: string } | null; focus?: { tab: string }; browserSignal?: number }) => <div data-testid="sandbox" data-source={source} data-plan={plan?.goal ?? ''} data-focus={focus?.tab ?? ''} data-browser={browserSignal ?? 0}>{running ? 'running' : 'stopped'}</div> }))
const deleteCodeSession = vi.fn()
vi.mock('@/api/code', async (orig) => ({
  ...(await orig<typeof import('@/api/code')>()),
  deleteCodeSession: (...a: unknown[]) => deleteCodeSession(...a),
  pauseCodeSession: vi.fn().mockResolvedValue({}),
  resumeCodeSession: vi.fn().mockResolvedValue({}),
  getCodeProject: (...a: unknown[]) => getCodeProject(...a),
  saveEnvironment: (...a: unknown[]) => saveEnvironment(...a),
  getEnvironmentPreview: (...a: unknown[]) => getEnvironmentPreview(...a),
  completeSetupStep: (...a: unknown[]) => completeSetupStep(...a),
  getCodeSession: (...a: unknown[]) => getCodeSession(...a),
  retryCodeSessionStartup: vi.fn(),
}))
const getCodeSession = vi.fn()
const getCodeProject = vi.fn()
const saveEnvironment = vi.fn()
const getEnvironmentPreview = vi.fn()
const completeSetupStep = vi.fn()

import CodeSessionView from '../CodeSessionView'

const now = new Date().toISOString()
const session = (status: CodeSession['status']): CodeSession => ({ id: 's1', title: 'Todo app', status, createdAt: now, updatedAt: now, container: 'astn-sess-s1' })

describe('CodeSessionView', () => {
  beforeEach(() => {
    chat.messages = []
    chat.approvePlan.mockReset()
    deleteCodeSession.mockReset().mockResolvedValue(undefined)
    getCodeProject.mockReset().mockRejectedValue(new Error('no project'))
    saveEnvironment.mockReset()
    getEnvironmentPreview.mockReset().mockResolvedValue({ supported: true, sizeBytes: 2 * 1024 * 1024 * 1024, excludes: ['tmp'], trackedChanges: [], totalTrackedChanges: 0, services: [], branch: 'main' })
    completeSetupStep.mockReset()
  })

  it('shows the startup overlay and disables the composer until the session is ready', async () => {
    const startup = { steps: [{ id: 'container', label: 'Starting container', status: 'running' }, { id: 'ready', label: 'Ready', status: 'pending' }], current: 'container', done: false }
    const onChanged = vi.fn()
    getCodeSession.mockReset().mockResolvedValue({ ...session('running'), startup: { ...startup, done: true, steps: startup.steps.map(s => ({ ...s, status: 'done' })) } })
    render(<CodeSessionView session={{ ...session('starting'), startup } as CodeSession} theme="dark" onChanged={onChanged} onNavigate={vi.fn()} />)
    expect(screen.getByText('Starting your session')).toBeInTheDocument()
    const box = screen.getByLabelText('Message Astonish')
    expect(box).toBeDisabled()
    expect(box).toHaveAttribute('placeholder', 'Starting session…')
    await waitFor(() => expect(screen.queryByText('Starting your session')).not.toBeInTheDocument(), { timeout: 4000 })
    expect(screen.getByLabelText('Message Astonish')).not.toBeDisabled()
    expect(onChanged).toHaveBeenCalled()
  })

  it('disables the composer and shows the banner when paused', () => {
    render(<CodeSessionView session={session('paused')} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    expect(screen.getByText(/Session paused\. The container is stopped/)).toBeInTheDocument()
    const box = screen.getByLabelText('Message Astonish')
    expect(box).toBeDisabled()
    expect(box).toHaveAttribute('placeholder', 'Session paused — resume to continue')
    expect(screen.getByTestId('sandbox').textContent).toBe('stopped')
  })

  it('shows the inactivity notice for idle-paused sessions', () => {
    const { unmount } = render(<CodeSessionView session={{ ...session('paused'), pausedReason: 'idle', idleLimitMinutes: 30 }} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    expect(screen.getByTestId('idle-paused')).toHaveTextContent('Paused after 30 min of inactivity')
    expect(screen.getAllByRole('button', { name: /Resume/ }).length).toBeGreaterThan(0)
    unmount()
    render(<CodeSessionView session={session('paused')} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    expect(screen.queryByTestId('idle-paused')).toBeNull()
    expect(screen.getByText(/Session paused\. The container is stopped/)).toBeInTheDocument()
  })

  it('opens the Compute tab when the agent calls a browser tool, not for history', () => {
    chat.messages = [{ type: 'tool_call', toolName: 'browser_navigate', toolArgs: {} }] as ChatMsg[]
    const { rerender } = render(<CodeSessionView session={session('running')} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    expect(screen.getByTestId('sandbox').dataset.browser).toBe('0')
    chat.messages = [...chat.messages, { type: 'tool_call', toolName: 'shell_command', toolArgs: {} }] as ChatMsg[]
    rerender(<CodeSessionView session={session('running')} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    expect(screen.getByTestId('sandbox').dataset.browser).toBe('0')
    chat.messages = [...chat.messages, { type: 'tool_call', toolName: 'browser_request_human', toolArgs: {} }] as ChatMsg[]
    rerender(<CodeSessionView session={session('running')} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    expect(screen.getByTestId('sandbox').dataset.browser).toBe('1')
    expect(screen.getByTestId('sandbox').dataset.focus).toBe('compute')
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

  it('shows the setup checklist as a compact card and in the panel Plan tab, without Approve', () => {
    chat.messages = [{
      type: 'plan', goal: 'Set up the environment — astonish',
      steps: [
        { name: 'install-go', description: 'Install Go 1.26.1', status: 'running' },
        { name: 'setup', description: 'Run astonish setup', status: 'pending' },
      ],
      snapshot: {
        plan_id: 'setup-checklist-s1', revision: 1, sequence: 1, goal: 'Set up the environment — astonish',
        document: { lifecycle: 'executing' },
        steps: [
          { name: 'install-go', description: 'Install Go 1.26.1', status: 'running' },
          { name: 'setup', description: 'Run astonish setup', status: 'pending' },
        ],
      },
    } as unknown as PlanMessage]
    render(<CodeSessionView session={session('running')} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    expect(screen.getByTestId('code-plan-summary')).toHaveTextContent('In progress · 0/2 phases · Install Go 1.26.1')
    expect(screen.getByTestId('sandbox')).toHaveAttribute('data-plan', 'Set up the environment — astonish')
    expect(screen.getByTestId('sandbox')).toHaveAttribute('data-focus', 'plan')
    expect(screen.queryByRole('button', { name: /Approve plan/ })).toBeNull()
  })

  it('approving from the plan card calls approvePlan; View plan reopens the panel', async () => {
    chat.messages = [{
      type: 'plan', goal: 'Add index.html', context: 'ctx',
      steps: [{ name: 'write', description: 'Write index.html', files: [], status: 'pending' }],
    } as unknown as PlanMessage]
    render(<CodeSessionView session={session('running')} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    await userEvent.click(screen.getByRole('button', { name: /Approve plan/ }))
    expect(chat.approvePlan).toHaveBeenCalledWith(true)
    await userEvent.click(screen.getByRole('button', { name: 'Toggle sandbox panel' }))
    expect(screen.queryByTestId('sandbox')).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: /View plan/ }))
    expect(screen.getByTestId('sandbox')).toHaveAttribute('data-focus', 'plan')
  })

  const stepProject = (step: Partial<CodeSetupStep>): CodeProject => ({
    id: 'p1', slug: 'p', name: 'p', repoOwner: 'o', repoName: 'p', repoUrl: '', defaultBranch: 'main', private: true,
    currentEnv: 0, status: 'ready', steps: [], sessions: ['s1'], createdAt: now, updatedAt: now,
    setup: { steps: [{ id: 'environment', title: 'Set up the environment', status: 'in_progress', advice: 'recommended', reason: '', sessionId: 's1', ...step } as CodeSetupStep] },
  })
  const bound = (): CodeSession => ({ ...session('running'), projectId: 'p1', role: 'project' })

  it('has one Save as environment, in the header, which shows the snapshot progress', async () => {
    getCodeProject.mockResolvedValue(stepProject({}))
    const publishing: CodeProject = {
      ...stepProject({}), status: 'publishing', pipeline: 'environment', currentEnv: 0,
      envs: [{ version: 1, status: 'building', sizeBytes: 0, createdAt: now }],
      steps: [{ id: 'snapshot', status: 'running' }, { id: 'prove', status: 'pending' }, { id: 'publish', status: 'pending' }],
    }
    saveEnvironment.mockImplementation(async () => { getCodeProject.mockResolvedValue(publishing); return publishing })
    render(<CodeSessionView session={bound()} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    await waitFor(() => expect(getCodeProject).toHaveBeenCalled())
    expect(screen.getAllByRole('button', { name: /Save as environment/ })).toHaveLength(1)
    expect(screen.queryByTestId('setup-banner')).toBeNull()
    await userEvent.click(screen.getByTestId('header-save-env'))
    const dialog = await screen.findByTestId('save-env-dialog')
    expect(await within(dialog).findByTestId('save-env-size')).toHaveTextContent('2.0 GB')
    await userEvent.click(within(dialog).getByRole('button', { name: /^Save$/ }))
    await waitFor(() => expect(saveEnvironment).toHaveBeenCalledWith('p1', 's1', undefined))
    expect(await screen.findByTestId('header-env-saving')).toHaveTextContent(/(Saving snapshot · building Env v1|Saving environment) — Snapshot the session/)
    expect(screen.queryByTestId('header-save-env')).toBeNull()
  })

  it('shows Save as environment in the header of project sessions only', async () => {
    getCodeProject.mockResolvedValue(stepProject({ sessionId: 'other' }))
    const { unmount } = render(<CodeSessionView session={bound()} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    const header = screen.getByTestId('header-save-env')
    expect(header).toBeEnabled()
    await userEvent.click(header)
    expect(await screen.findByTestId('save-env-dialog')).toBeInTheDocument()
    expect(getEnvironmentPreview).toHaveBeenCalledWith('p1', 's1')
    unmount()
    render(<CodeSessionView session={session('running')} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    expect(screen.queryByTestId('header-save-env')).toBeNull()
    expect(screen.getByRole('button', { name: /Publish to GitHub/ })).toBeInTheDocument()
  })

  it('shows the snapshot error with the file that holds a secret', async () => {
    getCodeProject.mockResolvedValue({
      ...stepProject({}), status: 'failed', pipeline: 'environment',
      steps: [{ id: 'snapshot', status: 'failed', error: 'secret value found in: /opt/leak.txt — remove it (secrets are injected at session start)' }],
    })
    render(<CodeSessionView session={bound()} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    expect(await screen.findByTestId('env-save-failed')).toHaveTextContent('Snapshot the session failed: secret value found in: /opt/leak.txt')
    expect(screen.getByTestId('header-save-env')).toBeEnabled()
  })

  it('Mark step done (header) shows why the step is not done yet', async () => {
    getCodeProject.mockResolvedValue(stepProject({ id: 'understand', title: 'Understand the project' }))
    completeSetupStep.mockResolvedValue({ done: false, message: 'Commit AGENTS.md first', project: stepProject({ id: 'understand', title: 'Understand the project' }) })
    render(<CodeSessionView session={bound()} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    await userEvent.click(await screen.findByRole('button', { name: /Mark step done/ }))
    await waitFor(() => expect(completeSetupStep).toHaveBeenCalledWith('p1', 'understand', 's1'))
    expect(await screen.findByTestId('setup-step-note')).toHaveTextContent('Commit AGENTS.md first')
    expect(screen.getAllByRole('button', { name: /Save as environment/ })).toHaveLength(1)
  })

  it('shows Step done for a finished step and nothing extra for other sessions', async () => {
    getCodeProject.mockResolvedValue(stepProject({ id: 'understand', title: 'Understand the project', status: 'done' }))
    const { unmount } = render(<CodeSessionView session={bound()} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    expect(await screen.findByTestId('header-step-done')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Mark step done/ })).toBeNull()
    unmount()
    getCodeProject.mockResolvedValue(stepProject({ sessionId: 'other' }))
    render(<CodeSessionView session={bound()} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    await waitFor(() => expect(getCodeProject).toHaveBeenCalledTimes(2))
    expect(screen.queryByTestId('header-step-done')).toBeNull()
    expect(screen.queryByRole('button', { name: /Mark step done/ })).toBeNull()
    expect(screen.queryByTestId('session-notice')).toBeNull()
  })

  it('offers Save again in a finished environment step', async () => {
    getCodeProject.mockResolvedValue(stepProject({ status: 'done' }))
    render(<CodeSessionView session={bound()} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    expect(await screen.findByRole('button', { name: /Save again/ })).toBeInTheDocument()
  })

  it('labels the container with the env a project session boots from', () => {
    const { unmount } = render(<CodeSessionView session={{ ...session('starting'), projectId: 'p1', envVersion: 1, role: 'project' }} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    expect(screen.getByText('Provisioning Env v1 container')).toBeInTheDocument()
    expect(screen.getByTestId('sandbox')).toHaveAttribute('data-source', 'Env v1')
    unmount()
    render(<CodeSessionView session={session('starting')} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    expect(screen.getByText('Provisioning @base container')).toBeInTheDocument()
    expect(screen.getByTestId('sandbox')).toHaveAttribute('data-source', '@base')
  })

  it('shows pinned Makefile targets as one header control with a menu', async () => {
    getCodeProject.mockResolvedValue({ ...stepProject({ sessionId: 'other' }), pinnedTargets: ['daemon', 'test'] })
    render(<CodeSessionView session={bound()} theme="dark" onChanged={vi.fn()} onNavigate={vi.fn()} />)
    expect(await screen.findByRole('button', { name: 'Run daemon' })).toBeEnabled()
    await userEvent.click(screen.getByRole('button', { name: 'Pinned targets' }))
    expect(await screen.findByRole('menuitem', { name: 'Run test from menu' })).toBeInTheDocument()
  })
})
