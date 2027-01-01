import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import CodeHome from '../CodeHome'
import { CODE_SUGGESTIONS, CodeMode, loadCodeMode, modeRequestFlags, nextCodeMode, titleFrom } from '../codeModes'
import { setPendingTurn, takePendingProcess, takePendingTurn } from '../pendingTurn'
import CodeApp from '../CodeApp'

vi.mock('../ProjectView', () => ({
  default: ({ projectId }: { projectId: string }) => <div data-testid="project-view">{projectId}</div>,
}))

vi.mock('../ImportProjectView', () => ({
  default: () => <div data-testid="import-view" />,
}))

vi.mock('../ProcessStudio', () => ({
  default: ({ packId }: { packId: string }) => <div data-testid="process-studio">{packId}</div>,
}))

vi.mock('../CodeSessionView', () => ({
  default: ({ session }: { session: { title: string } }) => <h2>{`session view ${session.title}`}</h2>,
}))

vi.mock('@/api/code', async () => {
  const actual = await vi.importActual<typeof import('@/api/code')>('@/api/code')
  return {
    ...actual,
    listCodeSessions: vi.fn().mockResolvedValue([]),
    createCodeSession: vi.fn(),
    getCodeSession: vi.fn(),
    listCodeProjects: vi.fn().mockResolvedValue([]),
    createProjectSession: vi.fn(),
    listCodeProcessPacks: vi.fn().mockResolvedValue({
      defaultPackId: 'software-dev',
      packs: [{ id: 'software-dev', name: 'Software development', version: '2', digest: 'x', tracks: [{ id: 'feature', description: '' }, { id: 'bug', description: '' }, { id: 'chore', description: '' }] }],
    }),
  }
})

import { CodeApiError, createCodeSession, createProjectSession, getCodeSession, listCodeProcessPacks, listCodeProjects, listCodeSessions, type CodeProject, type CodeSession } from '@/api/code'

function project(partial: Partial<CodeProject> & Pick<CodeProject, 'id' | 'name' | 'currentEnv'>): CodeProject {
  return {
    slug: partial.id, repoOwner: 'me', repoName: partial.name, repoUrl: '', defaultBranch: 'main', private: true,
    status: partial.currentEnv > 0 ? 'ready' : 'publishing', steps: [], sessions: [], createdAt: '', updatedAt: '',
    ...partial,
  }
}

function radio(name: string) {
  return screen.getByRole('radio', { name })
}

describe('codeModes', () => {
  it('toggles Normal ↔ Plan (TUI parity)', () => {
    expect(nextCodeMode(CodeMode.Normal)).toBe(CodeMode.Plan)
    expect(nextCodeMode(CodeMode.Plan)).toBe(CodeMode.Normal)
  })

  it('maps modes to chat request flags', () => {
    expect(modeRequestFlags(CodeMode.Normal)).toEqual({})
    // Plan is the codegraph-guided plan mode, sent as graphPlanMode like the TUI.
    expect(modeRequestFlags(CodeMode.Plan)).toEqual({ graphPlanMode: true })
  })

  it('cycles Factory only where it is allowed and never restores it in a session', () => {
    expect(nextCodeMode(CodeMode.Plan, { allowFactory: true })).toBe(CodeMode.Factory)
    expect(nextCodeMode(CodeMode.Factory, { allowFactory: true })).toBe(CodeMode.Normal)
    expect(modeRequestFlags(CodeMode.Factory)).toEqual({})
    localStorage.setItem('astonish-code-mode', 'factory')
    expect(loadCodeMode()).toBe(CodeMode.Normal)
    expect(loadCodeMode({ allowFactory: true })).toBe(CodeMode.Factory)
    localStorage.removeItem('astonish-code-mode')
  })

  it('ignores unknown stored modes', () => {
    localStorage.setItem('astonish-code-mode', 'factory')
    expect(loadCodeMode()).toBe(CodeMode.Normal)
  })
})

describe('pendingTurn', () => {
  it('returns the turn once and clears it', () => {
    setPendingTurn({ sessionId: 'x', text: 'hi', mode: CodeMode.Plan, autoApprove: true })
    expect(takePendingTurn('x')).toEqual({ sessionId: 'x', text: 'hi', mode: CodeMode.Plan, autoApprove: true })
    expect(takePendingTurn('x')).toBeUndefined()
  })
})

describe('titleFrom', () => {
  it('uses the first line, capped at 60 chars', () => {
    expect(titleFrom('  Build a todo app\nwith tests')).toBe('Build a todo app')
    const long = 'x'.repeat(80)
    expect(titleFrom(long).length).toBeLessThanOrEqual(60)
  })
})

