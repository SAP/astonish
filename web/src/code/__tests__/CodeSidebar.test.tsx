import { describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import CodeSidebar from '../CodeSidebar'
import type { CodeProject, CodeSession } from '@/api/code'

const now = new Date().toISOString()

function session(partial: Partial<CodeSession> & Pick<CodeSession, 'id' | 'title' | 'status'>): CodeSession {
  return { createdAt: now, updatedAt: now, ...partial }
}

function project(partial: Partial<CodeProject> & Pick<CodeProject, 'id' | 'name'>): CodeProject {
  return {
    slug: partial.id, repoOwner: 'me', repoName: partial.name, repoUrl: '', defaultBranch: 'main', private: true,
    currentEnv: 1, status: 'ready', steps: [], sessions: [], createdAt: now, updatedAt: now, ...partial,
  }
}

describe('CodeSidebar', () => {
  it('shows the brand row and empty state', () => {
    render(<CodeSidebar sessions={[]} loading={false} activeId="" onNavigate={vi.fn()} />)
    expect(screen.getByText('Astonish Code')).toBeInTheDocument()
    expect(screen.getByText('Cloud')).toBeInTheDocument()
    expect(screen.getByText('No sessions yet')).toBeInTheDocument()
    expect(screen.getByText(/spins up a container/)).toBeInTheDocument()
  })

  it('opens Process Studio from its entry and marks it current', async () => {
    const onNavigate = vi.fn()
    const { rerender } = render(<CodeSidebar sessions={[]} loading={false} activeId="" onNavigate={onNavigate} />)
    const entry = screen.getByRole('button', { name: 'Process Studio' })
    expect(entry).not.toHaveAttribute('aria-current')
    await userEvent.click(entry)
    expect(onNavigate).toHaveBeenCalledWith('/code/processes')
    rerender(<CodeSidebar sessions={[]} loading={false} activeId="" onNavigate={onNavigate} activeView="processes" />)
    expect(screen.getByRole('button', { name: 'Process Studio' })).toHaveAttribute('aria-current', 'page')
  })

  it('shows skeleton rows while loading', () => {
    render(<CodeSidebar sessions={[]} loading activeId="" onNavigate={vi.fn()} />)
    expect(screen.getByTestId('code-sessions-loading')).toBeInTheDocument()
    expect(screen.queryByText('No sessions yet')).not.toBeInTheDocument()
  })

  it('shows an error with Retry', async () => {
    const onRetry = vi.fn()
    render(<CodeSidebar sessions={[]} loading={false} error="boom" activeId="" onNavigate={vi.fn()} onRetry={onRetry} />)
    await userEvent.click(screen.getByRole('button', { name: /Retry/ }))
    expect(onRetry).toHaveBeenCalledOnce()
  })

  it('lists sessions with status aria-labels and highlights the active one', async () => {
    const onNavigate = vi.fn()
    const sessions = [
      session({ id: 'a', title: 'Todo app', status: 'running' }),
      session({ id: 'b', title: 'Blog', status: 'paused' }),
      session({ id: 'c', title: 'Broken', status: 'error' }),
      session({ id: 'd', title: 'Fresh', status: 'starting' }),
      session({ id: 'e', title: 'Busy', status: 'running', isRunning: true }),
    ]
    render(<CodeSidebar sessions={sessions} loading={false} activeId="b" onNavigate={onNavigate} />)

    expect(screen.getByRole('button', { name: 'session Todo app running' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'session Broken error' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'session Fresh starting' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'session Busy working' })).toBeInTheDocument()
    const active = screen.getByRole('button', { name: 'session Blog paused' })
    expect(active).toHaveAttribute('aria-current', 'page')
    expect(active.className).toContain('bg-[color:var(--item-active)]')
    expect(screen.getByText('5')).toBeInTheDocument()
    expect(screen.getAllByText('just now').length).toBe(5)

    await userEvent.click(screen.getByRole('button', { name: 'session Todo app running' }))
    expect(onNavigate).toHaveBeenCalledWith('/code/s/a')
  })

  it('labels a session with a Factory run by its open items', () => {
    const sessions = [
      session({ id: 'f', title: 'Coupons', status: 'running', isRunning: true, process: { status: 'running', open: 3, done: 2, total: 5 } }),
      session({ id: 'w', title: 'Waiting', status: 'running', process: { status: 'waiting_user', open: 1, done: 0, total: 1 } }),
      session({ id: 'g', title: 'Receipts', status: 'running', process: { status: 'interrupted', open: 1, done: 0, total: 1 } }),
      session({ id: 'h', title: 'Plain', status: 'running', process: null }),
      session({ id: 'i', title: 'Refused', status: 'running', process: { status: 'interrupted', open: 1, done: 0, total: 1, reason: 'recovery refused: the session no longer exists' } }),
      session({ id: 'j', title: 'Gated', status: 'running', process: { status: 'waiting_user', open: 1, done: 1, total: 2, gates: 1 } }),
    ]
    render(<CodeSidebar sessions={sessions} loading={false} activeId="" onNavigate={vi.fn()} />)
    expect(screen.getByRole('button', { name: 'session Coupons Factory · 3 open' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'session Receipts Factory · paused' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'session Refused Factory · interrupted' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'session Waiting Factory · waiting for you' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'session Plain running' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'session Gated Factory · needs your approval' })).toBeInTheDocument()
  })

  it('shows the empty Projects copy and no P1 footer', () => {
    render(<CodeSidebar sessions={[]} loading={false} activeId="" onNavigate={vi.fn()} />)
    expect(screen.getByText('No projects yet — publish a session or import a repository.')).toBeInTheDocument()
    expect(screen.queryByText(/coming next/)).not.toBeInTheDocument()
  })

  it('shows project skeleton rows while projects load', () => {
    render(<CodeSidebar sessions={[]} loading={false} projectsLoading activeId="" onNavigate={vi.fn()} />)
    expect(screen.getByTestId('code-projects-loading')).toBeInTheDocument()
  })

  it('renders the Projects group with nested sessions and excludes them from Sessions', async () => {
    const onNavigate = vi.fn()
    const onNew = vi.fn()
    const projects = [
      project({ id: 'p1', name: 'todo-app' }),
      project({ id: 'p2', name: 'blog', currentEnv: 0, status: 'publishing' }),
    ]
    const sessions = [
      session({ id: 'o', title: 'Origin', status: 'running', projectId: 'p1', role: 'origin' }),
      session({ id: 'n', title: 'Feature', status: 'running', projectId: 'p1', envVersion: 1, role: 'project' }),
      session({ id: 's', title: 'Scratch', status: 'running' }),
    ]
    render(<CodeSidebar sessions={sessions} projects={projects} loading={false} activeId="" onNavigate={onNavigate} onNewProjectSession={onNew} />)

    const nested = screen.getByRole('list', { name: 'todo-app sessions' })
    expect(within(nested).getByRole('button', { name: 'session Origin running' })).toBeInTheDocument()
    expect(within(nested).getByRole('button', { name: 'session Feature running' })).toBeInTheDocument()
    expect(within(nested).getByLabelText('origin')).toBeInTheDocument()
    const standalone = screen.getByRole('list', { name: 'Sessions' })
    expect(within(standalone).getAllByRole('button').map(b => b.getAttribute('aria-label'))).toEqual(['session Scratch running'])

    await userEvent.click(screen.getByRole('button', { name: 'project todo-app ready' }))
    expect(onNavigate).toHaveBeenCalledWith('/code/p/p1')

    expect(screen.getByRole('button', { name: 'New session in blog' })).toBeDisabled()
    await userEvent.click(screen.getByRole('button', { name: 'New session in todo-app' }))
    expect(onNew).toHaveBeenCalledWith('p1')
  })

  it('nests a pending session under its project, disabled, and disables the project +', () => {
    const onNew = vi.fn()
    render(
      <CodeSidebar
        sessions={[session({ id: 'pending-1', title: 'todo-app', status: 'starting', projectId: 'p1' })]}
        loading={false}
        activeId=""
        onNavigate={vi.fn()}
        projects={[project({ id: 'p1', name: 'todo-app' })]}
        onNewProjectSession={onNew}
      />,
    )
    const nested = within(screen.getByRole('list', { name: 'todo-app sessions' }))
    const row = nested.getByRole('button', { name: 'session todo-app starting' })
    expect(row).toBeDisabled()
    expect(screen.getByRole('button', { name: 'New session in todo-app' })).toBeDisabled()
  })

  it('the + in the Sessions header starts a new session (no big New session button)', async () => {
    const onNavigate = vi.fn()
    render(<CodeSidebar sessions={[]} loading={false} activeId="x" onNavigate={onNavigate} />)
    const plus = screen.getByRole('button', { name: 'New session' })
    expect(plus.parentElement).toHaveTextContent(/^Sessions/)
    expect(plus).not.toHaveTextContent(/New session/)
    await userEvent.click(plus)
    expect(onNavigate).toHaveBeenCalledWith('/code')
  })

  it('Import repository button in the Projects header navigates to the import page', async () => {
    const onNavigate = vi.fn()
    render(<CodeSidebar sessions={[]} loading={false} activeId="" onNavigate={onNavigate} />)
    await userEvent.click(screen.getByRole('button', { name: 'Import repository' }))
    expect(onNavigate).toHaveBeenCalledWith('/code/import')
  })

  it('enables a project + for an imported project without an environment', () => {
    const projects = [project({ id: 'p1', name: 'imported', currentEnv: 0, status: 'ready', cloneUrl: 'https://github.com/o/imported.git' }), project({ id: 'p2', name: 'creating', currentEnv: 0, status: 'publishing' })]
    render(<CodeSidebar sessions={[]} projects={projects} loading={false} activeId="" onNavigate={vi.fn()} />)
    expect(screen.getByRole('button', { name: 'New session in imported' })).toBeEnabled()
    expect(screen.getByRole('button', { name: 'New session in creating' })).toBeDisabled()
  })
})
