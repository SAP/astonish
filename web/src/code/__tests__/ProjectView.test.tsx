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
  startSetupStep: vi.fn(),
  getProjectRecipe: vi.fn(),
  getProjectSecrets: vi.fn(),
}))

import {
  cancelCodeProject, createProjectSession, deleteCodeProject, getCodeProject, getProjectRecipe, getProjectSecrets, rebuildCodeProject, retryCodeProject, startSetupStep,
} from '@/api/code'
import ProjectView from '../ProjectView'
import { takePendingTurn } from '../pendingTurn'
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
    vi.mocked(startSetupStep).mockReset()
    vi.mocked(getProjectRecipe).mockReset().mockResolvedValue({ current: null, revisions: [] })
    vi.mocked(getProjectSecrets).mockReset().mockResolvedValue({ requirements: [], missing: [] })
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

  it('disables New session until the repository exists', async () => {
    vi.mocked(getCodeProject).mockResolvedValue(project())
    render(<ProjectView projectId="p1" onNavigate={vi.fn()} />)
    expect(await screen.findByRole('button', { name: /New session/ })).toBeDisabled()
    expect(screen.getByText('Available once the repository is created')).toBeInTheDocument()
    expect(screen.getByText('origin')).toBeInTheDocument()
  })

  it('enables New session on an imported project without an environment and hides the empty pipeline', async () => {
    vi.mocked(getCodeProject).mockResolvedValue(project({
      status: 'ready', source: 'import', cloneUrl: 'https://github.com/octo/todo-app.git', originSessionId: undefined, sessions: [],
      setup: { steps: [{ id: 'understand', title: 'Understand the project', status: 'pending', advice: 'recommended', reason: 'No AGENTS.md yet' }] },
    }))
    render(<ProjectView projectId="p1" onNavigate={vi.fn()} />)
    expect(await screen.findByRole('button', { name: /New session/ })).toBeEnabled()
    expect(screen.getByTestId('project-env-badge')).toHaveTextContent('no environment yet')
    expect(screen.queryByText('Environment pipeline')).toBeNull()
    expect(screen.getByText('Get started')).toBeInTheDocument()
  })

  it('starting a setup step opens its session with the kickoff queued once', async () => {
    vi.mocked(getCodeProject).mockResolvedValue(project({
      status: 'ready', source: 'import', cloneUrl: 'https://github.com/octo/todo-app.git',
      setup: { steps: [{ id: 'environment', title: 'Set up the environment', status: 'pending', advice: 'recommended', reason: 'Found node' }] },
    }))
    vi.mocked(startSetupStep).mockResolvedValue({
      session: { id: 's9', title: 'Set up', status: 'starting', createdAt: now, updatedAt: now, projectId: 'p1', role: 'project' },
      kickoff: "Let's set up the environment for this project.",
    })
    const onNavigate = vi.fn()
    const onChanged = vi.fn()
    render(<ProjectView projectId="p1" onNavigate={onNavigate} onChanged={onChanged} />)
    const row = await screen.findByTestId('setup-step-environment')
    await userEvent.click(within(row).getByRole('button', { name: /Start/ }))
    await waitFor(() => expect(onNavigate).toHaveBeenCalledWith('/code/s/s9'))
    expect(startSetupStep).toHaveBeenCalledWith('p1', 'environment')
    expect(onChanged).toHaveBeenCalled()
    const turn = takePendingTurn('s9')
    expect(turn).toMatchObject({ text: "Let's set up the environment for this project.", autoApprove: false })
    expect(takePendingTurn('s9')).toBeUndefined()
  })

  it('shows a setup start error inline', async () => {
    vi.mocked(getCodeProject).mockResolvedValue(project({
      status: 'ready', cloneUrl: 'x',
      setup: { steps: [{ id: 'understand', title: 'Understand the project', status: 'pending', advice: 'optional', reason: 'AGENTS.md found' }] },
    }))
    vi.mocked(startSetupStep).mockRejectedValue(new CodeApiError('Connect GitHub', 428))
    render(<ProjectView projectId="p1" onNavigate={vi.fn()} />)
    await userEvent.click(within(await screen.findByTestId('setup-step-understand')).getByRole('button', { name: /Start/ }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Connect GitHub')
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
    expect(await screen.findByText('Get started')).toBeInTheDocument()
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

  it('renders server-ordered environment steps with labels', async () => {
    vi.mocked(getCodeProject).mockResolvedValue(project({
      status: 'publishing', pipeline: 'environment', source: 'import',
      steps: [
        { id: 'fetch', status: 'done' }, { id: 'codify', status: 'done' }, { id: 'build', status: 'running' },
        { id: 'capture', status: 'pending' }, { id: 'prove', status: 'pending' }, { id: 'publish', status: 'pending' },
      ],
    }))
    render(<ProjectView projectId="p1" onNavigate={vi.fn()} />)
    const pipeline = await screen.findByRole('list', { name: 'Pipeline' })
    const labels = within(pipeline).getAllByRole('listitem').map(r => r.getAttribute('aria-label'))
    expect(labels[0]).toBe('Fetch latest commit done')
    expect(labels[2]).toBe('Build template running')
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
    expect(await screen.findByText('No environment yet — start “Set up the environment” above to build one.')).toBeInTheDocument()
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

  it('shows the Resources card when the server reports sizing', async () => {
    vi.mocked(getCodeProject).mockResolvedValue(project({
      status: 'ready',
      resources: { memoryMiB: 4096, cpus: 0, defaultMemoryMiB: 2048, defaultCpus: 2, maxMemoryMiB: 15872, maxCpus: 8, liveResize: true },
    }))
    render(<ProjectView projectId="p1" onNavigate={vi.fn()} />)
    const card = await screen.findByTestId('project-resources')
    expect(within(card).getByLabelText('Memory')).toHaveValue('4096')
    expect(within(card).getByLabelText('CPUs')).toHaveValue('0')
  })

  it('shows the Environment recipe card with the current revision', async () => {
    vi.mocked(getCodeProject).mockResolvedValue(project({ status: 'ready', recipeRevision: 2 }))
    vi.mocked(getProjectRecipe).mockResolvedValue({
      current: { revision: 2, recipeYaml: 'version: 1\n', startScript: '', source: 'session', createdAt: now },
      revisions: [{ revision: 2, recipeYaml: 'version: 1\n', startScript: '', source: 'session', createdAt: now }],
    })
    render(<ProjectView projectId="p1" onNavigate={vi.fn()} />)
    const card = await screen.findByTestId('project-recipe')
    expect(await within(card).findByTestId('project-recipe-header')).toHaveTextContent('Revision 2 · from setup session')
    expect(getProjectRecipe).toHaveBeenCalledWith('p1')
  })

  it('disables New session and setup Start while a required secret is missing', async () => {
    vi.mocked(getCodeProject).mockResolvedValue(project({
      status: 'ready', currentEnv: 1, cloneUrl: 'https://github.com/octo/todo-app.git',
      setup: { steps: [{ id: 'environment', title: 'Set up the environment', status: 'pending', advice: 'recommended', reason: '' }] },
    }))
    const missing = { requirements: [{ name: 'sap-aicore', type: 'api_key' as const, required: true, status: 'missing' as const, fields: ['value'], env: [{ var: 'K', field: 'value' }] }], missing: ['sap-aicore'] }
    vi.mocked(getProjectSecrets).mockResolvedValue(missing)
    render(<ProjectView projectId="p1" onNavigate={vi.fn()} />)
    await waitFor(() => expect(screen.getByRole('button', { name: /New session/ })).toBeDisabled())
    expect(screen.getByTestId('project-create-blocked')).toHaveTextContent('Provide 1 required secret: sap-aicore')
    expect(screen.getByTestId('setup-steps-blocked')).toHaveTextContent('Provide 1 required secret: sap-aicore')
    expect(within(screen.getByTestId('setup-step-environment')).getByRole('button', { name: /Start/ })).toBeDisabled()
  })

  it('enables New session once nothing is missing and shows a 412 reason', async () => {
    vi.mocked(getCodeProject).mockResolvedValue(project({ status: 'ready', currentEnv: 1, cloneUrl: 'https://github.com/octo/todo-app.git' }))
    vi.mocked(createProjectSession).mockRejectedValue(new CodeApiError('Provide the required secrets in Project settings', 412, ['k1', 'k2']))
    render(<ProjectView projectId="p1" onNavigate={vi.fn()} />)
    const button = await screen.findByRole('button', { name: /New session/ })
    await waitFor(() => expect(button).toBeEnabled())
    await userEvent.click(button)
    expect(await screen.findByRole('alert')).toHaveTextContent('Provide 2 required secrets: k1, k2')
    expect(screen.getByRole('button', { name: /New session/ })).toBeDisabled()
  })
})
