import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const api = vi.hoisted(() => ({
  getSkills: vi.fn(), getSkillContent: vi.fn(), createSkill: vi.fn(), deleteSkill: vi.fn(),
  setSkillsEnabled: vi.fn(), openKnownFolder: vi.fn(),
}))
vi.mock('../localSettings', async orig => ({ ...(await orig<typeof import('../localSettings')>()), ...api }))
vi.mock('@tauri-apps/api/core', () => ({ invoke: vi.fn() }))

import { EngineError } from '../localEngine'
import SkillsPane from '../settings/SkillsPane'

const state = {
  enabled: true, userDir: '/cfg/skills',
  skills: [
    { name: 'git', description: 'Git help', source: 'builtin', eligible: true, missing: [] },
    { name: 'demo', description: 'My demo', source: 'user', eligible: false, missing: ['bin:jq'] },
  ],
}

describe('SkillsPane', () => {
  beforeEach(() => {
    Object.values(api).forEach(f => f.mockReset())
  })

  it('groups skills, shows missing requirements and views content', async () => {
    api.getSkills.mockResolvedValue(state)
    api.getSkillContent.mockResolvedValue('---\nname: demo\n---\nbody')
    render(<SkillsPane onConfigChanged={vi.fn()} />)
    expect(await screen.findByText('Built-in')).toBeInTheDocument()
    expect(screen.getByText('Yours')).toBeInTheDocument()
    expect(screen.getByText('Missing: bin:jq')).toBeInTheDocument()
    expect(within(screen.getByLabelText('Skill git')).queryByRole('button', { name: /Delete/ })).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'View demo' }))
    expect(await screen.findByText(/body/)).toBeInTheDocument()
  })

  it('creates a skill and reports a duplicate', async () => {
    api.getSkills.mockResolvedValue(state)
    api.createSkill.mockRejectedValueOnce(new EngineError(409, 'exists')).mockResolvedValue('/cfg/skills/new-one/SKILL.md')
    const changed = vi.fn()
    render(<SkillsPane onConfigChanged={changed} />)
    await screen.findByText('Built-in')
    await userEvent.click(screen.getByRole('button', { name: /New skill/ }))
    const dialog = await screen.findByRole('dialog')
    const create = within(dialog).getByRole('button', { name: /Create/ })
    await userEvent.type(within(dialog).getByLabelText('Name'), 'Bad')
    expect(create).toBeDisabled()
    await userEvent.clear(within(dialog).getByLabelText('Name'))
    await userEvent.type(within(dialog).getByLabelText('Name'), 'new-one')
    await userEvent.click(create)
    expect(await within(dialog).findByText('A skill with this name already exists')).toBeInTheDocument()
    await userEvent.click(create)
    expect(await screen.findByText('/cfg/skills/new-one/SKILL.md')).toBeInTheDocument()
    expect(api.createSkill).toHaveBeenLastCalledWith('new-one', '')
    expect(changed).toHaveBeenCalled()
  })

  it('deletes your skill after confirm, toggles with rollback and opens the folder', async () => {
    api.getSkills.mockResolvedValue(state)
    api.deleteSkill.mockResolvedValue(undefined)
    api.setSkillsEnabled.mockRejectedValue(new Error('read-only config'))
    api.openKnownFolder.mockResolvedValue(undefined)
    render(<SkillsPane onConfigChanged={vi.fn()} />)
    await userEvent.click(await screen.findByRole('button', { name: 'Delete demo' }))
    const dialog = await screen.findByRole('dialog')
    await userEvent.click(within(dialog).getByRole('button', { name: /Delete/ }))
    await waitFor(() => expect(api.deleteSkill).toHaveBeenCalledWith('demo'))

    const sw = screen.getByRole('switch', { name: 'Skills enabled' })
    await userEvent.click(sw)
    expect(await screen.findByText('read-only config')).toBeInTheDocument()
    expect(sw).toHaveAttribute('data-state', 'checked')

    await userEvent.click(screen.getByRole('button', { name: /Open skills folder/ }))
    expect(api.openKnownFolder).toHaveBeenCalledWith('skills')
  })

  it('shows the error state with Retry', async () => {
    api.getSkills.mockRejectedValueOnce(new Error('nope')).mockResolvedValue({ ...state, skills: [] })
    render(<SkillsPane onConfigChanged={vi.fn()} />)
    await userEvent.click(await screen.findByRole('button', { name: /Retry/ }))
    expect(await screen.findByText('No skills yet.')).toBeInTheDocument()
  })
})
