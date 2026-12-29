import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

vi.mock('@/api/code', async (orig) => ({
  ...(await orig<typeof import('@/api/code')>()),
  fetchCodeGitChanges: vi.fn(),
  fetchCodeGitDiff: vi.fn(),
  fetchCodeGitLog: vi.fn(),
  fetchCodeGitShow: vi.fn(),
  fetchCodeGitBranches: vi.fn(),
  stageCodeGit: vi.fn(),
  unstageCodeGit: vi.fn(),
  discardCodeGit: vi.fn(),
  commitCodeGit: vi.fn(),
  checkoutCodeGit: vi.fn(),
  initCodeGit: vi.fn(),
}))

import {
  commitCodeGit, discardCodeGit, fetchCodeGitChanges, fetchCodeGitDiff, fetchCodeGitLog, fetchCodeGitShow,
  initCodeGit, stageCodeGit, type CodeGitChanges,
} from '@/api/code'
import GitPane from '../GitPane'
import type { GitDataSource } from '../gitSource'

// Radix Checkbox measures itself; jsdom has no ResizeObserver.
if (!('ResizeObserver' in globalThis)) {
  class ResizeObserverStub { observe() {} unobserve() {} disconnect() {} }
  ;(globalThis as unknown as { ResizeObserver: typeof ResizeObserverStub }).ResizeObserver = ResizeObserverStub
}

const dirty: CodeGitChanges = {
  repo: true, branch: 'main', head: 'abc',
  changes: [
    { path: 'src/app.css', index: 'M', worktree: ' ' },
    { path: 'game.js', index: ' ', worktree: 'M' },
    { path: 'notes.md', index: '?', worktree: '?' },
  ],
}
const clean: CodeGitChanges = { repo: true, branch: 'main', head: 'def', changes: [] }

function renderPane(onChanged = vi.fn()) {
  render(<GitPane sessionId="s1" visible refreshSignal={0} onChanged={onChanged} />)
  return onChanged
}

