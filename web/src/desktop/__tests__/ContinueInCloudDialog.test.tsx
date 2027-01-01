import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const api = vi.hoisted(() => ({
  handoffPush: vi.fn(),
  handoffSummary: vi.fn(),
  createProjectSession: vi.fn(),
  changes: vi.fn(),
}))
vi.mock('../localEngine', async orig => ({
  ...(await orig<typeof import('../localEngine')>()),
  handoffPush: api.handoffPush,
  handoffSummary: api.handoffSummary,
}))
vi.mock('../localWorkbench', async orig => ({
  ...(await orig<typeof import('../localWorkbench')>()),
  localGitSource: () => ({ changes: api.changes }),
}))
vi.mock('@/api/code', async orig => ({
  ...(await orig<typeof import('@/api/code')>()),
  createProjectSession: api.createProjectSession,
}))
vi.mock('@tauri-apps/api/core', () => ({ invoke: vi.fn() }))
vi.mock('@tauri-apps/plugin-dialog', () => ({ open: vi.fn() }))

import type { CodeProject } from '@/api/code'
import { takePendingDraft } from '@/code/pendingTurn'
import ContinueInCloudDialog, { CHANGES_UNKNOWN_TEXT, handoffDraft, uncommittedText } from '../ContinueInCloudDialog'
import { EngineError, HandoffSummaryError, type LocalSession, type Repository } from '../localEngine'

const repository: Repository = { id: 'r1', name: 'rocket', path: '/r', branch: 'main', remote: 'git@github.com:acme/rocket.git', isGit: true, missing: false, addedAt: '' }
const session: LocalSession = { id: 'abcdef123456', title: 'Fix login', updatedAt: '', messageCount: 3, working: false, readOnly: false }
const project = { id: 'p1', name: 'rocket', repoOwner: 'acme', repoName: 'rocket', cloneUrl: 'https://github.com/acme/rocket.git', status: 'ready' } as CodeProject
const BRANCH = 'astonish/fix-login-abcdef12'

function renderDialog() {
  const props = { open: true, repository, session, project, onClose: vi.fn(), onStarted: vi.fn() }
  render(<ContinueInCloudDialog {...props} />)
  return props
}
const step = () => screen.getByTestId('handoff-step').getAttribute('data-step')
// Continue is enabled once the pending changes have been read.
async function clickContinue() {
  const b = screen.getByRole('button', { name: 'Continue' })
  await waitFor(() => expect(b).toBeEnabled())
  await userEvent.click(b)
}

beforeEach(() => {
  for (const f of Object.values(api)) f.mockReset()
  api.changes.mockResolvedValue({ repo: true, changes: [] })
  api.handoffPush.mockResolvedValue({ branch: BRANCH, head: 'abc', committed: false })
  api.handoffSummary.mockResolvedValue('## Goal\nFix it')
  api.createProjectSession.mockResolvedValue({ id: 'cs1', title: 'Fix login', status: 'starting', createdAt: '', updatedAt: '' })
})

