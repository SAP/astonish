import { describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { CodeApiError, type CodeEnvironmentPreview, type CodeProject } from '@/api/code'
import SaveEnvironmentDialog from '../SaveEnvironmentDialog'

const now = new Date().toISOString()
const project: CodeProject = {
  id: 'p1', slug: 'p', name: 'p', repoOwner: 'o', repoName: 'p', repoUrl: '', defaultBranch: 'main', private: true,
  currentEnv: 0, status: 'publishing', steps: [], sessions: [], createdAt: now, updatedAt: now,
}

function preview(partial: Partial<CodeEnvironmentPreview> = {}): CodeEnvironmentPreview {
  return { supported: true, sizeBytes: 3 * 1024 * 1024, excludes: ['tmp'], trackedChanges: [], totalTrackedChanges: 0, services: [], branch: 'main', ...partial }
}

function setup(p: Promise<CodeEnvironmentPreview>, save = vi.fn().mockResolvedValue(project)) {
  const api = { preview: vi.fn().mockReturnValue(p), save }
  const onSaved = vi.fn()
  const onOpenChange = vi.fn()
  render(<SaveEnvironmentDialog projectId="p1" sessionId="s1" open onOpenChange={onOpenChange} onSaved={onSaved} api={api} />)
  return { api, onSaved, onOpenChange }
}

describe('SaveEnvironmentDialog', () => {
  it('shows a skeleton while the session is inspected', () => {
    setup(new Promise(() => {}))
    expect(screen.getByTestId('save-env-loading')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /^Save$/ })).toBeNull()
  })

  it('shows the size, exclusions and secrets note; no warnings for a clean session', async () => {
    const { api } = setup(Promise.resolve(preview()))
    expect(await screen.findByTestId('save-env-size')).toHaveTextContent('Snapshot of this session ≈ 3.0 MB')
    expect(screen.getByText('Excluded: /tmp, caches, shell history, logs')).toBeInTheDocument()
    expect(screen.getByText(/the save fails if a secret value is found in a file/)).toBeInTheDocument()
    expect(screen.queryByTestId('save-env-tracked')).toBeNull()
    expect(screen.queryByTestId('save-env-services')).toBeNull()
    expect(api.preview).toHaveBeenCalledWith('p1', 's1')
  })

  it('warns about uncommitted tracked changes and services', async () => {
    setup(Promise.resolve(preview({ trackedChanges: [' M src/a.ts', ' M README.md'], totalTrackedChanges: 23, services: ['web', 'daemon'] })))
    const tracked = await screen.findByTestId('save-env-tracked')
    expect(tracked).toHaveTextContent('23 uncommitted changes to tracked files are not kept — new sessions use the latest main')
    expect(tracked).toHaveTextContent('M src/a.ts')
    expect(tracked).toHaveTextContent('… and 21 more')
    expect(screen.getByTestId('save-env-services')).toHaveTextContent('Services web, daemon are stopped briefly and restarted.')
  })

  it('explains an unsupported backend and offers no Save', async () => {
    setup(Promise.resolve(preview({ supported: false, message: 'saving a session as an environment is not supported on this sandbox backend' })))
    expect(await screen.findByTestId('save-env-unsupported')).toHaveTextContent('not supported on this sandbox backend')
    expect(screen.queryByRole('button', { name: /^Save$/ })).toBeNull()
  })

  it('saves with the note and closes', async () => {
    const { api, onSaved, onOpenChange } = setup(Promise.resolve(preview()))
    await screen.findByTestId('save-env-size')
    await userEvent.type(screen.getByLabelText('Note'), 'node 22 + pnpm')
    await userEvent.click(screen.getByRole('button', { name: /^Save$/ }))
    await waitFor(() => expect(api.save).toHaveBeenCalledWith('p1', 's1', 'node 22 + pnpm'))
    expect(onSaved).toHaveBeenCalledWith(project)
    expect(onOpenChange).toHaveBeenCalledWith(false)
  })

  it('shows a save error inline and stays open', async () => {
    const save = vi.fn().mockRejectedValue(new CodeApiError('Wait for the agent to finish', 409))
    const { onOpenChange } = setup(Promise.resolve(preview()), save)
    await screen.findByTestId('save-env-size')
    await userEvent.click(screen.getByRole('button', { name: /^Save$/ }))
    expect(await screen.findByTestId('save-env-error')).toHaveTextContent('Wait for the agent to finish')
    expect(onOpenChange).not.toHaveBeenCalledWith(false)
  })

  it('shows a preview error', async () => {
    setup(Promise.reject(new Error('Session not found')))
    expect(await screen.findByRole('alert')).toHaveTextContent("Couldn't inspect the session: Session not found")
  })
})