const DEFAULT_PACKS = {
  defaultPackId: 'software-dev',
  packs: [{ id: 'software-dev', name: 'Software development', version: '2', digest: 'x', tracks: [{ id: 'feature', description: '' }, { id: 'bug', description: '' }, { id: 'chore', description: '' }] }],
}

describe('CodeHome', () => {
  beforeEach(() => {
    localStorage.clear()
    vi.mocked(listCodeProcessPacks).mockReset()
    vi.mocked(listCodeProcessPacks).mockResolvedValue(DEFAULT_PACKS)
  })

  it('renders the headline, context strip and three suggestion chips', () => {
    render(<CodeHome onStart={vi.fn()} />)
    expect(screen.getByRole('heading', { name: 'What should we build?' })).toBeInTheDocument()
    expect(screen.getByText('Cloud sandbox')).toBeInTheDocument()
    expect(screen.getByRole('combobox', { name: 'Project' })).toHaveValue('')
    expect(screen.getByRole('option', { name: 'No project (from scratch)' })).toBeInTheDocument()
    expect(screen.getByText('@base container')).toBeInTheDocument()
    for (const s of CODE_SUGGESTIONS) {
      expect(screen.getByRole('button', { name: s })).toBeInTheDocument()
    }
    expect(screen.getByRole('radiogroup', { name: 'Mode' })).toBeInTheDocument()
    expect(radio('Normal')).toHaveAttribute('aria-checked', 'true')
    expect(screen.getByRole('switch', { name: 'Auto-approve' })).toBeChecked()
  })

  it('chip starts immediately with the selected mode', async () => {
    const onStart = vi.fn()
    render(<CodeHome onStart={onStart} />)
    await userEvent.click(radio('Plan'))
    await userEvent.click(screen.getByRole('button', { name: CODE_SUGGESTIONS[0] }))
    expect(onStart).toHaveBeenCalledWith({ text: CODE_SUGGESTIONS[0], mode: CodeMode.Plan, autoApprove: true })
  })

  it('Shift+Tab cycles the mode and updates the placeholder', () => {
    render(<CodeHome onStart={vi.fn()} />)
    const box = screen.getByRole('textbox', { name: 'Message Astonish' })
    expect(box).toHaveAttribute('placeholder', 'Describe what to build from scratch…')
    fireEvent.keyDown(box, { key: 'Tab', shiftKey: true })
    expect(radio('Plan')).toHaveAttribute('aria-checked', 'true')
    expect(box).toHaveAttribute('placeholder', 'Describe the goal — Astonish plans before building…')
    expect(screen.queryByRole('radio', { name: 'Graph Plan' })).toBeNull()
    fireEvent.keyDown(box, { key: 'Tab', shiftKey: true })
    expect(radio('Factory')).toHaveAttribute('aria-checked', 'true')
    expect(box).toHaveAttribute('placeholder', 'Describe the feature or fix…')
    fireEvent.keyDown(box, { key: 'Tab', shiftKey: true })
    expect(radio('Normal')).toHaveAttribute('aria-checked', 'true')
  })

  it('Factory shows the track select, hides Auto-approve and starts with the track', async () => {
    const onStart = vi.fn()
    render(<CodeHome onStart={onStart} />)
    expect(screen.queryByRole('combobox', { name: 'Track' })).toBeNull()
    await userEvent.click(radio('Factory'))
    expect(screen.queryByRole('switch', { name: 'Auto-approve' })).toBeNull()
    expect(screen.getByText('The Orchestrator runs the team')).toBeInTheDocument()
    const box = screen.getByRole('textbox', { name: 'Message Astonish' })
    await userEvent.type(box, 'Add a coupon field')
    // Auto (no track) by default.
    await userEvent.click(screen.getByRole('button', { name: 'Start' }))
    expect(onStart).toHaveBeenLastCalledWith({ text: 'Add a coupon field', mode: CodeMode.Factory, autoApprove: true })
    await screen.findByRole('option', { name: 'Bug' })
    await userEvent.selectOptions(screen.getByRole('combobox', { name: 'Track' }), 'bug')
    await userEvent.type(box, 'Coupons fail')
    await userEvent.click(screen.getByRole('button', { name: 'Start' }))
    expect(onStart).toHaveBeenLastCalledWith({ text: 'Coupons fail', mode: CodeMode.Factory, autoApprove: true, track: 'bug' })
    await userEvent.click(radio('Normal'))
    expect(screen.queryByRole('combobox', { name: 'Track' })).toBeNull()
  })

  it('Factory with a project offers its processes, preselects its default and starts with the chosen one', async () => {
    vi.mocked(listCodeProcessPacks).mockImplementation(async (projectId?: string) => projectId === 'p1'
      ? {
          defaultPackId: 'my-copy',
          packs: [
            { id: 'my-copy', name: 'My copy', version: '1.0.1', digest: 'c', tracks: [{ id: 'feature', description: '' }] },
            { id: 'software-dev', name: 'Software development', builtin: true, version: '2', digest: 'x', tracks: [{ id: 'feature', description: '' }, { id: 'bug', description: '' }] },
          ],
        }
      : { defaultPackId: 'software-dev', packs: [{ id: 'software-dev', name: 'Software development', version: '2', digest: 'x', tracks: [{ id: 'feature', description: '' }, { id: 'bug', description: '' }] }] })
    const onStart = vi.fn()
    render(<CodeHome onStart={onStart} projects={[project({ id: 'p1', name: 'todo', currentEnv: 2 })]} />)
    await userEvent.click(radio('Factory'))
    await userEvent.selectOptions(screen.getByRole('combobox', { name: 'Project' }), 'p1')
    const picker = await screen.findByRole('combobox', { name: 'Process' })
    await screen.findByRole('option', { name: 'Default (My copy)' })
    expect(picker).toHaveValue('')
    expect(within(picker).getAllByRole('option').map(o => o.textContent)).toEqual(['Default (My copy)', 'Software development'])
    const box = screen.getByRole('textbox', { name: 'Message Astonish' })
    await userEvent.type(box, 'Add coupons')
    await userEvent.click(screen.getByRole('button', { name: 'Start' }))
    expect(onStart).toHaveBeenLastCalledWith({ text: 'Add coupons', mode: CodeMode.Factory, autoApprove: true, projectId: 'p1' })
    await userEvent.selectOptions(picker, 'software-dev')
    // The tracks follow the chosen process.
    await screen.findByRole('option', { name: 'Bug' })
    await userEvent.type(box, 'Add coupons')
    await userEvent.click(screen.getByRole('button', { name: 'Start' }))
    expect(onStart).toHaveBeenLastCalledWith({ text: 'Add coupons', mode: CodeMode.Factory, autoApprove: true, projectId: 'p1', packId: 'software-dev' })
    expect(listCodeProcessPacks).toHaveBeenCalledWith('p1')
    await userEvent.click(radio('Normal'))
  })

  it('Enter submits, Shift+Enter does not, empty is not submitted', async () => {
    const onStart = vi.fn()
    render(<CodeHome onStart={onStart} />)
    const box = screen.getByRole('textbox', { name: 'Message Astonish' })

    fireEvent.keyDown(box, { key: 'Enter' })
    expect(onStart).not.toHaveBeenCalled()
    expect(screen.getByRole('button', { name: 'Send' })).toBeDisabled()

    await userEvent.type(box, 'Build a blog')
    fireEvent.keyDown(box, { key: 'Enter', shiftKey: true })
    expect(onStart).not.toHaveBeenCalled()

    fireEvent.keyDown(box, { key: 'Enter' })
    expect(onStart).toHaveBeenCalledWith({ text: 'Build a blog', mode: CodeMode.Normal, autoApprove: true })
    expect(box).toHaveValue('')
  })

  it('passes autoApprove=false when the switch is off', async () => {
    const onStart = vi.fn()
    render(<CodeHome onStart={onStart} />)
    await userEvent.click(screen.getByRole('switch', { name: 'Auto-approve' }))
    await userEvent.click(screen.getByRole('button', { name: CODE_SUGGESTIONS[1] }))
    expect(onStart).toHaveBeenCalledWith(expect.objectContaining({ autoApprove: false }))
  })

  it('persists the last mode across mounts', async () => {
    const { unmount } = render(<CodeHome onStart={vi.fn()} />)
    await userEvent.click(radio('Plan'))
    unmount()
    expect(localStorage.getItem('astonish-code-mode')).toBe('plan')
    render(<CodeHome onStart={vi.fn()} />)
    expect(radio('Plan')).toHaveAttribute('aria-checked', 'true')
  })

  it('target picker lists only projects with a published env and starts with projectId', async () => {
    const onStart = vi.fn()
    const projects = [
      project({ id: 'p1', name: 'todo', currentEnv: 2 }),
      project({ id: 'p2', name: 'building', currentEnv: 0 }),
    ]
    render(<CodeHome onStart={onStart} projects={projects} />)
    const picker = screen.getByRole('combobox', { name: 'Project' })
    expect(screen.getAllByRole('option').map(o => o.textContent)).toEqual(['No project (from scratch)', 'todo · Env v2'])
    await userEvent.selectOptions(picker, 'p1')
    expect(screen.getByText('Env v2 container')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: CODE_SUGGESTIONS[0] }))
    expect(onStart).toHaveBeenCalledWith({ text: CODE_SUGGESTIONS[0], mode: CodeMode.Normal, autoApprove: true, projectId: 'p1' })
  })

  it('shows the import link when onImport is given', async () => {
    const onImport = vi.fn()
    render(<CodeHome onStart={vi.fn()} onImport={onImport} />)
    await userEvent.click(screen.getByRole('button', { name: 'Have an existing repo? Import it as a project' }))
    expect(onImport).toHaveBeenCalledOnce()
  })

  it('shows a creation error with Retry', async () => {
    const onRetry = vi.fn()
    render(<CodeHome onStart={vi.fn()} error="sandbox is disabled" onRetry={onRetry} />)
    expect(screen.getByRole('alert')).toHaveTextContent('sandbox is disabled')
    await userEvent.click(screen.getByRole('button', { name: /Retry/ }))
    expect(onRetry).toHaveBeenCalledOnce()
  })
})

