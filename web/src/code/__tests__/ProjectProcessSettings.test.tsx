import { describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import type { CodeProcessPackInfo, CodeProject, CodeProjectProcessSettings } from '@/api/code'
import ProjectProcessSettings from '../ProjectProcessSettings'

const now = new Date().toISOString()

function project(process: Partial<CodeProjectProcessSettings> | null = {}): CodeProject {
  const p: CodeProject = {
    id: 'p1', slug: 'shop', name: 'shop', repoOwner: 'o', repoName: 'shop', repoUrl: 'https://x', defaultBranch: 'main',
    private: true, currentEnv: 1, status: 'ready', steps: [], sessions: [], createdAt: now, updatedAt: now,
  }
  if (process) p.process = { artifactsBase: '', effectiveBase: 'docs', defaultBase: 'docs', packIds: [], packId: '', effectivePackId: 'software-dev', ...process }
  return p
}

const PACKS: CodeProcessPackInfo[] = [
  { id: 'software-dev', name: 'Software development', builtin: true, version: '2', digest: 'a', tracks: [] },
  { id: 'my-copy', name: 'My copy', version: '1.0.0', digest: 'b', tracks: [] },
]
const loadPacks = () => Promise.resolve(PACKS)

describe('ProjectProcessSettings', () => {
  it('shows the default folder and a path example', () => {
    render(<ProjectProcessSettings project={project()} save={vi.fn()} loadPacks={loadPacks} />)
    const input = screen.getByLabelText('Documents folder')
    expect(input).toHaveValue('')
    expect(input).toHaveAttribute('placeholder', 'docs')
    expect(screen.getByTestId('project-process-preview')).toHaveTextContent('docs/<feature>/requirements.md')
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled()
  })

  it('shows the configured folder', () => {
    render(<ProjectProcessSettings project={project({ artifactsBase: 'specs', effectiveBase: 'specs' })} save={vi.fn()} loadPacks={loadPacks} />)
    expect(screen.getByLabelText('Documents folder')).toHaveValue('specs')
    expect(screen.getByTestId('project-process-preview')).toHaveTextContent('specs/<feature>/requirements.md')
  })

  it('saves only the folder when only the folder changed', async () => {
    const save = vi.fn().mockResolvedValue(project({ artifactsBase: 'specs/features', effectiveBase: 'specs/features' }))
    const onSaved = vi.fn()
    render(<ProjectProcessSettings project={project()} save={save} onSaved={onSaved} loadPacks={loadPacks} />)
    await userEvent.type(screen.getByLabelText('Documents folder'), 'specs/features/')
    expect(screen.getByTestId('project-process-preview')).toHaveTextContent('specs/features/<feature>/requirements.md')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(save).toHaveBeenCalledWith('p1', { artifactsBase: 'specs/features/' })
    expect(await screen.findByRole('status')).toHaveTextContent('New Factory runs write to specs/features/')
    expect(onSaved).toHaveBeenCalled()
  })

  it('shows a validation error inline', async () => {
    const save = vi.fn().mockRejectedValue(new Error('documents folder must stay inside the repository (no "..")'))
    render(<ProjectProcessSettings project={project()} save={save} loadPacks={loadPacks} />)
    await screen.findByLabelText('Offer all processes')
    await userEvent.type(screen.getByLabelText('Documents folder'), '../out')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent('stay inside the repository'))
  })

  it('offers all processes by default and limits them with a default', async () => {
    const save = vi.fn().mockResolvedValue(project({ packIds: ['my-copy'], packId: 'my-copy', effectivePackId: 'my-copy' }))
    render(<ProjectProcessSettings project={project()} save={save} loadPacks={loadPacks} />)
    const all = await screen.findByLabelText('Offer all processes')
    expect(all).toBeChecked()
    expect(screen.getByLabelText('Offer My copy')).toBeDisabled()
    await userEvent.click(all)
    // The default stays offered and cannot be unchecked.
    expect(screen.getByLabelText('Offer Software development')).toBeChecked()
    expect(screen.getByLabelText('Offer Software development')).toBeDisabled()
    await userEvent.click(screen.getByLabelText('Offer My copy'))
    await userEvent.selectOptions(screen.getByLabelText('Default process'), 'my-copy')
    expect(screen.getByLabelText('Offer My copy')).toBeDisabled()
    await userEvent.click(screen.getByLabelText('Offer Software development'))
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(save).toHaveBeenCalledWith('p1', { packIds: ['my-copy'], packId: 'my-copy' })
    expect(await screen.findByRole('status')).toHaveTextContent('use My copy by default')
  })

  it('shows a retry when the processes cannot load', async () => {
    const failing = vi.fn().mockRejectedValueOnce(new Error('boom')).mockResolvedValue(PACKS)
    render(<ProjectProcessSettings project={project()} save={vi.fn()} loadPacks={failing} />)
    expect(await screen.findByText("Couldn't load processes")).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /Retry/ }))
    expect(await screen.findByLabelText('Offer all processes')).toBeInTheDocument()
  })

  it('links to Process Studio for the default process', async () => {
    const onNavigate = vi.fn()
    render(<ProjectProcessSettings project={project({ packIds: ['my-copy'], packId: 'my-copy' })} save={vi.fn()} loadPacks={loadPacks} onNavigate={onNavigate} />)
    await userEvent.click(await screen.findByRole('button', { name: 'Edit in Process Studio' }))
    expect(onNavigate).toHaveBeenCalledWith('/code/processes/my-copy')
  })

  it('renders nothing on older servers', () => {
    const { container } = render(<ProjectProcessSettings project={project(null)} save={vi.fn()} loadPacks={loadPacks} />)
    expect(container).toBeEmptyDOMElement()
  })
})
