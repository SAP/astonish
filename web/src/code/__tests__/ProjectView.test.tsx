import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { CodeApiError, type CodeProject } from '@/api/code'

vi.mock('@/api/code', async (orig) => ({
  ...(await orig<typeof import('@/api/code')>()),
  getCodeProject: vi.fn(),
  retryCodeProject: vi.fn(),
  createProjectSession: vi.fn(),
  cancelCodeProject: vi.fn(),
  deleteCodeProject: vi.fn(),
}))

import { cancelCodeProject, createProjectSession, deleteCodeProject, getCodeProject, retryCodeProject } from '@/api/code'
import ProjectView from '../ProjectView'
import { formatStepDuration } from '../projectFormat'

const now = new Date().toISOString()

function project(partial: Partial<CodeProject> = {}): CodeProject {
  return {
    id: 'p1', slug: 'todo', name: 'todo-app', repoOwner: 'octo', repoName: 'todo-app', repoUrl: 'https://github.com/octo/todo-app',
    defaultBranch: 'main', private: true, currentEnv: 0, status: 'publishing', steps: [], originSessionId: 'o1', sessions: ['o1'],
    createdAt: now, updatedAt: now, ...partial,
  }
}

describe('formatStepDuration', () => {
  it('formats seconds and minutes', () => {
    expect(formatStepDuration('2026-01-01T00:00:00Z', '2026-01-01T00:00:12Z')).toBe('12s')
    expect(formatStepDuration('2026-01-01T00:00:00Z', '2026-01-01T00:01:04Z')).toBe('1m 04s')
    expect(formatStepDuration(undefined, undefined)).toBe('')
  })
})

