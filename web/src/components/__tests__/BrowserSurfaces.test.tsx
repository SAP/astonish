import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import BrowserSettings from '../settings/BrowserSettings'
import SandboxBaseTab from '../platformAdmin/SandboxBaseTab'
import { saveFullConfigSection } from '../settings/settingsApi'
import * as sandboxApi from '../../api/platformSandbox'

vi.mock('../settings/settingsApi', () => ({ saveFullConfigSection: vi.fn() }))
vi.mock('../../api/platformSandbox', async () => ({
  ...await vi.importActual<typeof import('../../api/platformSandbox')>('../../api/platformSandbox'),
  getBaseConfig: vi.fn(),
  listOptionalTools: vi.fn().mockResolvedValue([]),
  getBaseStatus: vi.fn().mockResolvedValue({ in_progress: false }),
  configureBase: vi.fn().mockReturnValue({ abort: vi.fn() }),
}))

beforeEach(() => {
  vi.clearAllMocks()
  vi.mocked(saveFullConfigSection).mockResolvedValue({})
  vi.mocked(sandboxApi.getBaseConfig).mockResolvedValue({ layer_id: '', size_bytes: 0, config: null, configured_by: '', configured_at: null, updated_at: '' })
})

describe('supported browser settings', () => {
  it('offers only installed Chromium, custom and remote, without fingerprint settings', async () => {
    const user = userEvent.setup()
    render(<BrowserSettings config={null} />)
    expect(screen.getByRole('switch', { name: /headless mode/i })).not.toBeChecked()
    expect(screen.getByText(/Use installed Chromium in headed mode/)).toBeInTheDocument()
    await user.click(screen.getByRole('combobox', { name: /browser engine/i }))
    expect(screen.getAllByRole('option')).toHaveLength(3)
    expect(screen.queryByText(/fingerprint|auto-downloaded/i)).not.toBeInTheDocument()
  })

  it.each(['default', 'custom', 'remote'])('saves %s without unknown payload fields and permits retry', async engine => {
    const user = userEvent.setup()
    const onSaved = vi.fn()
    render(<BrowserSettings config={{ chrome_path: '/usr/bin/chromium', unknown_key: 'old' }} onSaved={onSaved} />)
    await user.click(screen.getByRole('combobox', { name: /browser engine/i }))
    await user.click(screen.getByRole('option', { name: engine === 'default' ? /default chromium/i : engine === 'custom' ? /custom chrome/i : /remote browser/i }))
    if (engine === 'remote') await user.type(screen.getByLabelText('Remote CDP URL'), 'ws://browser:9222/devtools/browser/test')
    vi.mocked(saveFullConfigSection).mockRejectedValueOnce(new Error('Save rejected'))
    await user.click(screen.getByRole('button', { name: /save changes/i }))
    expect(await screen.findByText('Save rejected')).toBeInTheDocument()
    expect(onSaved).not.toHaveBeenCalled()
    await user.click(screen.getByRole('button', { name: /save changes/i }))
    expect(await screen.findByText('Saved')).toBeInTheDocument()
    const payload = vi.mocked(saveFullConfigSection).mock.calls.at(-1)![1]
    expect(payload).not.toHaveProperty('unknown_key')
    expect(payload.chrome_path).toBe(engine === 'custom' ? '/usr/bin/chromium' : '')
    expect(payload.remote_cdp_url).toBe(engine === 'remote' ? 'ws://browser:9222/devtools/browser/test' : '')
    expect(onSaved).toHaveBeenCalledTimes(1)
  })
})

describe('base sandbox browser selector', () => {
  it.each(['default', 'none'] as const)('builds with supported %s browser selection', async engine => {
    render(<SandboxBaseTab />)
    const select = await screen.findByRole('combobox')
    expect(select).toHaveValue('default')
    expect(within(select).getAllByRole('option')).toHaveLength(2)
    expect(within(select).getByRole('option', { name: 'Chromium + KasmVNC (headed, standard)' })).toBeInTheDocument()
    expect(screen.queryByText(/fingerprint|anti-detect/i)).not.toBeInTheDocument()
    fireEvent.change(select, { target: { value: engine } })
    fireEvent.click(screen.getByRole('button', { name: /build/i }))
    await waitFor(() => expect(sandboxApi.configureBase).toHaveBeenCalled())
    expect(vi.mocked(sandboxApi.configureBase).mock.calls[0][0].config.browser).toEqual({ engine })
    await act(async () => vi.mocked(sandboxApi.configureBase).mock.calls[0][0].onError('Build rejected'))
    expect(screen.getByText('Build rejected')).toBeInTheDocument()
    expect(screen.getByRole('combobox')).toHaveValue(engine)
  })
})
