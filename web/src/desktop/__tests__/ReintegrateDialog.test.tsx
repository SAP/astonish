import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const api = vi.hoisted(() => ({ reintegrate: vi.fn() }))
vi.mock('../localEngine', async orig => ({
  ...(await orig<typeof import('../localEngine')>()),
  reintegrate: api.reintegrate,
}))
vi.mock('@tauri-apps/api/core', () => ({ invoke: vi.fn() }))
vi.mock('@tauri-apps/plugin-dialog', () => ({ open: vi.fn() }))

import { ReintegrateSourceMovedError, type Reintegration } from '../localEngine'
import ReintegrateDialog, { resolveConflictsPrompt } from '../ReintegrateDialog'

const base: Reintegration = { phase: 'ready', sourceBranch: 'main', workspaceBranch: 'astonish/ws-1234', sourceTip: 'tip1' }

function renderDialog(over: Partial<Parameters<typeof ReintegrateDialog>[0]> = {}) {
  const props = {
    open: true, repoId: 'r1', sessionId: 's1', workspaceBranch: 'astonish/ws-1234', sourceBranch: 'main',
    onClose: vi.fn(), onAskAgent: vi.fn(), onDone: vi.fn(), ...over,
  }
  render(<ReintegrateDialog {...props} />)
  return props
}

const state = () => screen.getByTestId('reintegrate-state').getAttribute('data-state')

beforeEach(() => { api.reintegrate.mockReset() })