describe('ProjectView', () => {
  beforeEach(() => {
    vi.mocked(getCodeProject).mockReset()
    vi.mocked(retryCodeProject).mockReset()
    vi.mocked(createProjectSession).mockReset()
  })

  it('renders the seven pipeline rows in order with the running log tail', async () => {
    vi.mocked(getCodeProject).mockResolvedValue(project({
      steps: [
        { id: 'create_repo', status: 'done', startedAt: '2026-01-01T00:00:00Z', finishedAt: '2026-01-01T00:00:02Z' },
        { id: 'push', status: 'running', startedAt: now, log: 'Writing objects: 100%' },
      ],
    }))
    render(<ProjectView projectId="p1" onNavigate={vi.fn()} />)
    const pipeline = await screen.findByRole('list', { name: 'Publish pipeline' })
    const rows = within(pipeline).getAllByRole('listitem')
    expect(rows.map(r => r.getAttribute('aria-label'))).toEqual([
      'Create repository done',
      'Commit and push running',
      'Codify environment pending',
      'Build template pending',
      'Capture pending',
      'Prove in a fresh container pending',
      'Publish pending',
    ])
    expect(within(rows[0]).getByText('2s')).toBeInTheDocument()
    expect(screen.getByTestId('step-log-push')).toHaveTextContent('Writing objects: 100%')
    expect(screen.getByTestId('project-env-badge')).toHaveTextContent('building…')
    expect(screen.getByRole('link', { name: /octo\/todo-app/ })).toHaveAttribute('href', 'https://github.com/octo/todo-app')
  })

  it('shows Retry from this step on failure and calls retryCodeProject', async () => {
    vi.mocked(getCodeProject).mockResolvedValue(project({
      status: 'failed',
      steps: [
        { id: 'create_repo', status: 'done' }, { id: 'push', status: 'done' }, { id: 'codify', status: 'done' },
        { id: 'build', status: 'failed', log: 'npm ERR! missing script', error: 'install exited 1' },
      ],
    }))
    vi.mocked(retryCodeProject).mockResolvedValue(project({ status: 'publishing' }))
    render(<ProjectView projectId="p1" onNavigate={vi.fn()} />)
    expect(await screen.findByTestId('step-log-build')).toHaveTextContent(/npm ERR! missing script\s*install exited 1/)
    await userEvent.click(screen.getByRole('button', { name: /Retry from this step/ }))
    await waitFor(() => expect(retryCodeProject).toHaveBeenCalledWith('p1'))
  })

  it('disables New session until an env is published', async () => {
    vi.mocked(getCodeProject).mockResolvedValue(project())
    render(<ProjectView projectId="p1" onNavigate={vi.fn()} />)
    expect(await screen.findByRole('button', { name: /New session/ })).toBeDisabled()
    expect(screen.getByText('Available after the first environment is proven')).toBeInTheDocument()
    expect(screen.getByText('origin')).toBeInTheDocument()
  })

  it('shows the env summary and creates a project session when ready', async () => {
    vi.mocked(getCodeProject).mockResolvedValue(project({
      status: 'ready', currentEnv: 1, env: { version: 1, sizeBytes: 5 * 1024 * 1024, provenAt: now },
      steps: [{ id: 'publish', status: 'done' }],
    }))
    vi.mocked(createProjectSession).mockResolvedValue({ id: 'n1', title: 't', status: 'starting', createdAt: now, updatedAt: now, projectId: 'p1', envVersion: 1, role: 'project' })
    const onNavigate = vi.fn()
    render(<ProjectView projectId="p1" onNavigate={onNavigate} />)
    expect(await screen.findByTestId('project-env-summary')).toHaveTextContent('Env v1 ready · 5.0 MB · proven just now')
    expect(screen.getByTestId('project-env-badge')).toHaveTextContent('Env v1')
    await userEvent.click(screen.getByRole('button', { name: /New session/ }))
    await waitFor(() => expect(onNavigate).toHaveBeenCalledWith('/code/s/n1'))
    expect(createProjectSession).toHaveBeenCalledWith('p1')
  })

  it('shows Project not found for a 404', async () => {
    vi.mocked(getCodeProject).mockRejectedValue(new CodeApiError('project not found', 404))
    render(<ProjectView projectId="gone" onNavigate={vi.fn()} />)
    expect(await screen.findByText('Project not found')).toBeInTheDocument()
  })

  it('shows a load error with Retry', async () => {
    vi.mocked(getCodeProject).mockRejectedValueOnce(new CodeApiError('boom', 500)).mockResolvedValueOnce(project())
    render(<ProjectView projectId="p1" onNavigate={vi.fn()} />)
    expect(await screen.findByRole('alert')).toHaveTextContent('boom')
    await userEvent.click(screen.getByRole('button', { name: /Retry/ }))
    expect(await screen.findByRole('list', { name: 'Publish pipeline' })).toBeInTheDocument()
  })

  it('cancels a running publish', async () => {
    vi.mocked(getCodeProject).mockResolvedValue(project({ status: 'publishing', steps: [{ id: 'build', status: 'running' }] }))
    vi.mocked(cancelCodeProject).mockResolvedValue(project({ status: 'failed', steps: [{ id: 'build', status: 'failed', error: 'Cancelled' }] }))
    render(<ProjectView projectId="p1" onNavigate={vi.fn()} />)
    await userEvent.click(await screen.findByRole('button', { name: /Cancel publishing/ }))
    expect(cancelCodeProject).toHaveBeenCalledWith('p1')
    expect(await screen.findByRole('button', { name: /Retry from this step/ })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Cancel publishing/ })).toBeNull()
  })

  it('deletes a failed project after confirmation and leaves the page', async () => {
    vi.mocked(getCodeProject).mockResolvedValue(project({ status: 'failed', steps: [{ id: 'build', status: 'failed', error: 'boom' }] }))
    vi.mocked(deleteCodeProject).mockResolvedValue()
    const onNavigate = vi.fn()
    const onChanged = vi.fn()
    render(<ProjectView projectId="p1" onNavigate={onNavigate} onChanged={onChanged} />)
    await userEvent.click(await screen.findByRole('button', { name: 'Delete project' }))
    expect(screen.getByTestId('project-delete-note')).toHaveTextContent('GitHub repository is not deleted')
    await userEvent.click(screen.getByRole('button', { name: /^Delete project$/ }))
    await waitFor(() => expect(deleteCodeProject).toHaveBeenCalledWith('p1'))
    expect(onNavigate).toHaveBeenCalledWith('/code')
    expect(onChanged).toHaveBeenCalled()
  })
})