describe('ContinueInCloudDialog', () => {
  it('pushes, summarizes, starts and leaves the draft for the new session', async () => {
    const p = renderDialog()
    expect(screen.getByText(BRANCH)).toBeInTheDocument()
    expect(screen.getByText(/acme\/rocket/)).toBeInTheDocument()
    expect(screen.getByRole('checkbox', { name: 'Include a summary of this session' })).toBeChecked()
    await clickContinue()
    await waitFor(() => expect(p.onStarted).toHaveBeenCalledWith('cs1'))
    expect(api.handoffPush).toHaveBeenCalledWith('r1', 'abcdef123456', BRANCH)
    expect(api.handoffSummary).toHaveBeenCalledWith('r1', 'abcdef123456', BRANCH)
    expect(api.createProjectSession).toHaveBeenCalledWith('p1', 'Fix login', { branch: BRANCH })
    expect(api.handoffPush.mock.invocationCallOrder[0]).toBeLessThan(api.handoffSummary.mock.invocationCallOrder[0])
    expect(api.handoffSummary.mock.invocationCallOrder[0]).toBeLessThan(api.createProjectSession.mock.invocationCallOrder[0])
    expect(takePendingDraft('cs1')).toBe(`## Goal\nFix it\n\nContinue from branch \`${BRANCH}\`.`)
  })

  it('lists the files that will be committed, calling out untracked ones', async () => {
    api.changes.mockResolvedValue({ repo: true, changes: [
      { path: 'a.txt', index: ' ', worktree: 'M' },
      { path: '.env.local', index: '?', worktree: '?' },
    ] })
    renderDialog()
    expect(await screen.findByText(uncommittedText(2, 1, false))).toBeInTheDocument()
    expect(uncommittedText(2, 1, false)).toContain('including 1 untracked (new) file')
    const list = screen.getByRole('list', { name: 'Files to commit' })
    expect(list).toHaveTextContent('a.txt')
    expect(list).toHaveTextContent('.env.local')
  })

  it('shows no file note for a clean folder', async () => {
    renderDialog()
    await waitFor(() => expect(screen.getByRole('button', { name: 'Continue' })).toBeEnabled())
    expect(screen.queryByRole('list', { name: 'Files to commit' })).not.toBeInTheDocument()
    expect(screen.queryByText(CHANGES_UNKNOWN_TEXT)).not.toBeInTheDocument()
  })

  it('warns that everything will be pushed when the changes are unknown', async () => {
    api.changes.mockRejectedValue(new Error('boom'))
    renderDialog()
    expect(await screen.findByText(CHANGES_UNKNOWN_TEXT)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Continue' })).toBeEnabled()
  })

  it('pushes once on a double click', async () => {
    let release: (v: unknown) => void = () => {}
    api.handoffPush.mockReturnValue(new Promise(r => { release = r }))
    const p = renderDialog()
    const b = screen.getByRole('button', { name: 'Continue' })
    await waitFor(() => expect(b).toBeEnabled())
    await userEvent.dblClick(b)
    release({ branch: BRANCH, head: 'x', committed: false })
    await waitFor(() => expect(p.onStarted).toHaveBeenCalledWith('cs1'))
    expect(api.handoffPush).toHaveBeenCalledTimes(1)
    expect(api.createProjectSession).toHaveBeenCalledTimes(1)
  })

  it('skips the summary when the checkbox is off', async () => {
    const p = renderDialog()
    await userEvent.click(screen.getByRole('checkbox'))
    await clickContinue()
    await waitFor(() => expect(p.onStarted).toHaveBeenCalledWith('cs1'))
    expect(api.handoffSummary).not.toHaveBeenCalled()
    expect(takePendingDraft('cs1')).toBe(handoffDraft('', BRANCH))
    expect(handoffDraft('', BRANCH)).toBe(`Continue the work on branch \`${BRANCH}\`.`)
  })

  it('shows the git message on a push failure and retries the push', async () => {
    api.handoffPush.mockRejectedValueOnce(new EngineError(409, 'Permission denied (publickey)'))
    const p = renderDialog()
    await clickContinue()
    expect(await screen.findByRole('alert')).toHaveTextContent('Permission denied (publickey)')
    expect(screen.getByTestId('handoff-step').getAttribute('data-failed-at')).toBe('push')
    expect(screen.queryByRole('button', { name: 'Continue without summary' })).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
    await waitFor(() => expect(p.onStarted).toHaveBeenCalledWith('cs1'))
    expect(api.handoffPush).toHaveBeenCalledTimes(2)
  })

  it('offers Continue without summary after a summary failure', async () => {
    api.handoffSummary.mockRejectedValue(new HandoffSummaryError('no_model'))
    const p = renderDialog()
    await clickContinue()
    expect(await screen.findByRole('alert')).toHaveTextContent('No model is configured for this session')
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
    await waitFor(() => expect(api.handoffSummary).toHaveBeenCalledTimes(2))
    await screen.findByRole('alert')
    await userEvent.click(screen.getByRole('button', { name: 'Continue without summary' }))
    await waitFor(() => expect(p.onStarted).toHaveBeenCalledWith('cs1'))
    expect(api.handoffPush).toHaveBeenCalledTimes(1)
    expect(takePendingDraft('cs1')).toBe(handoffDraft('', BRANCH))
  })

  it('retries only the start after a start failure', async () => {
    api.createProjectSession.mockRejectedValueOnce(new Error('Branch not found on GitHub'))
    const p = renderDialog()
    await clickContinue()
    expect(await screen.findByRole('alert')).toHaveTextContent('Branch not found on GitHub')
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
    await waitFor(() => expect(p.onStarted).toHaveBeenCalledWith('cs1'))
    expect(api.handoffPush).toHaveBeenCalledTimes(1)
    expect(api.handoffSummary).toHaveBeenCalledTimes(1)
    expect(api.createProjectSession).toHaveBeenCalledTimes(2)
    expect(takePendingDraft('cs1')).toContain('## Goal')
  })

  it('disables Cancel while a request is in flight', async () => {
    let release: (v: unknown) => void = () => {}
    api.handoffPush.mockReturnValue(new Promise(r => { release = r }))
    const p = renderDialog()
    await clickContinue()
    expect(step()).toBe('pushing')
    expect(screen.getByRole('status')).toHaveTextContent('Pushing your work')
    expect(screen.getByRole('button', { name: 'Cancel' })).toBeDisabled()
    await userEvent.keyboard('{Escape}')
    expect(p.onClose).not.toHaveBeenCalled()
    release({ branch: BRANCH, head: 'x', committed: true })
    await waitFor(() => expect(p.onStarted).toHaveBeenCalled())
  })

  it('Cancel closes from Confirm', async () => {
    const p = renderDialog()
    await userEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(p.onClose).toHaveBeenCalled()
    expect(api.handoffPush).not.toHaveBeenCalled()
  })
})
