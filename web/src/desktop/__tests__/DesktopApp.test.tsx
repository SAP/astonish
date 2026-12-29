import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import type { ConfigSummary, Repository } from '../localEngine'

const engine = vi.hoisted(() => ({
  getEngineInfo: vi.fn(),
  fetchHealth: vi.fn(),
  fetchConfigSummary: vi.fn(),
  listRepositories: vi.fn(),
  addRepository: vi.fn(),
  removeRepository: vi.fn(),
  pickFolder: vi.fn(),
  engineLogs: vi.fn(),
  restartEngine: vi.fn(),
  resetEngineInfo: vi.fn(),
  onEngineTerminated: vi.fn(),
  fetchCliStatus: vi.fn(),
  installCli: vi.fn(),
}))

vi.mock('../localEngine', async importOriginal => {
  const actual = await importOriginal<typeof import('../localEngine')>()
  return { ...actual, ...engine }
})

import DesktopApp from '../DesktopApp'

const repo = (over: Partial<Repository> = {}): Repository => ({
  id: 'r1', name: 'anvil', path: '/src/anvil', branch: 'main', remote: '', isGit: true, missing: false, addedAt: '', ...over,
})

const configured: ConfigSummary = {
  configDir: '/c', configFile: '/c/config.yaml', configExists: true,
  defaultProvider: 'openai', defaultModel: 'gpt-4o', configured: true, providers: ['openai'],
}

beforeEach(() => {
  Object.values(engine).forEach(fn => fn.mockReset())
  engine.getEngineInfo.mockResolvedValue({ baseUrl: 'http://127.0.0.1:1', token: 't' })
  engine.fetchHealth.mockResolvedValue({ status: 'ok', version: 'v', configDir: '/c' })
  engine.fetchConfigSummary.mockResolvedValue(configured)
  engine.listRepositories.mockResolvedValue([])
  engine.engineLogs.mockResolvedValue([])
  engine.restartEngine.mockResolvedValue(undefined)
  engine.onEngineTerminated.mockResolvedValue(() => {})
  engine.fetchCliStatus.mockResolvedValue({
    onPath: true, pathBinary: '/usr/local/bin/astonish', pathVersion: 'v', isBundledLink: true,
    bundledBinary: '/b', targetPath: '/usr/local/bin/astonish', targetExists: true, targetIsLink: true,
    targetIsDir: false, targetBroken: false, bundleTransient: false,
  })
})

