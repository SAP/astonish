import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import type { CliStatus } from '../localEngine'

const engine = vi.hoisted(() => ({ fetchCliStatus: vi.fn(), installCli: vi.fn() }))
vi.mock('../localEngine', async importOriginal => {
  const actual = await importOriginal<typeof import('../localEngine')>()
  return { ...actual, ...engine }
})

import { EngineError } from '../localEngine'
import CliInstallBanner, { CLI_BANNER_DISMISSED_KEY } from '../CliInstallBanner'

const base: CliStatus = {
  onPath: false, pathBinary: '', pathVersion: '', isBundledLink: false,
  bundledBinary: '/Applications/Astonish.app/Contents/MacOS/astonish',
  targetPath: '/usr/local/bin/astonish', targetExists: false, targetIsLink: false,
  targetIsDir: false, targetBroken: false, bundleTransient: false,
}
const installed: CliStatus = { ...base, onPath: true, isBundledLink: true, targetExists: true, targetIsLink: true }

beforeEach(() => {
  engine.fetchCliStatus.mockReset()
  engine.installCli.mockReset()
  window.localStorage.clear()
})

describe('CliInstallBanner', () => {
  it('is hidden when the command already links to the bundled binary', async () => {
    engine.fetchCliStatus.mockResolvedValue(installed)
    const { container } = render(<CliInstallBanner />)
    await vi.waitFor(() => expect(engine.fetchCliStatus).toHaveBeenCalled())
    expect(container).toBeEmptyDOMElement()
  })

  it('shows UsingOther for a non-bundled astonish on PATH and can be dismissed', async () => {
    engine.fetchCliStatus.mockResolvedValue({ ...base, onPath: true, pathBinary: '/opt/homebrew/bin/astonish', pathVersion: '2.3.0' })
    render(<CliInstallBanner />)
    expect(await screen.findByText('Terminal uses astonish at /opt/homebrew/bin/astonish (2.3.0).')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Dismiss' }))
    expect(screen.queryByText(/Terminal uses astonish/)).not.toBeInTheDocument()
    expect(window.localStorage.getItem(CLI_BANNER_DISMISSED_KEY)).toBe('1')
  })

  it('stays hidden after dismissal', async () => {
    window.localStorage.setItem(CLI_BANNER_DISMISSED_KEY, '1')
    engine.fetchCliStatus.mockResolvedValue(base)
    const { container } = render(<CliInstallBanner />)
    await vi.waitFor(() => expect(engine.fetchCliStatus).toHaveBeenCalled())
    expect(container).toBeEmptyDOMElement()
  })

  it('offers install and reports success', async () => {
    engine.fetchCliStatus.mockResolvedValue(base)
    let resolve: (s: CliStatus) => void = () => {}
    engine.installCli.mockReturnValue(new Promise(r => { resolve = r }))
    render(<CliInstallBanner />)
    expect(await screen.findByText(/Install the astonish command to use/)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Install' }))
    expect(engine.installCli).toHaveBeenCalledWith({ replace: false })
    expect(screen.getByText('Installing the astonish command…')).toBeInTheDocument()
    resolve(installed)
    expect(await screen.findByText(/Installed. Open a new terminal and run/)).toBeInTheDocument()
  })

  it('asks before replacing a foreign file, and Cancel returns to the offer', async () => {
    engine.fetchCliStatus.mockResolvedValue(base)
    engine.installCli
      .mockRejectedValueOnce(new EngineError(409, 'target_is_file', { status: { ...base, targetExists: true } }))
      .mockRejectedValueOnce(new EngineError(409, 'target_is_file', { status: { ...base, targetExists: true } }))
      .mockResolvedValueOnce(installed)
    render(<CliInstallBanner />)
    await userEvent.click(await screen.findByRole('button', { name: 'Install' }))
    expect(await screen.findByText('/usr/local/bin/astonish already exists and is not managed by Astonish Desktop. Replace it?')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    await userEvent.click(await screen.findByRole('button', { name: 'Install' }))
    await userEvent.click(await screen.findByRole('button', { name: 'Replace' }))
    expect(engine.installCli).toHaveBeenLastCalledWith({ replace: true })
    expect(await screen.findByText(/Installed. Open a new terminal/)).toBeInTheDocument()
  })

  it('handles a cancelled admin prompt and retries', async () => {
    engine.fetchCliStatus.mockResolvedValue(base)
    engine.installCli.mockRejectedValueOnce(new EngineError(400, 'cancelled')).mockResolvedValueOnce(installed)
    render(<CliInstallBanner />)
    await userEvent.click(await screen.findByRole('button', { name: 'Install' }))
    expect(await screen.findByText('Installation cancelled.')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Install again' }))
    expect(await screen.findByText(/Installed. Open a new terminal/)).toBeInTheDocument()
  })

  it('shows other errors with Retry, and hides on unsupported OS', async () => {
    engine.fetchCliStatus.mockResolvedValue(base)
    engine.installCli.mockRejectedValueOnce(new EngineError(500, 'disk full')).mockRejectedValueOnce(new EngineError(501, 'unsupported_os'))
    const { container } = render(<CliInstallBanner />)
    await userEvent.click(await screen.findByRole('button', { name: 'Install' }))
    expect(await screen.findByText('Could not install the astonish command: disk full')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
    await vi.waitFor(() => expect(container).toBeEmptyDOMElement())
  })

  it('asks the user to move the app when it runs from a transient location', async () => {
    engine.fetchCliStatus.mockResolvedValue({ ...base, bundleTransient: true })
    render(<CliInstallBanner />)
    expect(await screen.findByText('Move Astonish to the Applications folder and reopen it to install the astonish command.')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Install' })).not.toBeInTheDocument()
  })

  it('maps bundle_not_installed from install to the move-app message', async () => {
    engine.fetchCliStatus.mockResolvedValue(base)
    engine.installCli.mockRejectedValueOnce(new EngineError(409, 'bundle_not_installed', { status: { ...base, bundleTransient: true } }))
    render(<CliInstallBanner />)
    await userEvent.click(await screen.findByRole('button', { name: 'Install' }))
    expect(await screen.findByText(/Move Astonish to the Applications folder/)).toBeInTheDocument()
  })

  it('asks before replacing a foreign symlink (e.g. Homebrew)', async () => {
    engine.fetchCliStatus.mockResolvedValue(base)
    engine.installCli
      .mockRejectedValueOnce(new EngineError(409, 'target_is_foreign_link', { status: { ...base, targetExists: true, targetIsLink: true } }))
      .mockResolvedValueOnce({ ...base, onPath: true, isBundledLink: true, targetExists: true, targetIsLink: true })
    render(<CliInstallBanner />)
    await userEvent.click(await screen.findByRole('button', { name: 'Install' }))
    expect(await screen.findByText(/points to another astonish installation\s*\. Replace it\?/)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Replace' }))
    expect(engine.installCli).toHaveBeenLastCalledWith({ replace: true })
  })

  it('explains a folder in the way and offers no replace', async () => {
    engine.fetchCliStatus.mockResolvedValue(base)
    engine.installCli.mockRejectedValueOnce(new EngineError(409, 'target_is_directory', { status: { ...base, targetExists: true, targetIsDir: true } }))
    render(<CliInstallBanner />)
    await userEvent.click(await screen.findByRole('button', { name: 'Install' }))
    expect(await screen.findByText('/usr/local/bin/astonish is a folder. Remove or rename it to install the astonish command.')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Replace' })).not.toBeInTheDocument()
  })
})
