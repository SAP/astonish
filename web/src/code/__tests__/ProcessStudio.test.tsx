import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

vi.mock('@/api/code', async () => {
  const actual = await vi.importActual<typeof import('@/api/code')>('@/api/code')
  return {
    ...actual,
    listCodeLibrary: vi.fn(),
    getCodeLibraryPack: vi.fn(),
    createCodeLibraryPack: vi.fn(),
    updateCodeLibraryPack: vi.fn(),
    validateCodeLibraryPack: vi.fn(),
    deleteCodeLibraryPack: vi.fn(),
    downloadCodeLibraryYaml: vi.fn(),
    assistCodeLibraryPack: vi.fn(),
  }
})

import {
  CodeApiError, assistCodeLibraryPack, createCodeLibraryPack, deleteCodeLibraryPack, getCodeLibraryPack, listCodeLibrary, updateCodeLibraryPack,
} from '@/api/code'
import ProcessStudio from '../ProcessStudio'
import { detailOf, libraryView, softwareDev } from './packFixture'

function copy() {
  return { ...softwareDev(), id: 'my-copy', name: 'My copy', version: '1.0.0', library: { forkedFrom: 'software-dev@2', createdBy: 'me' } }
}

const builtin = detailOf(softwareDev(), { builtin: true, editable: false })