describe('DesktopApp', () => {
  it('shows Connecting then the empty Ready state', async () => {
    let resolveHealth: (v: unknown) => void = () => {}
    engine.fetchHealth.mockReturnValue(new Promise(r => { resolveHealth = r }))
    render(<DesktopApp />)
    expect(screen.getByText('Starting local engine…')).toBeInTheDocument()
    resolveHealth({ status: 'ok' })
    expect(await screen.findByRole('heading', { name: 'Add a folder to start' })).toBeInTheDocument()
    expect(screen.getByText('Repositories')).toBeInTheDocument()
  })

  it('shows the failure state with logs and retries via restart_engine', async () => {
    engine.fetchHealth.mockRejectedValueOnce(new Error('engine exited with code 1'))
    engine.engineLogs.mockResolvedValue(['boom line'])
    render(<DesktopApp />)
    expect(await screen.findByText('Local engine failed to start')).toBeInTheDocument()
    expect(screen.getByText('engine exited with code 1')).toBeInTheDocument()
    expect(screen.getByText('boom line')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /Retry/ }))
    expect(engine.restartEngine).toHaveBeenCalled()
    expect(await screen.findByRole('heading', { name: 'Add a folder to start' })).toBeInTheDocument()
  })

  it('renders populated list with branch, non-git and Missing badge', async () => {
    engine.listRepositories.mockResolvedValue([
      repo(),
      repo({ id: 'r2', name: 'notes', path: '/notes', isGit: false, branch: '' }),
      repo({ id: 'r3', name: 'gone', path: '/gone', missing: true }),
    ])
    render(<DesktopApp />)
    const nav = await screen.findByRole('navigation', { name: 'Repositories' })
    await within(nav).findByText('anvil')
    expect(within(nav).getAllByText('main').length).toBeGreaterThan(0)
    expect(within(nav).getByText('not a git repository')).toBeInTheDocument()
    expect(within(nav).getByText('Missing')).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'anvil' })).toBeInTheDocument()
    expect(screen.getByText('Sessions arrive in the next phase.')).toBeInTheDocument()
  })

  it('add flow: cancel is a no-op, added selects, duplicate shows notice', async () => {
    render(<DesktopApp />)
    await screen.findByRole('heading', { name: 'Add a folder to start' })
    const addButton = screen.getAllByRole('button', { name: 'Add folder' })[0]

    engine.pickFolder.mockResolvedValueOnce(null)
    await userEvent.click(addButton)
    expect(engine.addRepository).not.toHaveBeenCalled()

    engine.pickFolder.mockResolvedValueOnce('/src/anvil')
    engine.addRepository.mockResolvedValueOnce({ status: 'added', repository: repo() })
    engine.listRepositories.mockResolvedValue([repo()])
    await userEvent.click(addButton)
    expect(engine.addRepository).toHaveBeenCalledWith('/src/anvil')
    expect(await screen.findByRole('heading', { name: 'anvil' })).toBeInTheDocument()

    engine.pickFolder.mockResolvedValueOnce('/src/anvil')
    engine.addRepository.mockResolvedValueOnce({ status: 'duplicate', repository: repo() })
    await userEvent.click(addButton)
    expect(await screen.findByText('Already added')).toBeInTheDocument()
  })

  it('remove asks for confirmation first', async () => {
    engine.listRepositories.mockResolvedValue([repo()])
    engine.removeRepository.mockResolvedValue(undefined)
    render(<DesktopApp />)
    await userEvent.click(await screen.findByRole('button', { name: 'Remove anvil' }))
    expect(screen.getByText('Remove from list? Files are not deleted.')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'No' }))
    expect(engine.removeRepository).not.toHaveBeenCalled()
    await userEvent.click(screen.getByRole('button', { name: 'Remove anvil' }))
    engine.listRepositories.mockResolvedValue([])
    await userEvent.click(screen.getByRole('button', { name: 'Yes' }))
    expect(engine.removeRepository).toHaveBeenCalledWith('r1')
    expect(await screen.findByRole('heading', { name: 'Add a folder to start' })).toBeInTheDocument()
  })

  it('shows the configured model and a disabled Connect entry', async () => {
    render(<DesktopApp />)
    expect(await screen.findByText('openai · gpt-4o')).toBeInTheDocument()
    const connect = screen.getByRole('button', { name: /Connect to a platform/ })
    expect(connect).toBeDisabled()
    expect(connect).toHaveAttribute('title', 'Available in a later version')
  })

  it('warns when no model is configured', async () => {
    engine.fetchConfigSummary.mockResolvedValue({ ...configured, configured: false, defaultProvider: '', defaultModel: '' })
    render(<DesktopApp />)
    await waitFor(() => expect(screen.getByRole('note')).toHaveTextContent('No model configured — run astonish setup'))
  })

  it('mounts the CLI install banner in the Ready state when astonish is not on PATH', async () => {
    engine.fetchCliStatus.mockResolvedValue({
      onPath: false, pathBinary: '', pathVersion: '', isBundledLink: false,
      bundledBinary: '/b', targetPath: '/usr/local/bin/astonish', targetExists: false, targetIsLink: false,
      targetIsDir: false, targetBroken: false, bundleTransient: false,
    })
    render(<DesktopApp />)
    expect(await screen.findByText(/Install the astonish command to use/)).toBeInTheDocument()
  })

  it('says the configuration could not be read when config.yaml is invalid', async () => {
    engine.fetchConfigSummary.mockRejectedValue(new Error('the Astonish configuration file could not be parsed'))
    render(<DesktopApp />)
    expect(await screen.findByText('The Astonish configuration could not be read')).toBeInTheDocument()
    expect(screen.queryByText(/No model configured/)).not.toBeInTheDocument()
  })

  it('returns to the failure screen when the engine exits after Ready', async () => {
    let terminated: (reason: string) => void = () => {}
    engine.onEngineTerminated.mockImplementation(async (cb: (r: string) => void) => { terminated = cb; return () => {} })
    engine.engineLogs.mockResolvedValue(['local engine exited (code Some(2), signal None)'])
    render(<DesktopApp />)
    await screen.findByRole('heading', { name: 'Add a folder to start' })
    terminated('local engine exited (code Some(2), signal None)')
    expect(await screen.findByText('Local engine failed to start')).toBeInTheDocument()
    expect(engine.resetEngineInfo).toHaveBeenCalled()
    expect(screen.getAllByText('local engine exited (code Some(2), signal None)').length).toBeGreaterThan(0)
  })

  it('treats a network failure as a lost engine, not an inline list error', async () => {
    engine.listRepositories.mockRejectedValue(new TypeError('Failed to fetch'))
    render(<DesktopApp />)
    expect(await screen.findByText('Local engine failed to start')).toBeInTheDocument()
    expect(screen.getByText('The local engine stopped responding.')).toBeInTheDocument()
  })
})
