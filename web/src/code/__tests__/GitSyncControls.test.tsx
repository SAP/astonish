import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

vi.mock('@/api/code', async (orig) => ({
  ...(await orig<typeof import('@/api/code')>()),
  fetchCodeGitStatus: vi.fn(),
  pushCodeSession: vi.fn(),
  pullCodeSession: vi.fn(),
  fetchCodeSessionPR: vi.fn(),
  createCodeSessionPR: vi.fn(),
  fetchCodeGitLog: vi.fn(),
  fetchGitHubStatus: vi.fn(),
  startGitHubSignIn: vi.fn(),
  completeGitHubSignIn: vi.fn(),
  disconnectGitHub: vi.fn(),
}))

import { createCodeSessionPR, fetchCodeGitLog, fetchCodeGitStatus, fetchCodeSessionPR, fetchGitHubStatus, pushCodeSession, type CodeGitStatus } from '@/api/code'
import GitSyncControls from '../GitSyncControls'

const base: CodeGitStatus = { linked: true, branch: 'main', ahead: 2, behind: 0, dirty: 0, tracking: true, repoUrl: 'https://github.com/o/r' }

describe('GitSyncControls', () => {
  beforeEach(() => { vi.resetAllMocks() })

  it('renders nothing for unpublished sessions', async () => {
    vi.mocked(fetchCodeGitStatus).mockResolvedValue({ linked: false, ahead: 0, behind: 0, dirty: 0, tracking: false })
    const { container } = render(<GitSyncControls sessionId="s1" refreshSignal={0} />)
    await waitFor(() => expect(fetchCodeGitStatus).toHaveBeenCalled())
    expect(container.querySelector('[data-testid=git-sync]')).toBeNull()
  })

  it('shows ahead/behind and pushes through the server', async () => {
    vi.mocked(fetchCodeGitStatus).mockResolvedValue(base)
    vi.mocked(pushCodeSession).mockResolvedValue({ ...base, ahead: 0 })
    render(<GitSyncControls sessionId="s1" refreshSignal={0} />)
    expect(await screen.findByLabelText('2 ahead')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /push/i }))
    expect(pushCodeSession).toHaveBeenCalledWith('s1')
    expect(await screen.findByLabelText('0 ahead')).toBeInTheDocument()
  })

  it('opens the GitHub connect card when the sign-in is missing', async () => {
    vi.mocked(fetchCodeGitStatus).mockResolvedValue(base)
    vi.mocked(pushCodeSession).mockRejectedValue(new Error('Connect GitHub first'))
    vi.mocked(fetchGitHubStatus).mockResolvedValue({ configured: true, connected: false })
    render(<GitSyncControls sessionId="s1" refreshSignal={0} />)
    await userEvent.click(await screen.findByRole('button', { name: /push/i }))
    expect(await screen.findByRole('dialog')).toHaveTextContent('Connect GitHub')
  })

  it('offers Connect GitHub up front and pushes pending commits once connected', async () => {
    vi.mocked(fetchCodeGitStatus).mockResolvedValue({ ...base, ahead: 1, githubConnected: false })
    vi.mocked(fetchGitHubStatus).mockResolvedValue({ configured: true, connected: true, login: 'octo' })
    vi.mocked(pushCodeSession).mockResolvedValue({ ...base, ahead: 0, githubConnected: true })
    render(<GitSyncControls sessionId="s1" refreshSignal={0} />)
    expect(screen.queryByRole('button', { name: /^push$/i })).toBeNull()
    await userEvent.click(await screen.findByRole('button', { name: /connect github to push/i }))
    await waitFor(() => expect(pushCodeSession).toHaveBeenCalledWith('s1'))
    expect(await screen.findByLabelText('0 ahead')).toBeInTheDocument()
  })

  it('shows sync conflicts inline', async () => {
    vi.mocked(fetchCodeGitStatus).mockResolvedValue(base)
    vi.mocked(pushCodeSession).mockRejectedValue(Object.assign(new Error('GitHub has commits this session does not have; pull first, then push'), { status: { ...base, behind: 1 } }))
    render(<GitSyncControls sessionId="s1" refreshSignal={0} />)
    await userEvent.click(await screen.findByRole('button', { name: /push/i }))
    expect(await screen.findByRole('alert')).toHaveTextContent('pull first')
    expect(screen.getByLabelText('1 behind')).toBeInTheDocument()
  })

  it('offers Create PR only off the default branch and shows the PR link after', async () => {
    const feature: CodeGitStatus = { ...base, branch: 'feature/x', defaultBranch: 'main', githubConnected: true, dirty: 1 }
    vi.mocked(fetchCodeGitStatus).mockResolvedValue(feature)
    vi.mocked(fetchCodeSessionPR).mockResolvedValue(null)
    vi.mocked(fetchCodeGitLog).mockResolvedValue([{ sha: 'a', short: 'a', subject: 'Add x', author: 'me', date: '' }])
    vi.mocked(createCodeSessionPR).mockResolvedValue({ number: 7, url: 'https://gh/o/r/pull/7', state: 'open', head: 'feature/x', base: 'main', created: true })
    render(<GitSyncControls sessionId="s1" refreshSignal={0} />)
    await userEvent.click(await screen.findByRole('button', { name: /create pr/i }))
    const dialog = await screen.findByRole('dialog')
    expect(dialog).toHaveTextContent('feature/x')
    await waitFor(() => expect(screen.getByLabelText('Title')).toHaveValue('Add x'))
    expect(screen.getByLabelText('Base branch')).toHaveValue('main')
    await userEvent.type(screen.getByLabelText('Description'), 'Why')
    await userEvent.click(screen.getByRole('button', { name: /^create pull request$/i }))
    expect(createCodeSessionPR).toHaveBeenCalledWith('s1', { title: 'Add x', body: 'Why', base: 'main', draft: false })
    const link = await screen.findByTestId('session-pr-link')
    expect(link).toHaveTextContent('#7')
    expect(link).toHaveAttribute('href', 'https://gh/o/r/pull/7')
  })

  it('shows the existing PR and no Create PR on the default branch', async () => {
    vi.mocked(fetchCodeGitStatus).mockResolvedValue({ ...base, branch: 'main', defaultBranch: 'main', githubConnected: true })
    render(<GitSyncControls sessionId="s1" refreshSignal={0} />)
    expect(await screen.findByLabelText('2 ahead')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /create pr/i })).toBeNull()
    expect(fetchCodeSessionPR).not.toHaveBeenCalled()

    vi.mocked(fetchCodeGitStatus).mockResolvedValue({ ...base, branch: 'fix', defaultBranch: 'main', githubConnected: true })
    vi.mocked(fetchCodeSessionPR).mockResolvedValue({ number: 3, url: 'https://gh/o/r/pull/3', state: 'open', head: 'fix', base: 'main', created: false })
    render(<GitSyncControls sessionId="s2" refreshSignal={0} />)
    expect(await screen.findByTestId('session-pr-link')).toHaveTextContent('#3')
  })

  it('shows GitHub refusals in the dialog', async () => {
    vi.mocked(fetchCodeGitStatus).mockResolvedValue({ ...base, branch: 'feat', defaultBranch: 'main', githubConnected: true })
    vi.mocked(fetchCodeSessionPR).mockResolvedValue(null)
    vi.mocked(fetchCodeGitLog).mockResolvedValue([])
    vi.mocked(createCodeSessionPR).mockRejectedValue(new Error('GitHub refused to open the pull request: org policy'))
    render(<GitSyncControls sessionId="s1" refreshSignal={0} />)
    await userEvent.click(await screen.findByRole('button', { name: /create pr/i }))
    await userEvent.click(await screen.findByRole('button', { name: /^create pull request$/i }))
    expect(await screen.findByRole('alert')).toHaveTextContent('org policy')
  })
})
