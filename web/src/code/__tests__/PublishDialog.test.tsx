import { beforeEach, describe, expect, it, vi } from 'vitest'
import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import type { CodeProject, CodeSession } from '@/api/code'

vi.mock('@/api/code', async (orig) => ({
  ...(await orig<typeof import('@/api/code')>()),
  fetchGitHubStatus: vi.fn(),
  startGitHubDevice: vi.fn(),
  pollGitHubDevice: vi.fn(),
  disconnectGitHub: vi.fn(),
  fetchGitHubOwners: vi.fn(),
  publishCodeSession: vi.fn(),
  connectGitHubToken: vi.fn(),
  fetchGitHubConnections: vi.fn(),
}))

import { connectGitHubToken, fetchGitHubConnections, fetchGitHubOwners, fetchGitHubStatus, pollGitHubDevice, publishCodeSession, startGitHubDevice } from '@/api/code'
import PublishDialog from '../PublishDialog'
import { slugifyRepoName } from '../projectFormat'

// Radix RadioGroup measures items; jsdom has no ResizeObserver.
if (!('ResizeObserver' in globalThis)) {
  class ResizeObserverStub { observe() {} unobserve() {} disconnect() {} }
  ;(globalThis as unknown as { ResizeObserver: typeof ResizeObserverStub }).ResizeObserver = ResizeObserverStub
}

const now = new Date().toISOString()
const session: CodeSession = { id: 's1', title: 'My Todo App!', status: 'running', createdAt: now, updatedAt: now }

function renderDialog(onPublished = vi.fn()) {
  render(<PublishDialog session={session} open onOpenChange={vi.fn()} onPublished={onPublished} />)
  return onPublished
}

function connected() {
  vi.mocked(fetchGitHubStatus).mockResolvedValue({ configured: true, connected: true, login: 'octo' })
  vi.mocked(fetchGitHubOwners).mockResolvedValue([
    { login: 'acme', type: 'org' },
    { login: 'octo', type: 'user' },
  ])
}

describe('slugifyRepoName', () => {
  it('lowercases, dashes spaces and strips invalid characters', () => {
    expect(slugifyRepoName('My Todo App!')).toBe('my-todo-app')
    expect(slugifyRepoName('x'.repeat(150)).length).toBe(100)
  })
})

