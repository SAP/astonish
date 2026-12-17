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
  rebuildCodeProject: vi.fn(),
  checkCodeProject: vi.fn(),
}))

import {
  cancelCodeProject, checkCodeProject, createProjectSession, deleteCodeProject, getCodeProject, rebuildCodeProject, retryCodeProject,
} from '@/api/code'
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
    vi.mocked(rebuildCodeProject).mockReset()
    vi.mocked(checkCodeProject).mockReset()
  })

  it('renders the seven pipeline rows in order with the running log tail', async () => {
    vi.mocked(getCodeProject).mockResolvedValue(project({
      steps: [
        { id: 'create_repo', status: 'done', startedAt: '2026-01-01T00:00:00Z', finishedAt: '2026-01-01T00:00:02Z' },
        { id: 'push', status: 'running', startedAt: now, log: 'Writing objects: 100%' },
      ],
    }))
    render(<ProjectView projectId="p1" onNavigate={vi.fn()} />)
    const pipeline = await screen.findByRole('list', { name: 'Pipeline' })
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

  it('shows the env versions table and creates a project session when ready', async () => {
    vi.mocked(getCodeProject).mockResolvedValue(project({
      status: 'ready', currentEnv: 1, env: { version: 1, sizeBytes: 5 * 1024 * 1024, provenAt: now },
      envs: [{ version: 1, status: 'proven', sizeBytes: 5 * 1024 * 1024, provenAt: now, createdAt: now, commitSha: 'abcdef1234567' }],
      steps: [{ id: 'publish', status: 'done' }],
    }))
    vi.mocked(createProjectSession).mockResolvedValue({ id: 'n1', title: 't', status: 'starting', createdAt: now, updatedAt: now, projectId: 'p1', envVersion: 1, role: 'project' })
    const onNavigate = vi.fn()
    render(<ProjectView projectId="p1" onNavigate={onNavigate} />)
    const row = await screen.findByTestId('env-row-1')
    expect(row).toHaveTextContent('Env v1')
    expect(row).toHaveTextContent('current')
    expect(row).toHaveTextContent('abcdef1')
    expect(row).toHaveTextContent('5.0 MB')
    expect(row).toHaveTextContent('just now')
    expect(screen.getByTestId('project-source')).toHaveTextContent('published from a session')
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
    expect(await screen.findByRole('list', { name: 'Pipeline' })).toBeInTheDocument()
  })

  it('cancels a running publish', async () => {
    vi.mocked(getCodeProject).mockResolvedValue(project({ status: 'publishing', steps: [{ id: 'build', status: 'running' }] }))
    vi.mocked(cancelCodeProject).mockResolvedValue(project({ status: 'failed', steps: [{ id: 'build', status: 'failed', error: 'Cancelled' }] }))
    render(<ProjectView projectId="p1" onNavigate={vi.fn()} />)
    await userEvent.click(await screen.findByRole('button', { name: /Cancel pipeline/ }))
    expect(cancelCodeProject).toHaveBeenCalledWith('p1')
    expect(await screen.findByRole('button', { name: /Retry from this step/ })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Cancel pipeline/ })).toBeNull()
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

  it('renders server-ordered rebuild steps with labels and a waiting step', async () => {
    vi.mocked(getCodeProject).mockResolvedValue(project({
      status: 'awaiting_merge', pipeline: 'import', source: 'import',
      steps: [
        { id: 'connect', status: 'done' }, { id: 'clone', status: 'done' }, { id: 'onboard', status: 'done' },
        { id: 'branch', status: 'done' }, { id: 'codify', status: 'done' }, { id: 'build', status: 'done' },
        { id: 'capture', status: 'done' }, { id: 'prove', status: 'done' }, { id: 'pr', status: 'done' },
        { id: 'merge', status: 'waiting' }, { id: 'publish', status: 'pending' },
      ],
    }))
    render(<ProjectView projectId="p1" onNavigate={vi.fn()} />)
    const pipeline = await screen.findByRole('list', { name: 'Pipeline' })
    const labels = within(pipeline).getAllByRole('listitem').map(r => r.getAttribute('aria-label'))
    expect(labels[0]).toBe('Connect repository done')
    expect(labels[1]).toBe('Clone into the onboarding session done')
    expect(labels[8]).toBe('Open onboarding PR done')
    expect(labels[9]).toBe('Merge the onboarding PR waiting')
    expect(screen.getByTestId('project-source')).toHaveTextContent('imported')
  })

  it('lists env versions newest first with a superseded row and expands the test baseline', async () => {
    vi.mocked(getCodeProject).mockResolvedValue(project({
      status: 'ready', currentEnv: 2,
      envs: [
        { version: 2, status: 'proven', sizeBytes: 2048, provenAt: now, createdAt: now, reason: 'lockfile changed', testBaseline: 'exit 0\n3 passed' },
        { version: 1, status: 'superseded', sizeBytes: 1024, provenAt: now, createdAt: now },
      ],
      steps: [{ id: 'publish', status: 'done' }],
    }))
    render(<ProjectView projectId="p1" onNavigate={vi.fn()} />)
    expect(await screen.findByText('Environment versions')).toBeInTheDocument()
    const v2 = screen.getByTestId('env-row-2')
    const v1 = screen.getByTestId('env-row-1')
    expect(v2).toHaveTextContent('current')
    expect(v2).toHaveTextContent('lockfile changed')
    expect(v1).toHaveAttribute('data-status', 'superseded')
    expect(v1).toHaveTextContent('superseded')
    expect(v1).not.toHaveTextContent('current')
    expect(screen.queryByTestId('env-baseline-2')).toBeNull()
    await userEvent.click(v2)
    expect(screen.getByTestId('env-baseline-2')).toHaveTextContent('3 passed')
  })

  it('shows the empty env state', async () => {
    vi.mocked(getCodeProject).mockResolvedValue(project())
    render(<ProjectView projectId="p1" onNavigate={vi.fn()} />)
    expect(await screen.findByText('No environment yet — it appears once the pipeline proves it.')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Rebuild/ })).toBeDisabled()
  })

  it('Rebuild calls the API and shows the new building version', async () => {
    const ready = project({
      status: 'ready', currentEnv: 1,
      envs: [{ version: 1, status: 'proven', sizeBytes: 1024, provenAt: now, createdAt: now }],
      steps: [{ id: 'publish', status: 'done' }],
    })
    vi.mocked(getCodeProject).mockResolvedValue(ready)
    vi.mocked(rebuildCodeProject).mockResolvedValue({
      ...ready, status: 'publishing', pipeline: 'rebuild',
      envs: [{ version: 2, status: 'building', sizeBytes: 0, createdAt: now, reason: 'manual rebuild' }, ...(ready.envs ?? [])],
      steps: [{ id: 'fetch', status: 'running' }],
    })
    render(<ProjectView projectId="p1" onNavigate={vi.fn()} />)
    const button = await screen.findByRole('button', { name: /Rebuild/ })
    expect(button).toBeEnabled()
    await userEvent.click(button)
    await waitFor(() => expect(rebuildCodeProject).toHaveBeenCalledWith('p1'))
    expect(await screen.findByTestId('env-row-2')).toHaveAttribute('data-status', 'building')
    expect(screen.getByRole('button', { name: /Rebuild/ })).toBeDisabled()
    expect(screen.getByRole('listitem', { name: 'Fetch latest commit running' })).toBeInTheDocument()
    // Sessions stay available on the current env during a rebuild.
    expect(screen.getByRole('button', { name: /New session/ })).toBeEnabled()
  })

  it('disables Rebuild while publishing and shows a rebuild error inline', async () => {
    vi.mocked(getCodeProject).mockResolvedValue(project({ status: 'publishing', currentEnv: 1, steps: [{ id: 'build', status: 'running' }] }))
    const { unmount } = render(<ProjectView projectId="p1" onNavigate={vi.fn()} />)
    const button = await screen.findByRole('button', { name: /Rebuild/ })
    expect(button).toBeDisabled()
    expect(button).toHaveAttribute('title', 'A pipeline is already running')
    unmount()

    vi.mocked(getCodeProject).mockResolvedValue(project({ status: 'ready', currentEnv: 1 }))
    vi.mocked(rebuildCodeProject).mockRejectedValue(new CodeApiError('a pipeline is already running', 409))
    render(<ProjectView projectId="p1" onNavigate={vi.fn()} />)
    await userEvent.click(await screen.findByRole('button', { name: /Rebuild/ }))
    expect(await screen.findByRole('alert')).toHaveTextContent('a pipeline is already running')
  })

  it('shows the merge gate with the PR link, Check now and a disabled New session', async () => {
    const waiting = project({
      status: 'awaiting_merge', pipeline: 'import', source: 'import', pr: { number: 7, url: 'https://github.com/octo/todo-app/pull/7' },
      steps: [{ id: 'merge', status: 'waiting' }],
    })
    vi.mocked(getCodeProject).mockResolvedValue(waiting)
    vi.mocked(checkCodeProject).mockResolvedValue({
      ...waiting, status: 'ready', currentEnv: 1,
      envs: [{ version: 1, status: 'proven', sizeBytes: 1024, provenAt: now, createdAt: now }],
      steps: [{ id: 'merge', status: 'done' }, { id: 'publish', status: 'done' }],
    })
    render(<ProjectView projectId="p1" onNavigate={vi.fn()} />)
    const gate = await screen.findByTestId('project-merge-gate')
    expect(gate).toHaveTextContent('Merge the onboarding PR to finish setting up this project')
    expect(within(gate).getByRole('link', { name: '#7' })).toHaveAttribute('href', 'https://github.com/octo/todo-app/pull/7')
    const newSession = screen.getByRole('button', { name: /New session/ })
    expect(newSession).toBeDisabled()
    expect(newSession).toHaveAttribute('title', 'Available after the onboarding PR is merged')
    expect(screen.getByRole('button', { name: /Rebuild/ })).toBeDisabled()

    await userEvent.click(within(gate).getByRole('button', { name: /Check now/ }))
    await waitFor(() => expect(checkCodeProject).toHaveBeenCalledWith('p1'))
    await waitFor(() => expect(screen.queryByTestId('project-merge-gate')).toBeNull())
    expect(screen.getByRole('button', { name: /New session/ })).toBeEnabled()
  })
})
