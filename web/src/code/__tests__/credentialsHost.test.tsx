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

  it('ProjectSecrets keeps statuses and declarations but hides value inputs', async () => {
    render(<ProjectSecrets projectId="p1" api={api({ requirements: [secret], missing: ['stripe'] })} />)
    expect(await screen.findByTestId('project-secret-status-stripe')).toHaveTextContent('Missing')
    expect(screen.queryByRole('button', { name: 'Provide' })).toBeNull()
    expect(screen.getByText('Enter secret values in the browser.')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /Manage in browser/ })).toHaveAttribute('href', 'https://web.example/#/code/p/p1')
    expect(screen.getByRole('button', { name: /Add secret/ })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Edit stripe' }))
    expect(screen.getByTestId('project-secret-editor')).toBeInTheDocument()
  })

  it('ProjectSecretEditor says values are entered in the browser', () => {
    render(<ProjectSecretEditor onSave={vi.fn()} onCancel={vi.fn()} />)
    expect(screen.getByTestId('project-secret-editor-browser-only')).toHaveTextContent('Enter secret values in the browser.')
  })

  it('the web host keeps the value inputs and no notices', async () => {
    resetCodeHost()
    render(<ProjectSecrets projectId="p1" api={api({ requirements: [secret], missing: ['stripe'] })} />)
    expect(await screen.findByRole('button', { name: 'Provide' })).toBeInTheDocument()
    expect(screen.queryByTestId('browser-only-notice')).toBeNull()
  })
})
