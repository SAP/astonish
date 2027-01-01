import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

const fetchGitHubStatus = vi.fn()
vi.mock('@/api/code', async (orig) => ({
  ...(await orig<typeof import('@/api/code')>()),
  fetchGitHubStatus: (...a: unknown[]) => fetchGitHubStatus(...a),
}))

import type { CodeProjectSecrets, CodeSecretView } from '@/api/code'
import GitHubConnect from '../GitHubConnect'
import ProjectSecretEditor from '../ProjectSecretEditor'
import ProjectSecrets from '../ProjectSecrets'
import { resetCodeHost, setCodeHost } from '../codeHost'

const secret: CodeSecretView = {
  name: 'stripe', type: 'api_key', required: true, status: 'missing', fields: ['value'],
  env: [{ var: 'STRIPE_API_KEY', field: 'value' }], files: [],
}

function api(secrets: CodeProjectSecrets) {
  return { get: vi.fn().mockResolvedValue(secrets), save: vi.fn(), provide: vi.fn() }
}

describe('credential screens with a restricted host', () => {
  beforeEach(() => {
    fetchGitHubStatus.mockReset()
    setCodeHost({ credentials: false, browserUrl: r => `https://web.example/#${r}` })
  })
  afterEach(() => resetCodeHost())

  it('GitHubConnect shows the status but no disconnect when connected', async () => {
    fetchGitHubStatus.mockResolvedValue({ configured: true, connected: true, login: 'octo', host: 'https://github.com', label: 'GitHub' })
    render(<GitHubConnect onConnected={vi.fn()} />)
    expect(await screen.findByText('Connected as @octo')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Disconnect' })).toBeNull()
  })

  it('GitHubConnect replaces sign-in and token controls with Manage in browser', async () => {
    fetchGitHubStatus.mockResolvedValue({ configured: true, connected: false, host: 'https://github.com', label: 'GitHub' })
    render(<GitHubConnect onConnected={vi.fn()} />)
    expect(await screen.findByText(/Manage GitHub connections in the browser/)).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /Manage in browser/ })).toHaveAttribute('href', 'https://web.example/#/code/import')
    expect(screen.queryByRole('button', { name: /Sign in with GitHub/ })).toBeNull()
    expect(screen.queryByLabelText('Personal access token')).toBeNull()
  })

  it('ProjectSecrets shows statuses read-only: no values, no declaration edits', async () => {
    const a = api({ requirements: [secret], missing: ['stripe'] })
    render(<ProjectSecrets projectId="p1" api={a} />)
    expect(await screen.findByTestId('project-secret-status-stripe')).toHaveTextContent('Missing')
    expect(screen.queryByRole('button', { name: 'Provide' })).toBeNull()
    expect(screen.queryByRole('button', { name: /Add secret/ })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Edit stripe' })).toBeNull()
    expect(screen.queryByRole('button', { name: 'Remove stripe' })).toBeNull()
    expect(screen.queryByTestId('project-secret-editor')).toBeNull()
    expect(screen.getByText('Add, edit and enter secrets in the browser.')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /Manage in browser/ })).toHaveAttribute('href', 'https://web.example/#/code/p/p1')
    expect(a.save).not.toHaveBeenCalled()
    expect(a.provide).not.toHaveBeenCalled()
  })

  it('ProjectSecrets with no declarations still points to the browser', async () => {
    render(<ProjectSecrets projectId="p1" api={api({ requirements: [], missing: [] })} />)
    expect(await screen.findByTestId('project-secrets-empty')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Add secret/ })).toBeNull()
    expect(screen.getByRole('link', { name: /Manage in browser/ })).toHaveAttribute('href', 'https://web.example/#/code/p/p1')
  })

  it('ProjectSecretEditor renders no form, only the browser notice', () => {
    render(<ProjectSecretEditor route="/code/p/p1" onSave={vi.fn()} onCancel={vi.fn()} />)
    expect(screen.queryByTestId('project-secret-editor')).toBeNull()
    expect(screen.queryByRole('button', { name: 'Save declaration' })).toBeNull()
    expect(screen.getByRole('link', { name: /Manage in browser/ })).toHaveAttribute('href', 'https://web.example/#/code/p/p1')
  })

  it('the web host keeps the value inputs, declaration edits and no notices', async () => {
    resetCodeHost()
    render(<ProjectSecrets projectId="p1" api={api({ requirements: [secret], missing: ['stripe'] })} />)
    expect(await screen.findByRole('button', { name: 'Provide' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Add secret/ })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Remove stripe' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Edit stripe' }))
    expect(screen.getByTestId('project-secret-editor')).toBeInTheDocument()
    expect(screen.queryByTestId('browser-only-notice')).toBeNull()
  })
})