describe('ReintegrateDialog', () => {
  it('Preparing → Ready → Reintegrate → Done', async () => {
    let resolvePrepare: (v: Reintegration) => void = () => {}
    api.reintegrate.mockReturnValueOnce(new Promise(r => { resolvePrepare = r }))
    api.reintegrate.mockResolvedValueOnce({ ...base, phase: 'done', commitSha: 'abcdef1234', subject: 'Add feature' })
    const p = renderDialog()
    expect(state()).toBe('preparing')
    expect(screen.getByText('Preparing…')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Cancel' })).toBeDisabled()
    resolvePrepare(base)
    expect(await screen.findByText(/Squash the workspace changes from/)).toBeInTheDocument()
    expect(api.reintegrate).toHaveBeenNthCalledWith(1, 'r1', 's1', 'prepare', { allowStash: false, expectedSourceTip: '' })
    await userEvent.click(screen.getByRole('button', { name: 'Reintegrate' }))
    await waitFor(() => expect(state()).toBe('done'))
    expect(screen.getByTestId('reintegrate-state')).toHaveTextContent('Reintegrated as abcdef1 “Add feature” on main.')
    expect(api.reintegrate).toHaveBeenNthCalledWith(2, 'r1', 's1', 'finish', { allowStash: false, expectedSourceTip: 'tip1' })
    expect(p.onDone).toHaveBeenCalled()
    const closes = screen.getAllByRole('button', { name: 'Close' })
    await userEvent.click(closes[0])
    expect(p.onClose).toHaveBeenCalled()
  })

  it('dirty original checkout → stash prompt → Stash and continue → Done', async () => {
    api.reintegrate
      .mockResolvedValueOnce(base)
      .mockResolvedValueOnce({ ...base, needsStash: true, targetDirty: ['notes.md'] })
      .mockResolvedValueOnce({ ...base, phase: 'done', commitSha: '1111111', subject: 'S' })
    renderDialog()
    await userEvent.click(await screen.findByRole('button', { name: 'Reintegrate' }))
    expect(await screen.findByText('Your original checkout has uncommitted changes:')).toBeInTheDocument()
    expect(screen.getByText('notes.md')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Stash and continue' }))
    await waitFor(() => expect(state()).toBe('done'))
    expect(api.reintegrate).toHaveBeenLastCalledWith('r1', 's1', 'finish', { allowStash: true, expectedSourceTip: 'tip1' })
  })

  it('stash prompt Cancel closes', async () => {
    api.reintegrate.mockResolvedValueOnce(base).mockResolvedValueOnce({ ...base, needsStash: true, targetDirty: ['a'] })
    const p = renderDialog()
    await userEvent.click(await screen.findByRole('button', { name: 'Reintegrate' }))
    await userEvent.click(await screen.findByRole('button', { name: 'Cancel' }))
    expect(p.onClose).toHaveBeenCalled()
  })

  it('workspace conflicts: Ask the agent sends the resolve turn; Check again prepares again', async () => {
    api.reintegrate.mockResolvedValue({ ...base, phase: 'workspace-conflicts', conflicts: ['a.go', 'b.go'] })
    const p = renderDialog()
    expect(await screen.findByText(/conflicted in:/)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Check again' }))
    await waitFor(() => expect(api.reintegrate).toHaveBeenCalledTimes(2))
    await userEvent.click(await screen.findByRole('button', { name: 'Ask the agent to resolve' }))
    expect(p.onClose).toHaveBeenCalled()
    expect(p.onAskAgent).toHaveBeenCalledWith(resolveConflictsPrompt(['a.go', 'b.go']))
    expect(resolveConflictsPrompt(['a.go', 'b.go'])).toBe("Resolve the merge conflicts in: a.go, b.go. Keep both sides' intent, then tell me when you are done.")
  })

  it('restore conflicts → Finish runs stash-pop → Done', async () => {
    api.reintegrate
      .mockResolvedValueOnce(base)
      .mockResolvedValueOnce({ ...base, phase: 'pop-conflicts', conflicts: ['x.txt'] })
      .mockResolvedValueOnce({ ...base, phase: 'done', commitSha: '2222222', subject: 'S' })
    renderDialog()
    await userEvent.click(await screen.findByRole('button', { name: 'Reintegrate' }))
    expect(await screen.findByText(/restoring your stashed changes conflicted/)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Finish' }))
    await waitFor(() => expect(state()).toBe('done'))
    expect(api.reintegrate).toHaveBeenLastCalledWith('r1', 's1', 'stash-pop', { allowStash: false, expectedSourceTip: '' })
  })

  it('nothing to reintegrate', async () => {
    api.reintegrate.mockResolvedValueOnce({ ...base, phase: 'no-changes' })
    renderDialog()
    await waitFor(() => expect(state()).toBe('noChanges'))
    expect(screen.getByTestId('reintegrate-state')).toHaveTextContent('Nothing to reintegrate — the workspace matches main.')
  })

  it('error offers Retry of the same step', async () => {
    api.reintegrate.mockResolvedValueOnce(base).mockRejectedValueOnce(new Error('merge failed')).mockResolvedValueOnce({ ...base, phase: 'done', commitSha: '3', subject: 'S' })
    renderDialog()
    await userEvent.click(await screen.findByRole('button', { name: 'Reintegrate' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('merge failed')
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
    await waitFor(() => expect(state()).toBe('done'))
    expect(api.reintegrate).toHaveBeenLastCalledWith('r1', 's1', 'finish', { allowStash: false, expectedSourceTip: 'tip1' })
  })

  it('source moved: prepares again once, then errors', async () => {
    api.reintegrate
      .mockResolvedValueOnce(base)
      .mockRejectedValueOnce(new ReintegrateSourceMovedError())
      .mockResolvedValueOnce({ ...base, sourceTip: 'tip2' })
      .mockRejectedValueOnce(new ReintegrateSourceMovedError())
    renderDialog()
    await userEvent.click(await screen.findByRole('button', { name: 'Reintegrate' }))
    await waitFor(() => expect(state()).toBe('ready'))
    expect(api.reintegrate).toHaveBeenCalledTimes(3)
    await userEvent.click(screen.getByRole('button', { name: 'Reintegrate' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('main keeps moving; try again.')
    expect(api.reintegrate).toHaveBeenLastCalledWith('r1', 's1', 'finish', { allowStash: false, expectedSourceTip: 'tip2' })
  })

  it('Escape closes when idle but not while working', async () => {
    let resolvePrepare: (v: Reintegration) => void = () => {}
    api.reintegrate.mockReturnValueOnce(new Promise(r => { resolvePrepare = r }))
    const p = renderDialog()
    await userEvent.keyboard('{Escape}')
    expect(p.onClose).not.toHaveBeenCalled()
    resolvePrepare(base)
    await screen.findByRole('button', { name: 'Reintegrate' })
    await userEvent.keyboard('{Escape}')
    expect(p.onClose).toHaveBeenCalled()
  })
})