describe('PublishDialog', () => {
  beforeEach(() => {
    vi.useRealTimers()
    vi.mocked(fetchGitHubStatus).mockReset()
    vi.mocked(fetchGitHubOwners).mockReset()
    vi.mocked(publishCodeSession).mockReset()
    vi.mocked(startGitHubDevice).mockReset()
    vi.mocked(pollGitHubDevice).mockReset()
    vi.mocked(connectGitHubToken).mockReset()
    vi.mocked(fetchGitHubConnections).mockReset().mockResolvedValue({ defaultHost: 'https://github.com', defaultLabel: 'github.com', oauth: true, connections: [] })
  })

  it('offers only a personal access token when the device flow is not available', async () => {
    vi.mocked(fetchGitHubStatus).mockResolvedValue({ configured: false, connected: false, host: 'https://github.com', label: 'github.com' })
    renderDialog()
    expect(await screen.findByRole('form', { name: 'Connect with a personal access token' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Sign in with GitHub instead/ })).toBeNull()
    expect(screen.queryByLabelText('Repository name')).not.toBeInTheDocument()
  })

  it('connects with a personal access token instead of the device flow', async () => {
    vi.mocked(fetchGitHubStatus).mockResolvedValue({ configured: true, connected: false, host: 'https://github.com', label: 'github.com' })
    vi.mocked(connectGitHubToken).mockResolvedValue({ host: 'https://github.com', label: 'github.com', apiUrl: 'https://api.github.com', kind: 'pat', login: 'octo', default: true })
    vi.mocked(fetchGitHubOwners).mockResolvedValue([{ login: 'octo', type: 'user' }])
    renderDialog()
    await userEvent.click(await screen.findByRole('button', { name: /Use a personal access token instead/ }))
    await userEvent.type(screen.getByLabelText('Personal access token'), 'ghp_abc')
    await userEvent.click(screen.getByRole('button', { name: /Connect with token/ }))
    expect(connectGitHubToken).toHaveBeenCalledWith('ghp_abc', 'https://github.com')
    expect(await screen.findByText('Connected as @octo')).toBeInTheDocument()
    expect(await screen.findByLabelText('Repository name')).toBeInTheDocument()
    expect(startGitHubDevice).not.toHaveBeenCalled()
  })

  it('shows the server error when the token is rejected', async () => {
    vi.mocked(fetchGitHubStatus).mockResolvedValue({ configured: true, connected: false, host: 'https://github.com', label: 'github.com' })
    vi.mocked(connectGitHubToken).mockRejectedValue(new Error('github.com rejected the token — check that it is valid and not expired'))
    renderDialog()
    await userEvent.click(await screen.findByRole('button', { name: /Use a personal access token instead/ }))
    await userEvent.type(screen.getByLabelText('Personal access token'), 'bad')
    await userEvent.click(screen.getByRole('button', { name: /Connect with token/ }))
    expect(await screen.findByRole('alert')).toHaveTextContent('rejected the token')
  })

  it('adds another GitHub server with its URL and a token, then publishes there', async () => {
    vi.mocked(fetchGitHubStatus).mockImplementation(async (host?: string) => host
      ? { configured: false, connected: true, login: 'me', host, label: 'git.corp.test', default: false }
      : { configured: true, connected: false, host: 'https://github.com', label: 'github.com', default: true })
    vi.mocked(connectGitHubToken).mockResolvedValue({ host: 'https://git.corp.test', label: 'git.corp.test', apiUrl: 'https://git.corp.test/api/v3', kind: 'pat', login: 'me', default: false })
    vi.mocked(fetchGitHubConnections)
      .mockResolvedValueOnce({ defaultHost: 'https://github.com', defaultLabel: 'github.com', oauth: true, connections: [] })
      .mockResolvedValue({ defaultHost: 'https://github.com', defaultLabel: 'github.com', oauth: true, connections: [{ host: 'https://git.corp.test', label: 'git.corp.test', apiUrl: 'https://git.corp.test/api/v3', kind: 'pat', login: 'me', default: false }] })
    vi.mocked(fetchGitHubOwners).mockResolvedValue([{ login: 'me', type: 'user' }])
    vi.mocked(publishCodeSession).mockResolvedValue({ id: 'p1' } as CodeProject)
    const onPublished = renderDialog()
    await userEvent.selectOptions(await screen.findByLabelText('GitHub server'), 'Add GitHub server…')
    await userEvent.type(screen.getByLabelText('GitHub server URL'), 'https://git.corp.test')
    await userEvent.type(screen.getByLabelText('Personal access token'), 'tok')
    await userEvent.click(screen.getByRole('button', { name: /Connect with token/ }))
    expect(connectGitHubToken).toHaveBeenCalledWith('tok', 'https://git.corp.test')
    await waitFor(() => expect(screen.getByLabelText('GitHub server')).toHaveValue('https://git.corp.test'))
    expect(await screen.findByText('Connected as @me')).toBeInTheDocument()
    expect(fetchGitHubOwners).toHaveBeenCalledWith('https://git.corp.test')
    await userEvent.click(await screen.findByRole('button', { name: 'Publish' }))
    await waitFor(() => expect(publishCodeSession).toHaveBeenCalledWith('s1', expect.objectContaining({ host: 'https://git.corp.test', owner: 'me' })))
    expect(onPublished).toHaveBeenCalled()
  })

  it('runs the device flow: shows the code, then connects after polling', async () => {
    vi.mocked(fetchGitHubStatus).mockResolvedValue({ configured: true, connected: false })
    vi.mocked(startGitHubDevice).mockResolvedValue({ userCode: 'ABCD-1234', verificationUri: 'https://github.com/login/device', expiresIn: 900, interval: 1 })
    vi.mocked(pollGitHubDevice)
      .mockResolvedValueOnce({ status: 'pending' })
      .mockResolvedValueOnce({ status: 'connected', login: 'octo' })
    vi.mocked(fetchGitHubOwners).mockResolvedValue([{ login: 'octo', type: 'user' }])
    renderDialog()

    await userEvent.click(await screen.findByRole('button', { name: /Connect GitHub/ }))
    expect(await screen.findByTestId('github-user-code')).toHaveTextContent('ABCD-1234')
    expect(screen.getByRole('link', { name: /Open github\.com\/login\/device/ })).toHaveAttribute('href', 'https://github.com/login/device')
    expect(screen.getByText('Waiting for approval…')).toBeInTheDocument()

    expect(await screen.findByText('Connected as @octo', {}, { timeout: 4000 })).toBeInTheDocument()
    expect(pollGitHubDevice).toHaveBeenCalledTimes(2)
    expect(screen.getByLabelText('Repository name')).toHaveValue('my-todo-app')
  })

  it('offers Try again when the code expires', async () => {
    vi.mocked(fetchGitHubStatus).mockResolvedValue({ configured: true, connected: false })
    vi.mocked(startGitHubDevice).mockResolvedValue({ userCode: 'WXYZ-0000', verificationUri: 'https://github.com/login/device', expiresIn: 900, interval: 1 })
    vi.mocked(pollGitHubDevice).mockResolvedValue({ status: 'expired' })
    renderDialog()
    await userEvent.click(await screen.findByRole('button', { name: /Connect GitHub/ }))
    expect(await screen.findByRole('alert', {}, { timeout: 3000 })).toHaveTextContent(/expired/)
    expect(screen.getByRole('button', { name: /Try again/ })).toBeInTheDocument()
  })

  it("shows GitHub's error and Try again when sign-in cannot complete", async () => {
    vi.mocked(fetchGitHubStatus).mockResolvedValue({ configured: true, connected: false })
    vi.mocked(startGitHubDevice).mockResolvedValue({ userCode: 'WXYZ-0001', verificationUri: 'https://github.com/login/device', expiresIn: 900, interval: 1 })
    vi.mocked(pollGitHubDevice).mockResolvedValue({ status: 'failed', error: 'device_flow_disabled: Device Flow must be explicitly enabled' })
    renderDialog()
    await userEvent.click(await screen.findByRole('button', { name: /Connect GitHub/ }))
    expect(await screen.findByRole('alert', {}, { timeout: 3000 })).toHaveTextContent(/device_flow_disabled/)
    expect(screen.getByRole('button', { name: /Try again/ })).toBeInTheDocument()
    expect(pollGitHubDevice).toHaveBeenCalledTimes(1)
  })

  it('validates the repository name inline', async () => {
    connected()
    renderDialog()
    const input = await screen.findByLabelText('Repository name')
    await userEvent.clear(input)
    await userEvent.type(input, 'bad name/')
    expect(screen.getByText(/letters, numbers/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Publish' })).toBeDisabled()
  })

  it('publishes with owner, type and visibility and fires onPublished', async () => {
    connected()
    const project = { id: 'p1' } as CodeProject
    vi.mocked(publishCodeSession).mockResolvedValue(project)
    const onPublished = renderDialog()
    const owner = await screen.findByLabelText('Owner')
    // The user comes first, then orgs.
    await waitFor(() => expect(Array.from((owner as HTMLSelectElement).options).map(o => o.value)).toEqual(['octo', 'acme']))
    await userEvent.selectOptions(owner, 'acme')
    await userEvent.click(screen.getByRole('radio', { name: 'Public' }))
    await userEvent.click(screen.getByRole('button', { name: 'Publish' }))
    await waitFor(() => expect(onPublished).toHaveBeenCalledWith(project))
    expect(publishCodeSession).toHaveBeenCalledWith('s1', { owner: 'acme', ownerType: 'org', name: 'my-todo-app', private: false })
  })

  it('shows a server error inline', async () => {
    connected()
    vi.mocked(publishCodeSession).mockRejectedValue(new Error('name already exists on this account'))
    const onPublished = renderDialog()
    await screen.findByLabelText('Repository name')
    await waitFor(() => expect(screen.getByRole('button', { name: 'Publish' })).toBeEnabled())
    await act(async () => { await userEvent.click(screen.getByRole('button', { name: 'Publish' })) })
    expect(await screen.findByRole('alert')).toHaveTextContent('name already exists on this account')
    expect(onPublished).not.toHaveBeenCalled()
  })
})
