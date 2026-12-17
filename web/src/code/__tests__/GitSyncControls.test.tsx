import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

vi.mock('@/api/code', async (orig) => ({
  ...(await orig<typeof import('@/api/code')>()),
  fetchCodeGitStatus: vi.fn(),
  pushCodeSession: vi.fn(),
  pullCodeSession: vi.fn(),
  fetchGitHubStatus: vi.fn(),
  startGitHubDevice: vi.fn(),
  pollGitHubDevice: vi.fn(),
  disconnectGitHub: vi.fn(),
}))

import { fetchCodeGitStatus, fetchGitHubStatus, pushCodeSession, type CodeGitStatus } from '@/api/code'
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
})