describe('CodeApp', () => {
  beforeEach(() => {
    localStorage.clear()
    vi.mocked(listCodeSessions).mockResolvedValue([])
    vi.mocked(listCodeProjects).mockResolvedValue([])
  })

  it('starting with a project creates the session through the project endpoint', async () => {
    vi.mocked(listCodeProjects).mockResolvedValue([project({ id: 'p1', name: 'todo', currentEnv: 1 })])
    vi.mocked(createProjectSession).mockResolvedValue({
      id: 'ps-1', title: 'x', status: 'starting', createdAt: '', updatedAt: '', projectId: 'p1', envVersion: 1, role: 'project',
    })
    const onNavigate = vi.fn()
    render(<CodeApp theme="dark" sessionId="" onNavigate={onNavigate} />)
    await screen.findByRole('option', { name: 'todo · Env v1' })
    await userEvent.selectOptions(screen.getByRole('combobox', { name: 'Project' }), 'p1')
    await userEvent.click(screen.getByRole('button', { name: CODE_SUGGESTIONS[1] }))
    await waitFor(() => expect(onNavigate).toHaveBeenCalledWith('/code/s/ps-1'))
    expect(createProjectSession).toHaveBeenCalledWith('p1', CODE_SUGGESTIONS[1])
    expect(createCodeSession).not.toHaveBeenCalled()
  })

  it('the optimistic row of a project start nests under the project', async () => {
    vi.mocked(listCodeProjects).mockResolvedValue([project({ id: 'p1', name: 'todo', currentEnv: 1 })])
    let resolve: (s: CodeSession) => void = () => {}
    vi.mocked(createProjectSession).mockImplementation(() => new Promise(r => { resolve = r }))
    render(<CodeApp theme="dark" sessionId="" onNavigate={vi.fn()} />)
    await screen.findByRole('option', { name: 'todo · Env v1' })
    await userEvent.selectOptions(screen.getByRole('combobox', { name: 'Project' }), 'p1')
    await userEvent.click(screen.getByRole('button', { name: CODE_SUGGESTIONS[1] }))
    const nested = await screen.findByRole('list', { name: 'todo sessions' })
    expect(within(nested).getByRole('button', { name: /starting/ })).toBeDisabled()
    resolve({ id: 'ps-1', title: 't', status: 'starting', projectId: 'p1', createdAt: '', updatedAt: '' })
  })

  it('renders the import page for #/code/import and the home link navigates there', async () => {
    const onNavigate = vi.fn()
    const { unmount } = render(<CodeApp theme="dark" sessionId="" onNavigate={onNavigate} />)
    await userEvent.click(await screen.findByRole('button', { name: 'Have an existing repo? Import it as a project' }))
    expect(onNavigate).toHaveBeenCalledWith('/code/import')
    unmount()
    render(<CodeApp theme="dark" sessionId="" subView="import" onNavigate={vi.fn()} />)
    expect(await screen.findByTestId('import-view')).toBeInTheDocument()
  })

  it('renders Process Studio for #/code/processes/:id', async () => {
    render(<CodeApp theme="dark" sessionId="" subView="processes" subKey="my-copy" onNavigate={vi.fn()} />)
    expect(await screen.findByTestId('process-studio')).toHaveTextContent('my-copy')
    expect(screen.getByRole('button', { name: 'Process Studio' })).toHaveAttribute('aria-current', 'page')
  })

  it('renders the project page for a project route', async () => {
    render(<CodeApp theme="dark" sessionId="" projectId="p9" onNavigate={vi.fn()} />)
    expect(await screen.findByTestId('project-view')).toHaveTextContent('p9')
  })

  it('creates a session, stores the pending turn and navigates to it', async () => {
    vi.mocked(createCodeSession).mockResolvedValue({
      id: 'new-1', title: 'Build a todo app with Vite and React', status: 'starting',
      createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:00:00Z',
    })
    const onNavigate = vi.fn()
    render(<CodeApp theme="dark" sessionId="" onNavigate={onNavigate} />)
    await screen.findByText('No sessions yet')
    await userEvent.click(radio('Plan'))
    await userEvent.click(screen.getByRole('button', { name: CODE_SUGGESTIONS[0] }))

    await waitFor(() => expect(onNavigate).toHaveBeenCalledWith('/code/s/new-1'))
    expect(createCodeSession).toHaveBeenCalledWith(CODE_SUGGESTIONS[0])
    expect(takePendingTurn('new-1')).toEqual({ sessionId: 'new-1', text: CODE_SUGGESTIONS[0], mode: CodeMode.Plan, autoApprove: true })
  })

  it('a Factory start stores a pending process run, not a chat turn', async () => {
    vi.mocked(createCodeSession).mockResolvedValue({
      id: 'new-f', title: 'Add a coupon field', status: 'starting',
      createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:00:00Z',
    })
    const onNavigate = vi.fn()
    render(<CodeApp theme="dark" sessionId="" onNavigate={onNavigate} />)
    await screen.findByText('No sessions yet')
    await userEvent.click(radio('Factory'))
    await screen.findByRole('option', { name: 'Feature' })
    await userEvent.selectOptions(screen.getByRole('combobox', { name: 'Track' }), 'feature')
    await userEvent.type(screen.getByRole('textbox', { name: 'Message Astonish' }), 'Add a coupon field')
    await userEvent.click(screen.getByRole('button', { name: 'Start' }))
    await waitFor(() => expect(onNavigate).toHaveBeenCalledWith('/code/s/new-f'))
    expect(takePendingTurn('new-f')).toBeUndefined()
    expect(takePendingProcess('new-f')).toEqual({ sessionId: 'new-f', request: 'Add a coupon field', track: 'feature' })
    localStorage.removeItem('astonish-code-mode')
  })

  it('shows an inline error when creation fails', async () => {
    vi.mocked(createCodeSession).mockRejectedValue(new Error('sandbox is disabled'))
    const onNavigate = vi.fn()
    render(<CodeApp theme="light" sessionId="" onNavigate={onNavigate} />)
    await userEvent.click(screen.getByRole('button', { name: CODE_SUGGESTIONS[2] }))
    expect(await screen.findByRole('alert')).toHaveTextContent('sandbox is disabled')
    expect(onNavigate).not.toHaveBeenCalled()
    expect(screen.getByText('No sessions yet')).toBeInTheDocument()
  })

  it('renders the session view for a session route', async () => {
    vi.mocked(listCodeSessions).mockResolvedValue([
      { id: 's1', title: 'Todo app', status: 'running', createdAt: '', updatedAt: '' },
    ])
    render(<CodeApp theme="dark" sessionId="s1" onNavigate={vi.fn()} />)
    expect(await screen.findByRole('heading', { name: 'session view Todo app' })).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'What should we build?' })).not.toBeInTheDocument()
  })

  it('shows Session not found for an unknown session route', async () => {
    vi.mocked(listCodeSessions).mockResolvedValue([])
    vi.mocked(getCodeSession).mockRejectedValue(new CodeApiError('session not found', 404))
    render(<CodeApp theme="dark" sessionId="gone" onNavigate={vi.fn()} />)
    expect(await screen.findByText('Session not found')).toBeInTheDocument()
  })

  it('shows the lookup error with Retry (not Session not found) when the lookup fails otherwise', async () => {
    vi.mocked(listCodeSessions).mockResolvedValue([])
    vi.mocked(getCodeSession).mockRejectedValue(new CodeApiError('internal error', 500))
    render(<CodeApp theme="dark" sessionId="s-err" onNavigate={vi.fn()} />)
    expect(await screen.findByText("Couldn't load the session: internal error")).toBeInTheDocument()
    expect(screen.queryByText('Session not found')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Retry' })).toBeInTheDocument()
  })
})