describe('GitPane', () => {
  beforeEach(() => { vi.resetAllMocks() })

  it('groups staged and unstaged changes with status letters', async () => {
    vi.mocked(fetchCodeGitChanges).mockResolvedValue(dirty)
    renderPane()
    const stagedGroup = await screen.findByRole('region', { name: 'Staged changes' })
    expect(within(stagedGroup).getByLabelText('src/app.css M')).toBeInTheDocument()
    const changes = screen.getByRole('region', { name: 'Changes' })
    expect(within(changes).getByLabelText('game.js M')).toBeInTheDocument()
    expect(within(changes).getByLabelText('notes.md U')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Commit staged/ })).toBeDisabled()
  })

  it('opens a colored diff for a file and stages from it', async () => {
    vi.mocked(fetchCodeGitChanges).mockResolvedValue(dirty)
    vi.mocked(fetchCodeGitDiff).mockResolvedValue('@@ -1 +1 @@\n-old\n+new\n')
    vi.mocked(stageCodeGit).mockResolvedValue({ ...dirty, changes: [{ path: 'game.js', index: 'M', worktree: ' ' }] })
    renderPane()
    await userEvent.click(await screen.findByLabelText('game.js M'))
    expect(await screen.findByTestId('git-diff')).toHaveTextContent('+new')
    expect(fetchCodeGitDiff).toHaveBeenCalledWith('s1', 'game.js', false)
    await userEvent.click(screen.getByRole('button', { name: 'Stage' }))
    expect(stageCodeGit).toHaveBeenCalledWith('s1', ['game.js'])
  })

  it('commits with a message and reports the change', async () => {
    vi.mocked(fetchCodeGitChanges).mockResolvedValue(dirty)
    vi.mocked(commitCodeGit).mockResolvedValue(clean)
    const onChanged = renderPane()
    await userEvent.type(await screen.findByLabelText('Commit message'), 'Pink theme')
    await userEvent.click(screen.getByRole('button', { name: /Commit staged/ }))
    expect(commitCodeGit).toHaveBeenCalledWith('s1', 'Pink theme', { amend: false })
    expect(await screen.findByText(/working tree is clean/)).toBeInTheDocument()
    expect(onChanged).toHaveBeenCalled()
    expect(screen.getByLabelText('Commit message')).toHaveValue('')
  })

  it('shows server errors inline (e.g. .env refused)', async () => {
    vi.mocked(fetchCodeGitChanges).mockResolvedValue(dirty)
    vi.mocked(commitCodeGit).mockRejectedValue(new Error('refusing to commit .env files (add them to .gitignore)'))
    renderPane()
    await userEvent.type(await screen.findByLabelText('Commit message'), 'x')
    await userEvent.click(screen.getByRole('button', { name: /Commit staged/ }))
    expect(await screen.findByRole('alert')).toHaveTextContent('.env')
  })

  it('asks before discarding', async () => {
    vi.mocked(fetchCodeGitChanges).mockResolvedValue(dirty)
    vi.mocked(discardCodeGit).mockResolvedValue(clean)
    renderPane()
    await userEvent.click(await screen.findByRole('button', { name: 'Discard game.js' }))
    expect(discardCodeGit).not.toHaveBeenCalled()
    expect(screen.getByRole('alert')).toHaveTextContent("Discard game.js? This can’t be undone.")
    await userEvent.click(within(screen.getByRole('alert')).getByRole('button', { name: 'Discard' }))
    await waitFor(() => expect(discardCodeGit).toHaveBeenCalledWith('s1', ['game.js']))
  })

  it('shows history and a commit diff', async () => {
    vi.mocked(fetchCodeGitChanges).mockResolvedValue(clean)
    vi.mocked(fetchCodeGitLog).mockResolvedValue([{ sha: 'a'.repeat(40), short: 'aaaaaaa', subject: 'Pink theme', author: 'Astonish', date: new Date().toISOString() }])
    vi.mocked(fetchCodeGitShow).mockResolvedValue('commit aaa\n+pink\n')
    renderPane()
    await userEvent.click(await screen.findByRole('button', { name: /History/ }))
    await userEvent.click(await screen.findByText('Pink theme'))
    expect(await screen.findByTestId('git-diff')).toHaveTextContent('+pink')
  })

  it('offers to initialize a repository', async () => {
    vi.mocked(fetchCodeGitChanges).mockResolvedValue({ repo: false, changes: [] })
    vi.mocked(initCodeGit).mockResolvedValue(dirty)
    renderPane()
    await userEvent.click(await screen.findByRole('button', { name: 'Initialize repository' }))
    expect(initCodeGit).toHaveBeenCalledWith('s1')
    expect(await screen.findByRole('region', { name: 'Changes' })).toBeInTheDocument()
  })

  describe('with an injected source', () => {
    const makeSource = (over: Partial<GitDataSource> = {}): GitDataSource => ({
      changes: vi.fn().mockResolvedValue({ ...dirty, upstream: 'origin/main', ahead: 1, behind: 0 }),
      diff: vi.fn().mockResolvedValue('+local\n'),
      log: vi.fn().mockResolvedValue([{ sha: 'b'.repeat(40), short: 'bbbbbbb', subject: 'Local commit', author: 'Me', date: new Date().toISOString() }]),
      show: vi.fn().mockResolvedValue('commit bbb\n+local\n'),
      branches: vi.fn().mockResolvedValue([]),
      stage: vi.fn().mockResolvedValue(dirty),
      unstage: vi.fn().mockResolvedValue(dirty),
      discard: vi.fn().mockResolvedValue(dirty),
      commit: vi.fn().mockResolvedValue(clean),
      checkout: vi.fn().mockResolvedValue(dirty),
      init: vi.fn().mockResolvedValue(dirty),
      ...over,
    })

    it('uses the source for every call and never the Code Cloud API', async () => {
      const source = makeSource()
      render(<GitPane sessionId="s1" visible refreshSignal={0} source={source} />)
      await userEvent.click(await screen.findByLabelText('game.js M'))
      expect(await screen.findByTestId('git-diff')).toHaveTextContent('+local')
      expect(source.diff).toHaveBeenCalledWith('s1', 'game.js', false)
      await userEvent.click(screen.getByRole('button', { name: 'Stage' }))
      expect(source.stage).toHaveBeenCalledWith('s1', ['game.js'])
      await userEvent.click(screen.getByRole('button', { name: 'Back to changes' }))
      await userEvent.click(screen.getByRole('button', { name: /History/ }))
      await userEvent.click(await screen.findByText('Local commit'))
      expect(source.show).toHaveBeenCalledWith('s1', 'b'.repeat(40))
      expect(fetchCodeGitChanges).not.toHaveBeenCalled()
      expect(fetchCodeGitDiff).not.toHaveBeenCalled()
      expect(fetchCodeGitLog).not.toHaveBeenCalled()
    })

    it('hides Pull and Push when the source has no push/pull', async () => {
      render(<GitPane sessionId="s1" visible refreshSignal={0} source={makeSource()} />)
      await screen.findByRole('region', { name: 'Changes' })
      expect(screen.queryByRole('button', { name: /Push/ })).toBeNull()
      expect(screen.queryByRole('button', { name: /Pull/ })).toBeNull()
    })

    it('shows ahead/behind and pushes, showing the result message', async () => {
      const push = vi.fn().mockResolvedValue({ changes: { ...clean, upstream: 'origin/main', ahead: 0, behind: 0 }, message: 'Pushed main to origin/main' })
      const pull = vi.fn()
      const onChanged = vi.fn()
      render(<GitPane sessionId="s1" visible refreshSignal={0} source={makeSource({ push, pull })} onChanged={onChanged} />)
      expect(await screen.findByTestId('git-ahead-behind')).toHaveTextContent('↑1 ↓0')
      await userEvent.click(screen.getByRole('button', { name: /^Push$/ }))
      expect(push).toHaveBeenCalledWith('s1')
      expect(await screen.findByRole('status')).toHaveTextContent('Pushed main to origin/main')
      expect(screen.getByTestId('git-ahead-behind')).toHaveTextContent('↑0 ↓0')
      expect(onChanged).toHaveBeenCalled()
      expect(screen.getByRole('button', { name: /Pull/ })).toBeEnabled()
    })

    it('offers Publish branch without an upstream and shows push errors', async () => {
      const push = vi.fn().mockRejectedValue(new Error('Git could not authenticate.'))
      const source = makeSource({ changes: vi.fn().mockResolvedValue(dirty), push, pull: vi.fn() })
      render(<GitPane sessionId="s1" visible refreshSignal={0} source={source} />)
      const publish = await screen.findByRole('button', { name: /Publish branch/ })
      expect(screen.getByRole('button', { name: /Pull/ })).toBeDisabled()
      expect(screen.queryByTestId('git-ahead-behind')).toBeNull()
      await userEvent.click(publish)
      expect(await screen.findByRole('alert')).toHaveTextContent('Git could not authenticate.')
    })
  })
})
