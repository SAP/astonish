import { describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { CodeApiError, type CodeProjectSecrets, type CodeSecretView } from '@/api/code'
import ProjectSecrets from '../ProjectSecrets'

function view(partial: Partial<CodeSecretView> = {}): CodeSecretView {
  return {
    name: 'sap-aicore', type: 'oauth_client_credentials', required: true, status: 'missing',
    fields: ['client_id', 'client_secret', 'token_url', 'scope', 'auth_url'],
    env: [{ var: 'AICORE_CLIENT_ID', field: 'client_id' }, { var: 'AICORE_CLIENT_SECRET', field: 'client_secret' }],
    files: [{ path: '~/.config/aicore/key.json', field: 'client_secret' }],
    description: 'SAP AI Core service key',
    ...partial,
  }
}

function api(secrets: CodeProjectSecrets) {
  return { get: vi.fn().mockResolvedValue(secrets), save: vi.fn(), provide: vi.fn() }
}

describe('ProjectSecrets', () => {
  it('shows loading, then an error with Retry', async () => {
    const a = api({ requirements: [], missing: [] })
    a.get.mockRejectedValueOnce(new Error('boom'))
    render(<ProjectSecrets projectId="p1" api={a} />)
    expect(screen.getByTestId('project-secrets-loading')).toBeInTheDocument()
    expect(await screen.findByRole('alert')).toHaveTextContent("Couldn't load the secrets: boom")
    await userEvent.click(screen.getByRole('button', { name: /Retry/ }))
    expect(await screen.findByTestId('project-secrets-empty')).toHaveTextContent('This project needs no secrets.')
  })

  it('lists rows with targets, required badge and each status', async () => {
    const onChange = vi.fn()
    const a = api({
      requirements: [
        view(),
        view({ name: 'stripe', type: 'api_key', status: 'personal', required: false, fields: ['value'], env: [{ var: 'STRIPE_API_KEY', field: 'value' }], files: [], description: '' }),
        view({ name: 'db', type: 'password', status: 'team', fields: ['username', 'password'], env: [{ var: 'DB_PASSWORD', field: 'password' }], files: [] }),
      ],
      missing: ['sap-aicore'],
    })
    render(<ProjectSecrets projectId="p1" api={a} onChange={onChange} />)
    const row = await screen.findByTestId('project-secret-sap-aicore')
    expect(row).toHaveTextContent('OAuth client credentials')
    expect(row).toHaveTextContent('env AICORE_CLIENT_ID ← client_id')
    expect(row).toHaveTextContent('file ~/.config/aicore/key.json')
    expect(row).toHaveTextContent('Required')
    expect(screen.getByTestId('project-secret-status-sap-aicore')).toHaveTextContent('Missing')
    expect(screen.getByTestId('project-secret-status-stripe')).toHaveTextContent('Your credential')
    expect(screen.getByTestId('project-secret-stripe')).toHaveTextContent('Optional')
    expect(screen.getByTestId('project-secret-status-db')).toHaveTextContent('Team credential')
    expect(within(screen.getByTestId('project-secret-db')).getByRole('button', { name: 'Use my own' })).toBeInTheDocument()
    expect(onChange).toHaveBeenCalledWith(expect.objectContaining({ missing: ['sap-aicore'] }))
  })

  it('Provide sends only the needed fields and reports a personal save', async () => {
    const onChange = vi.fn()
    const a = api({ requirements: [view()], missing: ['sap-aicore'] })
    a.provide.mockResolvedValue({ requirements: [view({ status: 'personal' })], missing: [] })
    render(<ProjectSecrets projectId="p1" api={a} onChange={onChange} />)
    await userEvent.click(await screen.findByRole('button', { name: 'Provide' }))
    const form = screen.getByTestId('project-secret-provide-sap-aicore')
    const inputs = within(form).getAllByRole('textbox').concat(Array.from(form.querySelectorAll('input[type=password]')) as HTMLElement[])
    expect(inputs).toHaveLength(2) // client_id + client_secret only
    expect(within(form).getByLabelText('client_secret')).toHaveValue('')
    expect(within(form).getByLabelText('client_secret')).toHaveAttribute('autocomplete', 'new-password')
    await userEvent.type(within(form).getByLabelText('client_id'), 'cid')
    await userEvent.type(within(form).getByLabelText('client_secret'), 'shh')
    await userEvent.click(within(form).getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(a.provide).toHaveBeenCalledWith('p1', 'sap-aicore', { client_id: 'cid', client_secret: 'shh' }))
    expect(await screen.findByTestId('project-secrets-message')).toHaveTextContent('Saved as your personal credential')
    expect(screen.getByTestId('project-secret-status-sap-aicore')).toHaveTextContent('Your credential')
    expect(onChange).toHaveBeenLastCalledWith({ requirements: [expect.objectContaining({ status: 'personal' })], missing: [] })
  })

  it('shows a provide error inline and uses a textarea for file content', async () => {
    const a = api({ requirements: [view({ name: 'gcp', type: 'raw_content', fields: ['content'], env: [], files: [{ path: '~/gcp.json', field: 'content' }] })], missing: ['gcp'] })
    a.provide.mockRejectedValue(new CodeApiError('No personal credential store is available', 409))
    render(<ProjectSecrets projectId="p1" api={a} />)
    await userEvent.click(await screen.findByRole('button', { name: 'Provide' }))
    const area = screen.getByLabelText('content')
    expect(area.tagName).toBe('TEXTAREA')
    expect(area).toHaveAttribute('data-masked', 'true')
    expect(area).toHaveAttribute('spellcheck', 'false')
    await userEvent.click(screen.getByRole('button', { name: 'Show' }))
    expect(area).toHaveAttribute('data-masked', 'false')
    await userEvent.click(screen.getByRole('button', { name: 'Hide' }))
    expect(area).toHaveAttribute('data-masked', 'true')
    await userEvent.type(area, '{{"k":1}')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('No personal credential store is available')
  })

  it('adds a declaration and shows a server validation error inline', async () => {
    const a = api({ requirements: [], missing: [] })
    a.save.mockRejectedValueOnce(new CodeApiError('secret "x": "PATH" is not an allowed environment variable', 400))
    a.save.mockResolvedValueOnce({ requirements: [view({ name: 'x', type: 'api_key', status: 'missing', fields: ['value'], env: [{ var: 'X_KEY', field: 'value' }], files: [] })], missing: ['x'] })
    render(<ProjectSecrets projectId="p1" api={a} />)
    await userEvent.click(await screen.findByRole('button', { name: /Add secret/ }))
    await userEvent.type(screen.getByLabelText('Secret name'), 'x')
    await userEvent.type(screen.getByLabelText('Variable 1'), 'PATH')
    await userEvent.click(screen.getByRole('button', { name: /Save declaration/ }))
    expect(await screen.findByTestId('project-secret-editor-error')).toHaveTextContent('PATH')
    await userEvent.clear(screen.getByLabelText('Variable 1'))
    await userEvent.type(screen.getByLabelText('Variable 1'), 'X_KEY')
    await userEvent.click(screen.getByRole('button', { name: /Save declaration/ }))
    await waitFor(() => expect(a.save).toHaveBeenLastCalledWith('p1', [{ name: 'x', type: 'api_key', description: undefined, required: true, env: [{ var: 'X_KEY', field: 'value' }], files: [] }]))
    expect(await screen.findByTestId('project-secret-x')).toBeInTheDocument()
  })

  it('edits and removes a declaration', async () => {
    const a = api({ requirements: [view({ name: 'k', type: 'api_key', fields: ['value'], env: [{ var: 'K', field: 'value' }], files: [] })], missing: ['k'] })
    a.save.mockResolvedValueOnce({ requirements: [view({ name: 'k', type: 'api_key', required: false, fields: ['value'], env: [{ var: 'K', field: 'value' }], files: [] })], missing: [] })
    a.save.mockResolvedValueOnce({ requirements: [], missing: [] })
    render(<ProjectSecrets projectId="p1" api={a} />)
    await userEvent.click(await screen.findByRole('button', { name: 'Edit k' }))
    expect(screen.getByLabelText('Secret name')).toBeDisabled()
    await userEvent.click(screen.getByLabelText('Required'))
    await userEvent.click(screen.getByRole('button', { name: /Save declaration/ }))
    await waitFor(() => expect(a.save).toHaveBeenCalledWith('p1', [expect.objectContaining({ name: 'k', required: false })]))
    await userEvent.click(await screen.findByRole('button', { name: 'Remove k' }))
    await waitFor(() => expect(a.save).toHaveBeenLastCalledWith('p1', []))
    expect(await screen.findByTestId('project-secrets-empty')).toBeInTheDocument()
  })
})
