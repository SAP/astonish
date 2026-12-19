import { describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import type { CodeProject, CodeProjectResources } from '@/api/code'
import ProjectResources from '../ProjectResources'

const now = new Date().toISOString()

function project(res: Partial<CodeProjectResources> = {}): CodeProject {
  return {
    id: 'p1', slug: 'todo', name: 'todo', repoOwner: 'o', repoName: 'todo', repoUrl: 'https://x', defaultBranch: 'main',
    private: true, currentEnv: 1, status: 'ready', steps: [], sessions: [], createdAt: now, updatedAt: now,
    resources: { memoryMiB: 0, cpus: 0, defaultMemoryMiB: 2048, defaultCpus: 2, maxMemoryMiB: 7680, maxCpus: 4, liveResize: true, ...res },
  }
}

describe('ProjectResources', () => {
  it('caps options at host capacity', () => {
    render(<ProjectResources project={project()} save={vi.fn()} />)
    const mem = screen.getByLabelText('Memory')
    expect(screen.getByRole('option', { name: 'Default (2 GiB)' })).toBeInTheDocument()
    expect(screen.getByRole('option', { name: '4 GiB' })).not.toBeDisabled()
    expect(screen.getByRole('option', { name: '8 GiB — exceeds host' })).toBeDisabled()
    expect(screen.getByRole('option', { name: '16 GiB — exceeds host' })).toBeDisabled()
    expect(mem).toHaveValue('0')
    const cpuOptions = Array.from((screen.getByLabelText('CPUs') as HTMLSelectElement).options).map(o => o.textContent)
    expect(cpuOptions).toEqual(['Default (2)', '1', '2', '3', '4'])
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled()
  })

  it('saves the chosen values and reports live application', async () => {
    const save = vi.fn().mockResolvedValue({ project: project({ memoryMiB: 4096, cpus: 3 }), applied: 2, failed: 0, liveResize: true })
    const onSaved = vi.fn()
    render(<ProjectResources project={project()} save={save} onSaved={onSaved} />)
    await userEvent.selectOptions(screen.getByLabelText('Memory'), '4096')
    await userEvent.selectOptions(screen.getByLabelText('CPUs'), '3')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(save).toHaveBeenCalledWith('p1', { memoryMiB: 4096, cpus: 3 })
    expect(await screen.findByRole('status')).toHaveTextContent('Applied to 2 running sessions')
    expect(onSaved).toHaveBeenCalled()
  })

  it('says changes apply to new sessions without live resize', async () => {
    const save = vi.fn().mockResolvedValue({ project: project({ cpus: 1, liveResize: false }), applied: 0, failed: 0, liveResize: false })
    render(<ProjectResources project={project({ liveResize: false })} save={save} />)
    expect(screen.getByText(/applies changes to new sessions only/)).toBeInTheDocument()
    await userEvent.selectOptions(screen.getByLabelText('CPUs'), '1')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByRole('status')).toHaveTextContent('Applies to new sessions')
  })

  it('shows a save error inline', async () => {
    const save = vi.fn().mockRejectedValue(new Error('memory 8192 MiB exceeds what this host can give a session'))
    render(<ProjectResources project={project()} save={save} />)
    await userEvent.selectOptions(screen.getByLabelText('Memory'), '4096')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent('exceeds what this host'))
  })

  it('renders nothing on older servers', () => {
    const p = project()
    delete p.resources
    const { container } = render(<ProjectResources project={p} save={vi.fn()} />)
    expect(container).toBeEmptyDOMElement()
  })
})
