import { describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { CodeApiError, type CodeProject, type CodeProjectRecipe, type CodeRecipeRevision } from '@/api/code'
import ProjectRecipe, { recipeSourceLabel } from '../ProjectRecipe'

const now = new Date().toISOString()

function project(partial: Partial<CodeProject> = {}): CodeProject {
  return {
    id: 'p1', slug: 'p', name: 'p', repoOwner: 'o', repoName: 'p', repoUrl: '', defaultBranch: 'main', private: true,
    currentEnv: 1, status: 'ready', steps: [], sessions: [], createdAt: now, updatedAt: now, ...partial,
  }
}

function rev(revision: number, partial: Partial<CodeRecipeRevision> = {}): CodeRecipeRevision {
  return { revision, recipeYaml: '', startScript: `#!/bin/sh\n# r${revision}\n`, source: 'settings', author: 'alice', createdAt: now, ...partial }
}

function api(recipe: CodeProjectRecipe) {
  return {
    get: vi.fn().mockResolvedValue(recipe),
    save: vi.fn(),
    restore: vi.fn(),
  }
}

describe('recipeSourceLabel', () => {
  it('labels every source', () => {
    expect(recipeSourceLabel({ source: 'session' })).toBe('from saved session')
    expect(recipeSourceLabel({ source: 'settings' })).toBe('edited in settings')
    expect(recipeSourceLabel({ source: 'imported' })).toBe('imported from repository')
    expect(recipeSourceLabel({ source: 'restored', note: 'restored from r3' })).toBe('restored from r3')
  })
})

describe('ProjectRecipe (Start script)', () => {
  it('shows a skeleton while loading and an error with Retry', async () => {
    const a = api({ current: null, revisions: [] })
    a.get.mockReturnValueOnce(new Promise(() => {}))
    const { unmount } = render(<ProjectRecipe project={project()} api={a} />)
    expect(screen.getByTestId('project-recipe-loading')).toBeInTheDocument()
    unmount()

    const b = api({ current: null, revisions: [] })
    b.get.mockRejectedValueOnce(new Error('boom'))
    render(<ProjectRecipe project={project()} api={b} />)
    expect(await screen.findByRole('alert')).toHaveTextContent("Couldn't load the start script: boom")
    await userEvent.click(screen.getByRole('button', { name: /Retry/ }))
    expect(await screen.findByTestId('project-recipe-empty')).toBeInTheDocument()
  })

  it('empty state opens the editor on a start script template', async () => {
    const a = api({ current: null, revisions: [] })
    render(<ProjectRecipe project={project()} api={a} />)
    expect(screen.getByRole('heading', { name: 'Start script' })).toBeInTheDocument()
    expect(await screen.findByText('No start script — sessions start without services.')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /Write start script/ }))
    expect((screen.getByLabelText('start-services.sh') as HTMLTextAreaElement).value).toContain('astonish-service start web --port 5173')
    expect(screen.queryByLabelText('env.yaml')).toBeNull()
  })

  it('shows the current revision with source, author and the script; no Rebuild', async () => {
    const a = api({ current: rev(2, { source: 'session', startScript: 'npm run dev &\n' }), revisions: [rev(2, { source: 'session' }), rev(1)] })
    render(<ProjectRecipe project={project()} api={a} />)
    expect(await screen.findByTestId('project-recipe-header')).toHaveTextContent('Revision 2 · from saved session · alice')
    expect(screen.getByTestId('project-recipe-script')).toHaveTextContent('npm run dev &')
    expect(screen.queryByTestId('project-recipe-yaml')).toBeNull()
    expect(screen.queryByRole('button', { name: /Rebuild/ })).toBeNull()
  })

  it('says when the current script is empty', async () => {
    render(<ProjectRecipe project={project()} api={api({ current: rev(1, { startScript: '' }), revisions: [rev(1)] })} />)
    expect(await screen.findByText('Empty — sessions start without services.')).toBeInTheDocument()
  })

  it('edits and saves a new revision; Save is disabled while unchanged', async () => {
    const a = api({ current: rev(1), revisions: [rev(1)] })
    a.save.mockResolvedValue({ revision: rev(2), changed: true })
    render(<ProjectRecipe project={project()} api={a} />)
    await userEvent.click(await screen.findByRole('button', { name: /Edit/ }))
    const editor = screen.getByTestId('project-recipe-editor')
    const save = within(editor).getByRole('button', { name: /^Save$/ })
    expect(save).toBeDisabled()
    await userEvent.type(screen.getByLabelText('start-services.sh'), 'echo hi')
    await userEvent.type(screen.getByLabelText('Note'), 'add start')
    expect(save).toBeEnabled()
    a.get.mockResolvedValue({ current: rev(2), revisions: [rev(2), rev(1)] })
    await userEvent.click(save)
    await waitFor(() => expect(a.save).toHaveBeenCalledWith('p1', { startScript: '#!/bin/sh\n# r1\necho hi', note: 'add start' }))
    expect(await screen.findByTestId('project-recipe-message')).toHaveTextContent('Saved revision 2 — applies to new sessions')
    expect(await screen.findByTestId('project-recipe-header')).toHaveTextContent('Revision 2')
  })

  it('reports No changes when the server keeps the revision', async () => {
    const a = api({ current: rev(1), revisions: [rev(1)] })
    a.save.mockResolvedValue({ revision: rev(1), changed: false })
    render(<ProjectRecipe project={project()} api={a} />)
    await userEvent.click(await screen.findByRole('button', { name: /Edit/ }))
    await userEvent.type(screen.getByLabelText('start-services.sh'), ' ')
    await userEvent.click(screen.getByRole('button', { name: /^Save$/ }))
    expect(await screen.findByTestId('project-recipe-message')).toHaveTextContent('No changes')
  })

  it('shows a 400 under the script and stays in the editor', async () => {
    const a = api({ current: rev(1), revisions: [rev(1)] })
    a.save.mockRejectedValue(new CodeApiError('start-services.sh is larger than 256 KiB', 400))
    render(<ProjectRecipe project={project()} api={a} />)
    await userEvent.click(await screen.findByRole('button', { name: /Edit/ }))
    await userEvent.type(screen.getByLabelText('start-services.sh'), 'x')
    await userEvent.click(screen.getByRole('button', { name: /^Save$/ }))
    expect(await screen.findByTestId('project-recipe-save-error')).toHaveTextContent('256 KiB')
    expect(screen.getByTestId('project-recipe-editor')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /Cancel/ }))
    expect(screen.getByTestId('project-recipe-view')).toBeInTheDocument()
  })

  it('lists history with env badges and restores after confirmation', async () => {
    const a = api({ current: rev(2), revisions: [rev(2), rev(1, { source: 'imported', note: 'imported from main@abc1234' })] })
    a.restore.mockResolvedValue({ revision: rev(3, { source: 'restored', note: 'restored from r1' }), changed: true })
    const p = project({ envs: [{ version: 2, status: 'proven', sizeBytes: 1, createdAt: now, recipeRevision: 2 }, { version: 1, status: 'superseded', sizeBytes: 1, createdAt: now, recipeRevision: 1 }] })
    render(<ProjectRecipe project={p} api={a} />)
    await userEvent.click(await screen.findByRole('button', { name: /History \(2\)/ }))
    const r1 = screen.getByTestId('project-recipe-rev-1')
    expect(r1).toHaveTextContent('imported from repository')
    expect(r1).toHaveTextContent('Env v1')
    expect(screen.getByTestId('project-recipe-rev-2')).toHaveTextContent('current')
    await userEvent.click(within(r1).getByRole('button', { name: /Restore/ }))
    expect(a.restore).not.toHaveBeenCalled()
    a.get.mockResolvedValue({ current: rev(3, { source: 'restored', note: 'restored from r1' }), revisions: [rev(3, { source: 'restored', note: 'restored from r1' }), rev(2), rev(1)] })
    await userEvent.click(within(screen.getByTestId('project-recipe-rev-1')).getByRole('button', { name: /Confirm/ }))
    await waitFor(() => expect(a.restore).toHaveBeenCalledWith('p1', 1))
    expect(await screen.findByTestId('project-recipe-message')).toHaveTextContent('Restored r1 as revision 3')
    expect(await screen.findByTestId('project-recipe-header')).toHaveTextContent('Revision 3 · restored from r1')
  })
})
