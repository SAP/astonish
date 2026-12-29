import { beforeEach, describe, expect, it, vi } from 'vitest'
import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import type { CodeProject, CodeSession } from '@/api/code'

vi.mock('@/api/code', async (orig) => ({
  ...(await orig<typeof import('@/api/code')>()),
  fetchGitHubStatus: vi.fn(),
  startGitHubSignIn: vi.fn(),
  completeGitHubSignIn: vi.fn(),
  disconnectGitHub: vi.fn(),
  fetchGitHubOwners: vi.fn(),
  publishCodeSession: vi.fn(),
  connectGitHubToken: vi.fn(),
  fetchGitHubConnections: vi.fn(),
}))

import { completeGitHubSignIn, connectGitHubToken, fetchGitHubConnections, fetchGitHubOwners, fetchGitHubStatus, publishCodeSession, startGitHubSignIn } from '@/api/code'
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
    vi.mocked(startGitHubSignIn).mockReset()
    vi.mocked(completeGitHubSignIn).mockReset()
    vi.restoreAllMocks()
    vi.mocked(connectGitHubToken).mockReset()
    vi.mocked(fetchGitHubConnections).mockReset().mockResolvedValue({ defaultHost: 'https://github.com', defaultLabel: 'github.com', oauth: true, connections: [] })
  })

  it('offers only a personal access token when GitHub sign-in is not available', async () => {
    vi.mocked(fetchGitHubStatus).mockResolvedValue({ configured: false, connected: false, host: 'https://github.com', label: 'github.com' })
    renderDialog()
    expect(await screen.findByRole('form', { name: 'Connect with a personal access token' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Sign in with GitHub/ })).toBeNull()
    expect(screen.queryByLabelText('Repository name')).not.toBeInTheDocument()
  })

  it('says why a configured sign-in cannot be used and offers the token form', async () => {
    vi.mocked(fetchGitHubStatus).mockResolvedValue({ configured: false, connected: false, host: 'https://github.com', label: 'github.com', signInUnavailable: "GitHub sign-in needs this server's public address" })
    renderDialog()
    expect(await screen.findByRole('form', { name: 'Connect with a personal access token' })).toBeInTheDocument()
    expect(screen.getByTestId('github-signin-unavailable')).toHaveTextContent("needs this server's public address")
    expect(screen.queryByRole('button', { name: /Sign in with GitHub/ })).toBeNull()
  })

  it('connects with a personal access token instead of GitHub sign-in', async () => {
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
    expect(startGitHubSignIn).not.toHaveBeenCalled()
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

  function fakePopup() {
    const popup = { closed: false, close: vi.fn(), location: { href: '' } }
    popup.close.mockImplementation(() => { popup.closed = true })
    vi.spyOn(window, 'open').mockReturnValue(popup as unknown as Window)
    return popup
  }

  function relay(popup: object, data: Record<string, string>) {
    act(() => {
      window.dispatchEvent(new MessageEvent('message', {
        origin: window.location.origin,
        source: popup as unknown as Window,
        data: { type: 'astonish-plugin-oauth', error: '', error_description: '', ...data },
      }))
    })
  }

  it('signs in with GitHub in a popup and connects', async () => {
    vi.mocked(fetchGitHubStatus).mockResolvedValue({ configured: true, connected: false, signInPlugin: 'GitHub' })
    vi.mocked(startGitHubSignIn).mockResolvedValue({ authorizeUrl: 'https://github.com/login/oauth/authorize?x', state: 's1' })
    vi.mocked(completeGitHubSignIn).mockResolvedValue({ status: 'connected', login: 'tester' })
    vi.mocked(fetchGitHubOwners).mockResolvedValue([{ login: 'tester', type: 'user' }])
    const popup = fakePopup()
    renderDialog()

    expect(await screen.findByText(/Uses the sign-in your administrator set up for the GitHub plugin/)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /Sign in with GitHub/ }))
    expect(await screen.findByText('Finish signing in in the GitHub window…')).toBeInTheDocument()
    await waitFor(() => expect(popup.location.href).toBe('https://github.com/login/oauth/authorize?x'))
    relay(popup, { state: 's1', code: 'c1' })

    expect(await screen.findByText('Connected as @tester')).toBeInTheDocument()
    expect(completeGitHubSignIn).toHaveBeenCalledWith('s1', 'c1')
    expect(popup.close).toHaveBeenCalled()
    expect(await screen.findByLabelText('Repository name')).toHaveValue('my-todo-app')
  })

  it('asks to allow pop-ups when the sign-in window is blocked', async () => {
    vi.mocked(fetchGitHubStatus).mockResolvedValue({ configured: true, connected: false })
    vi.spyOn(window, 'open').mockReturnValue(null)
    renderDialog()
    await userEvent.click(await screen.findByRole('button', { name: /Sign in with GitHub/ }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Allow pop-ups to sign in with GitHub.')
    expect(startGitHubSignIn).not.toHaveBeenCalled()
    expect(screen.getByRole('button', { name: /Try again/ })).toBeInTheDocument()
  })

  it('returns to the Sign in button without an error when the popup is closed', async () => {
    vi.mocked(fetchGitHubStatus).mockResolvedValue({ configured: true, connected: false })
    vi.mocked(startGitHubSignIn).mockResolvedValue({ authorizeUrl: 'https://github.com/login/oauth/authorize?x', state: 's2' })
    const popup = fakePopup()
    renderDialog()
    await userEvent.click(await screen.findByRole('button', { name: /Sign in with GitHub/ }))
    await waitFor(() => expect(popup.location.href).toBe('https://github.com/login/oauth/authorize?x'))
    popup.closed = true
    expect(await screen.findByRole('button', { name: /Sign in with GitHub/ }, { timeout: 3000 })).toBeInTheDocument()
    expect(screen.queryByRole('alert')).toBeNull()
    expect(completeGitHubSignIn).not.toHaveBeenCalled()
  })

  it("shows the provider's error when sign-in is not completed", async () => {
    vi.mocked(fetchGitHubStatus).mockResolvedValue({ configured: true, connected: false })
    vi.mocked(startGitHubSignIn).mockResolvedValue({ authorizeUrl: 'https://github.com/login/oauth/authorize?x', state: 's3' })
    vi.mocked(completeGitHubSignIn).mockRejectedValue(new Error('sign-in was not completed'))
    const popup = fakePopup()
    renderDialog()
    await userEvent.click(await screen.findByRole('button', { name: /Sign in with GitHub/ }))
    await waitFor(() => expect(popup.location.href).toBe('https://github.com/login/oauth/authorize?x'))
    relay(popup, { state: 's3', code: '', error: 'access_denied', error_description: 'The user denied' })
    expect(await screen.findByRole('alert')).toHaveTextContent('The user denied')
    expect(completeGitHubSignIn).toHaveBeenCalledWith('s3', '', 'access_denied', 'The user denied')
    expect(screen.getByRole('button', { name: /Try again/ })).toBeInTheDocument()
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
