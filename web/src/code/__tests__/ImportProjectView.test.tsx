import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

vi.mock('@/api/code', async (orig) => ({
  ...(await orig<typeof import('@/api/code')>()),
  fetchGitHubStatus: vi.fn(),
  fetchGitHubOwners: vi.fn(),
  listGitHubRepos: vi.fn(),
  importCodeProject: vi.fn(),
}))

import { CodeApiError, fetchGitHubOwners, fetchGitHubStatus, importCodeProject, listGitHubRepos, type CodeProject } from '@/api/code'
import ImportProjectView from '../ImportProjectView'

const now = new Date().toISOString()

function project(partial: Partial<CodeProject> = {}): CodeProject {
  return {
    id: 'p9', slug: 'api', name: 'api', repoOwner: 'octo', repoName: 'api', repoUrl: '', defaultBranch: 'main', private: true,
    currentEnv: 0, status: 'ready', steps: [], sessions: [], source: 'import', createdAt: now, updatedAt: now, ...partial,
  }
}

const repos = [
  { fullName: 'octo/api', name: 'api', owner: 'octo', private: true, defaultBranch: 'main', htmlUrl: 'https://github.com/octo/api' },
  { fullName: 'octo/web', name: 'web', owner: 'octo', private: false, defaultBranch: 'develop', htmlUrl: 'https://github.com/octo/web' },
]

describe('ImportProjectView', () => {
  beforeEach(() => {
    vi.mocked(fetchGitHubStatus).mockReset()
    vi.mocked(fetchGitHubOwners).mockReset().mockResolvedValue([{ login: 'octo', type: 'user' }])
    vi.mocked(listGitHubRepos).mockReset().mockResolvedValue(repos)
    vi.mocked(importCodeProject).mockReset()
  })

  it('shows the connect card when GitHub is not connected', async () => {
    vi.mocked(fetchGitHubStatus).mockResolvedValue({ configured: true, connected: false })
    render(<ImportProjectView onNavigate={vi.fn()} />)
    expect(await screen.findByRole('button', { name: /Connect GitHub/ })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /^Import$/ })).toBeNull()
    expect(listGitHubRepos).not.toHaveBeenCalled()
  })

  it('lists repositories with private badge and default branch, and filters them', async () => {
    vi.mocked(fetchGitHubStatus).mockResolvedValue({ configured: true, connected: true, login: 'octo' })
    render(<ImportProjectView onNavigate={vi.fn()} />)
    const list = await screen.findByRole('listbox', { name: 'Repositories' })
    expect(list).toHaveTextContent('octo/api')
    expect(list).toHaveTextContent('private')
    expect(list).toHaveTextContent('develop')
    expect(listGitHubRepos).toHaveBeenCalledWith('octo')
    await userEvent.type(screen.getByRole('textbox', { name: 'Filter repositories' }), 'web')
    expect(screen.getByRole('listbox', { name: 'Repositories' })).not.toHaveTextContent('octo/api')
  })

  it('selecting a repo fills the branch, submits and navigates to the project', async () => {
    vi.mocked(fetchGitHubStatus).mockResolvedValue({ configured: true, connected: true, login: 'octo' })
    vi.mocked(importCodeProject).mockResolvedValue(project())
    const onNavigate = vi.fn()
    const onChanged = vi.fn()
    render(<ImportProjectView onNavigate={onNavigate} onChanged={onChanged} />)
    await userEvent.click(await screen.findByRole('button', { name: /octo\/web/ }))
    expect(screen.getByLabelText('owner/name')).toHaveValue('octo/web')
    expect(screen.getByLabelText('Branch')).toHaveValue('develop')
    await userEvent.click(screen.getByRole('button', { name: /^Import$/ }))
    await waitFor(() => expect(importCodeProject).toHaveBeenCalledWith({ owner: 'octo', name: 'web', branch: 'develop' }))
    expect(onNavigate).toHaveBeenCalledWith('/code/p/p9')
    expect(onChanged).toHaveBeenCalled()
  })

  it('falls back to typing owner/name when the list is empty and shows a 409 inline', async () => {
    vi.mocked(fetchGitHubStatus).mockResolvedValue({ configured: true, connected: true, login: 'octo' })
    vi.mocked(listGitHubRepos).mockResolvedValue([])
    vi.mocked(importCodeProject).mockRejectedValue(new CodeApiError('A project for octo/api already exists', 409))
    const onNavigate = vi.fn()
    render(<ImportProjectView onNavigate={onNavigate} />)
    expect(await screen.findByText('No repositories found — type owner/name below.')).toBeInTheDocument()
    const submit = screen.getByRole('button', { name: /^Import$/ })
    expect(submit).toBeDisabled()
    await userEvent.type(screen.getByLabelText('owner/name'), 'octo/api')
    await userEvent.click(submit)
    expect(await screen.findByRole('alert')).toHaveTextContent('A project for octo/api already exists')
    expect(importCodeProject).toHaveBeenCalledWith({ owner: 'octo', name: 'api' })
    expect(onNavigate).not.toHaveBeenCalled()
  })

  it('explains the connect-only import', async () => {
    vi.mocked(fetchGitHubStatus).mockResolvedValue({ configured: true, connected: true, login: 'octo' })
    render(<ImportProjectView onNavigate={vi.fn()} />)
    expect(await screen.findByText(/maps its projects — no build, ready in seconds/)).toBeInTheDocument()
    expect(screen.getByText('Open a session to edit, commit and push right away.')).toBeInTheDocument()
    expect(screen.getByText(/Optional setup steps/)).toBeInTheDocument()
    expect(screen.queryByText(/onboarding pull request/)).toBeNull()
  })

  it('shows the fallback when listing repositories fails', async () => {
    vi.mocked(fetchGitHubStatus).mockResolvedValue({ configured: true, connected: true, login: 'octo' })
    vi.mocked(listGitHubRepos).mockRejectedValue(new CodeApiError('github not connected', 428))
    render(<ImportProjectView onNavigate={vi.fn()} />)
    expect(await screen.findByText(/No repositories found — type owner\/name below\./)).toBeInTheDocument()
    expect(screen.getByText('Connect GitHub to import a repository.')).toBeInTheDocument()
  })
})
