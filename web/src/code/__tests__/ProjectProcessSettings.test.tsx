import { describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import type { CodeProject, CodeProjectProcessSettings } from '@/api/code'
import ProjectProcessSettings from '../ProjectProcessSettings'

const now = new Date().toISOString()

function project(process: Partial<CodeProjectProcessSettings> | null = {}): CodeProject {
  const p: CodeProject = {
    id: 'p1', slug: 'shop', name: 'shop', repoOwner: 'o', repoName: 'shop', repoUrl: 'https://x', defaultBranch: 'main',
    private: true, currentEnv: 1, status: 'ready', steps: [], sessions: [], createdAt: now, updatedAt: now,
  }
  if (process) p.process = { artifactsBase: '', effectiveBase: 'docs', defaultBase: 'docs', ...process }
  return p
}

describe('ProjectProcessSettings', () => {
  it('shows the default folder and a path example', () => {
    render(<ProjectProcessSettings project={project()} save={vi.fn()} />)
    const input = screen.getByLabelText('Documents folder')
    expect(input).toHaveValue('')
    expect(input).toHaveAttribute('placeholder', 'docs')
    expect(screen.getByTestId('project-process-preview')).toHaveTextContent('docs/<feature>/requirements.md')
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled()
  })

  it('shows the configured folder', () => {
    render(<ProjectProcessSettings project={project({ artifactsBase: 'specs', effectiveBase: 'specs' })} save={vi.fn()} />)
    expect(screen.getByLabelText('Documents folder')).toHaveValue('specs')
    expect(screen.getByTestId('project-process-preview')).toHaveTextContent('specs/<feature>/requirements.md')
  })

  it('saves the folder and reports where new runs write', async () => {
    const save = vi.fn().mockResolvedValue(project({ artifactsBase: 'specs/features', effectiveBase: 'specs/features' }))
    const onSaved = vi.fn()
    render(<ProjectProcessSettings project={project()} save={save} onSaved={onSaved} />)
    await userEvent.type(screen.getByLabelText('Documents folder'), 'specs/features/')
    expect(screen.getByTestId('project-process-preview')).toHaveTextContent('specs/features/<feature>/requirements.md')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(save).toHaveBeenCalledWith('p1', { artifactsBase: 'specs/features/' })
    expect(await screen.findByRole('status')).toHaveTextContent('New Factory runs write to specs/features/')
    expect(onSaved).toHaveBeenCalled()
  })

  it('shows a validation error inline', async () => {
    const save = vi.fn().mockRejectedValue(new Error('documents folder must stay inside the repository (no "..")'))
    render(<ProjectProcessSettings project={project()} save={save} />)
    await userEvent.type(screen.getByLabelText('Documents folder'), '../out')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent('stay inside the repository'))
  })

  it('renders nothing on older servers', () => {
    const { container } = render(<ProjectProcessSettings project={project(null)} save={vi.fn()} />)
    expect(container).toBeEmptyDOMElement()
  })
})