describe('ProcessStudio', () => {
  beforeEach(() => {
    vi.mocked(listCodeLibrary).mockReset().mockResolvedValue([builtin.view])
    vi.mocked(getCodeLibraryPack).mockReset().mockImplementation(async id => {
      if (id === 'software-dev') return builtin
      if (id === 'my-copy') return detailOf(copy(), { forkedFrom: 'software-dev@2' })
      throw new CodeApiError('This process does not exist', 404)
    })
    vi.mocked(updateCodeLibraryPack).mockReset()
    vi.mocked(createCodeLibraryPack).mockReset()
    vi.mocked(deleteCodeLibraryPack).mockReset()
  })

  it('shows skeleton rows while loading', () => {
    vi.mocked(listCodeLibrary).mockReturnValue(new Promise(() => {}))
    render(<ProcessStudio packId="" onNavigate={vi.fn()} />)
    expect(screen.getByTestId('studio-loading')).toBeInTheDocument()
  })

  it('explains that a team workspace is needed', async () => {
    vi.mocked(listCodeLibrary).mockRejectedValue(new CodeApiError('Process Studio needs a team workspace', 503))
    render(<ProcessStudio packId="" onNavigate={vi.fn()} />)
    expect(await screen.findByTestId('studio-no-team')).toHaveTextContent('Process Studio needs a team workspace')
  })

  it('lists the library with the empty team hint and opens the built-in read-only', async () => {
    render(<ProcessStudio packId="" onNavigate={vi.fn()} />)
    expect(await screen.findByTestId('studio-pack-software-dev')).toHaveTextContent('built-in · read-only')
    expect(screen.getByText(/No team processes yet/)).toBeInTheDocument()
    expect(await screen.findByText('built-in · read-only', { selector: '[data-slot=badge]' })).toBeInTheDocument()
    const name = (await screen.findAllByLabelText('Role name'))[0]
    expect(name).toBeDisabled()
    expect(screen.getByRole('button', { name: /Fork/ })).toBeEnabled()
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull()
    expect(screen.queryByRole('button', { name: /Delete/ })).toBeNull()
    // The flow locks the gated Requirements.
    expect(screen.getByTestId('pack-flow-REQ')).toHaveAttribute('data-gated', 'true')
    expect(screen.getByTestId('pack-flow-CODE')).toHaveAttribute('data-gated', 'false')
  })

  it('forks with a validated id and opens the copy', async () => {
    const onNavigate = vi.fn()
    vi.mocked(createCodeLibraryPack).mockResolvedValue(detailOf(copy()))
    render(<ProcessStudio packId="software-dev" onNavigate={onNavigate} />)
    await userEvent.click(await screen.findByRole('button', { name: /Fork/ }))
    const dialog = await screen.findByRole('dialog')
    const id = within(dialog).getByLabelText('Process id')
    expect(id).toHaveValue('software-dev-copy')
    await userEvent.clear(id)
    await userEvent.type(id, 'Bad Id')
    expect(within(dialog).getByRole('button', { name: 'Fork' })).toBeDisabled()
    await userEvent.clear(id)
    await userEvent.type(id, 'my-copy')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Fork' }))
    await waitFor(() => expect(createCodeLibraryPack).toHaveBeenCalledWith({ from: 'software-dev', id: 'my-copy', name: 'Software development (copy)', description: undefined }))
    expect(onNavigate).toHaveBeenCalledWith('/code/processes/my-copy')
  })

  it('saves an edited role with the digest and shows the new version', async () => {
    vi.mocked(listCodeLibrary).mockResolvedValue([builtin.view, libraryView(copy())])
    vi.mocked(updateCodeLibraryPack).mockImplementation(async (_id, body) => detailOf({ ...body.pack!, version: '1.0.1' }))
    render(<ProcessStudio packId="my-copy" onNavigate={vi.fn()} />)
    const name = (await screen.findAllByLabelText('Role name'))[0]
    const save = screen.getByRole('button', { name: 'Save' })
    expect(save).toBeDisabled()
    await userEvent.clear(name)
    await userEvent.type(name, 'Product Lead')
    expect(screen.getByText('Unsaved changes')).toBeInTheDocument()
    await userEvent.click(save)
    await waitFor(() => expect(updateCodeLibraryPack).toHaveBeenCalled())
    const [id, body] = vi.mocked(updateCodeLibraryPack).mock.calls[0]
    expect(id).toBe('my-copy')
    expect(body.digest).toBe('d-my-copy-1.0.0')
    expect(body.pack!.roles[0].name).toBe('Product Lead')
    expect(await screen.findByTestId('studio-saved')).toHaveTextContent('Saved as version 1.0.1')
  })

  it('shows the field path of an invalid save and Reload on a conflict', async () => {
    vi.mocked(listCodeLibrary).mockResolvedValue([builtin.view, libraryView(copy())])
    vi.mocked(updateCodeLibraryPack)
      .mockRejectedValueOnce(new CodeApiError('process pack my-copy: rules[0].needs[0]: unknown kind "NOPE"', 400))
      .mockRejectedValueOnce(new CodeApiError('This process was changed by someone else; reload it', 409))
    render(<ProcessStudio packId="my-copy" onNavigate={vi.fn()} />)
    const name = (await screen.findAllByLabelText('Role name'))[0]
    await userEvent.type(name, 'x')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByTestId('studio-save-error')).toHaveTextContent('rules[0].needs[0]')
    await userEvent.click(screen.getByRole('button', { name: 'Save' }))
    expect(await screen.findByTestId('studio-save-error')).toHaveTextContent('Changed by someone else')
    vi.mocked(getCodeLibraryPack).mockClear()
    await userEvent.click(screen.getByRole('button', { name: /Reload/ }))
    await waitFor(() => expect(getCodeLibraryPack).toHaveBeenCalledWith('my-copy'))
  })

  it('asks before leaving unsaved changes', async () => {
    const onNavigate = vi.fn()
    vi.mocked(listCodeLibrary).mockResolvedValue([builtin.view, libraryView(copy())])
    render(<ProcessStudio packId="my-copy" onNavigate={onNavigate} />)
    await userEvent.type((await screen.findAllByLabelText('Role name'))[0], 'x')
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false)
    await userEvent.click(screen.getByTestId('studio-pack-software-dev'))
    expect(confirm).toHaveBeenCalledWith('Discard unsaved changes?')
    expect(onNavigate).not.toHaveBeenCalled()
    confirm.mockRestore()
  })

  it('shows why a delete is refused', async () => {
    vi.mocked(listCodeLibrary).mockResolvedValue([builtin.view, libraryView(copy())])
    vi.mocked(deleteCodeLibraryPack).mockRejectedValue(new CodeApiError('Used by shop; change those projects first', 409))
    render(<ProcessStudio packId="my-copy" onNavigate={vi.fn()} />)
    await userEvent.click(await screen.findByRole('button', { name: /Delete/ }))
    await userEvent.click(screen.getByRole('button', { name: /^Delete$/ }))
    expect(await screen.findByTestId('studio-action-error')).toHaveTextContent('Used by shop')
    expect(deleteCodeLibraryPack).toHaveBeenCalledWith('my-copy', 'd-my-copy-1.0.0')
  })

  it('reports an unknown process', async () => {
    render(<ProcessStudio packId="ghost" onNavigate={vi.fn()} />)
    expect(await screen.findByText('This process does not exist')).toBeInTheDocument()
  })

  it('changes the approval mode of a kind on the Work tab', async () => {
    vi.mocked(listCodeLibrary).mockResolvedValue([builtin.view, libraryView(copy())])
    render(<ProcessStudio packId="my-copy" onNavigate={vi.fn()} />)
    await screen.findAllByLabelText('Role name')
    await userEvent.click(screen.getByRole('tab', { name: /Work/ }))
    const group = await screen.findByRole('radiogroup', { name: 'Approval for Requirements' })
    await userEvent.click(within(group).getByRole('radio', { name: 'Automatic' }))
    expect(screen.getByTestId('pack-flow-REQ')).toHaveAttribute('data-gated', 'false')
  })

  it('shows conditions in plain words, not as a preview toggle', async () => {
    vi.mocked(listCodeLibrary).mockResolvedValue([builtin.view, libraryView(copy())])
    render(<ProcessStudio packId="my-copy" onNavigate={vi.fn()} />)
    await screen.findAllByLabelText('Role name')
    expect(screen.queryByText('Preview with:')).toBeNull()
    expect(screen.getByTestId('pack-flow-UX')).toHaveAttribute('data-conditional', 'true')
    expect(screen.getByTestId('pack-flow-only-UX')).toHaveTextContent('only when: UI')
    await userEvent.click(screen.getByRole('tab', { name: 'Rules' }))
    const cond = await screen.findByLabelText('Condition touches_ui')
    await userEvent.clear(cond)
    await userEvent.type(cond, 'The request changes the UI')
    expect(screen.getByTestId('pack-flow-only-UX')).toHaveTextContent('only when: The request changes the UI')
    expect(screen.getByRole('button', { name: 'Remove condition touches_ui' })).toBeDisabled()
  })

  it('proposes a change with the model, shows it, and applies it to the draft only', async () => {
    vi.mocked(listCodeLibrary).mockResolvedValue([builtin.view, libraryView(copy())])
    const next = copy()
    next.roles.push({ id: 'security', name: 'Security Reviewer', instructions: 'x' })
    next.kinds.push({ id: 'SEC', label: 'Security review', prefix: 'SEC', owner: 'security', review: true })
    next.rules.push({ type: 'requires', kind: 'SEC', needs: ['REV'] })
    next.gates!.push({ id: 'sec', kind: 'SEC', riskAtLeast: 'high', blocks: ['BUG'] })
    vi.mocked(assistCodeLibraryPack)
      .mockResolvedValueOnce({ ok: false, error: 'changes[0]: unknown kind "NOPE"' })
      .mockResolvedValueOnce({ ok: true, summary: 'Add a security review after QA.', changes: ['Add the role Security Reviewer (security).', 'Add the work Security review (SEC).'], pack: next })
    render(<ProcessStudio packId="my-copy" onNavigate={vi.fn()} />)
    await screen.findAllByLabelText('Role name')
    await userEvent.click(screen.getByRole('button', { name: /Describe a change/ }))
    await userEvent.type(screen.getByLabelText('Change to make'), 'Add a security review after QA')
    await userEvent.click(screen.getByRole('button', { name: 'Propose' }))
    expect(await screen.findByTestId('studio-assist-error')).toHaveTextContent('unknown kind')
    await userEvent.click(screen.getByRole('button', { name: 'Propose' }))
    const proposal = await screen.findByTestId('studio-proposal')
    expect(proposal).toHaveTextContent('Add the work Security review (SEC).')
    expect(within(screen.getByTestId('studio-proposal-flow')).getByTestId('pack-flow-SEC')).toHaveAttribute('data-gated', 'true')
    // Not applied yet: the editor's flow has no SEC and nothing is unsaved.
    expect(within(screen.getByLabelText('Process flow', { selector: ':not([data-testid="studio-proposal-flow"] *)' })).queryByTestId('pack-flow-SEC')).toBeNull()
    expect(assistCodeLibraryPack).toHaveBeenLastCalledWith({ pack: expect.objectContaining({ id: 'my-copy' }), request: 'Add a security review after QA' })
    await userEvent.click(screen.getByRole('button', { name: /Apply to draft/ }))
    expect(screen.queryByTestId('studio-proposal')).toBeNull()
    expect(screen.getAllByTestId('pack-flow-SEC')).toHaveLength(1)
    expect(screen.getByText('Unsaved changes')).toBeInTheDocument()
    expect(updateCodeLibraryPack).not.toHaveBeenCalled()
  })

  it('offers no Describe a change on a read-only process', async () => {
    render(<ProcessStudio packId="software-dev" onNavigate={vi.fn()} />)
    await screen.findAllByLabelText('Role name')
    expect(screen.queryByRole('button', { name: /Describe a change/ })).toBeNull()
  })
})
