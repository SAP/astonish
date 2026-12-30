import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const api = vi.hoisted(() => ({
  fetchCliLogin: vi.fn(),
  startConnect: vi.fn(),
  pollConnect: vi.fn(),
  cancelConnect: vi.fn(),
  reopenConnect: vi.fn(),
}))
vi.mock('../localPlatform', async importOriginal => ({
  ...(await importOriginal<typeof import('../localPlatform')>()),
  ...api,
}))

import ConnectDialog, { POLL_MS } from '../ConnectDialog'
import { ConnectError } from '../localPlatform'

const flow = { flowId: 'f1', authorizeUrl: 'https://p.example/oauth/authorize?x=1', opened: true }
const connected = { state: 'connected' as const, url: 'https://p.example', email: 'me@p.example' }

function setup(props: Partial<React.ComponentProps<typeof ConnectDialog>> = {}) {
  const onOpenChange = vi.fn()
  const onConnected = vi.fn()
  const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime })
  const view = render(<ConnectDialog open onOpenChange={onOpenChange} onConnected={onConnected} {...props} />)
  return { user, onOpenChange, onConnected, ...view }
}

const tick = () => act(async () => { await vi.advanceTimersByTimeAsync(POLL_MS) })

beforeEach(() => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  Object.values(api).forEach(fn => fn.mockReset())
  api.fetchCliLogin.mockResolvedValue(null)
  api.cancelConnect.mockResolvedValue(undefined)
  api.startConnect.mockResolvedValue(flow)
  api.pollConnect.mockResolvedValue({ status: 'pending' })
})
afterEach(() => { vi.useRealTimers() })

async function connectTo(user: ReturnType<typeof userEvent.setup>, url = 'https://p.example') {
  const box = screen.getByRole('textbox', { name: 'Server address' })
  await user.clear(box)
  await user.type(box, `${url}{Enter}`)
}

describe('ConnectDialog', () => {
  it('shows Continue as only when a CLI login exists', async () => {
    const { unmount } = setup()
    expect(await screen.findByRole('heading', { name: 'Connect to an Astonish platform' })).toBeInTheDocument()
    await waitFor(() => expect(api.fetchCliLogin).toHaveBeenCalled())
    expect(screen.queryByRole('button', { name: /Continue as/ })).toBeNull()
    expect(screen.getByRole('button', { name: 'Continue' })).toBeDisabled()
    unmount()

    api.fetchCliLogin.mockResolvedValue({ url: 'https://cli.example', email: 'cli@x' })
    const { user } = setup()
    const btn = await screen.findByRole('button', { name: 'Continue as cli@x on cli.example' })
    expect(screen.getByRole('textbox', { name: 'Server address' })).toHaveValue('https://cli.example')
    await user.click(btn)
    expect(api.startConnect).toHaveBeenCalledWith('https://cli.example')
    expect(await screen.findByText('Finish signing in in your browser…')).toBeInTheDocument()
  })

  it('initialUrl wins over the CLI login', async () => {
    api.fetchCliLogin.mockResolvedValue({ url: 'https://cli.example', email: 'cli@x' })
    setup({ initialUrl: 'https://mine.example' })
    await screen.findByRole('button', { name: /Continue as/ })
    expect(screen.getByRole('textbox', { name: 'Server address' })).toHaveValue('https://mine.example')
  })

  it('a successful poll calls onConnected and closes', async () => {
    const { user, onConnected, onOpenChange } = setup()
    await connectTo(user)
    expect(await screen.findByText('Finish signing in in your browser…')).toBeInTheDocument()
    expect(screen.getByRole('textbox', { name: 'Sign-in link' })).toHaveValue(flow.authorizeUrl)
    expect(screen.queryByText(/Your browser did not open/)).toBeNull()
    await tick()
    expect(api.pollConnect).toHaveBeenCalledWith('f1')
    api.pollConnect.mockResolvedValue({ status: 'done', platform: connected })
    await tick()
    await waitFor(() => expect(onConnected).toHaveBeenCalledWith(connected))
    expect(onOpenChange).toHaveBeenCalledWith(false)
  })

  it('shows too_old from the poll and Try again resets', async () => {
    const { user } = setup()
    await connectTo(user)
    await screen.findByText('Finish signing in in your browser…')
    api.pollConnect.mockResolvedValue({ status: 'failed', code: 'too_old' })
    await tick()
    expect(await screen.findByText(/p\.example runs an older Astonish version/)).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Try again' }))
    expect(screen.queryByText(/older Astonish version/)).toBeNull()
    expect(screen.getByRole('textbox', { name: 'Server address' })).toHaveValue('https://p.example')
  })

  it('shows unreachable from start', async () => {
    api.startConnect.mockRejectedValue(new ConnectError('unreachable', 'dial tcp refused'))
    const { user } = setup()
    await connectTo(user, 'https://down.example')
    expect(await screen.findByText('Could not reach down.example.')).toBeInTheDocument()
  })

  it('an expired flow shows the timeout text', async () => {
    const { user } = setup()
    await connectTo(user)
    await screen.findByText('Finish signing in in your browser…')
    api.pollConnect.mockResolvedValue({ status: 'expired', code: 'timeout' })
    await tick()
    expect(await screen.findByText('Sign-in took too long. Try again.')).toBeInTheDocument()
  })

  it('a lost engine says so', async () => {
    const { user } = setup()
    await connectTo(user)
    await screen.findByText('Finish signing in in your browser…')
    api.pollConnect.mockRejectedValue(new TypeError('Failed to fetch'))
    await tick()
    expect(await screen.findByText('The local engine stopped responding.')).toBeInTheDocument()
  })

  it('Cancel stops the flow and returns to the server step', async () => {
    const { user } = setup()
    await connectTo(user)
    await screen.findByText('Finish signing in in your browser…')
    await user.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(api.cancelConnect).toHaveBeenCalledWith('f1')
    expect(screen.getByRole('textbox', { name: 'Server address' })).toBeInTheDocument()
    api.pollConnect.mockClear()
    await tick()
    expect(api.pollConnect).not.toHaveBeenCalled()
  })

  it('says when the browser did not open; Copy and Open again', async () => {
    api.startConnect.mockResolvedValue({ ...flow, opened: false })
    api.reopenConnect.mockResolvedValue({ opened: true })
    const openSpy = vi.spyOn(window, 'open').mockReturnValue(null)
    const { user } = setup()
    // user-event installs its own clipboard stub in setup().
    const writeText = vi.spyOn(navigator.clipboard, 'writeText')
    await connectTo(user)
    expect(await screen.findByText('Your browser did not open. Open the sign-in page:')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: /Copy/ }))
    expect(writeText).toHaveBeenCalledWith(flow.authorizeUrl)
    expect(await screen.findByRole('button', { name: /Copied/ })).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: /Open again/ }))
    expect(api.reopenConnect).toHaveBeenCalledWith('f1')
    await waitFor(() => expect(screen.queryByText(/Your browser did not open/)).toBeNull())
    expect(openSpy).not.toHaveBeenCalled()
    openSpy.mockRestore()
  })

  it('Open again shows the link text when the engine could not open the browser', async () => {
    api.reopenConnect.mockResolvedValue({ opened: false })
    const openSpy = vi.spyOn(window, 'open').mockReturnValue(null)
    const { user } = setup()
    await connectTo(user)
    await screen.findByText('Finish signing in in your browser…')
    expect(screen.queryByText(/Your browser did not open/)).toBeNull()
    await user.click(screen.getByRole('button', { name: /Open again/ }))
    expect(api.reopenConnect).toHaveBeenCalledWith('f1')
    expect(await screen.findByText('Your browser did not open. Open the sign-in page:')).toBeInTheDocument()
    expect(openSpy).not.toHaveBeenCalled()
    openSpy.mockRestore()
  })

  it('Open again ignores a finished flow (409) and shows other failures inline', async () => {
    const { EngineError } = await vi.importActual<typeof import('../localEngine')>('../localEngine')
    api.reopenConnect.mockRejectedValueOnce(new EngineError(409, 'flow is not pending', { code: 'not_pending' }))
    const { user } = setup()
    await connectTo(user)
    await screen.findByText('Finish signing in in your browser…')
    await user.click(screen.getByRole('button', { name: /Open again/ }))
    await waitFor(() => expect(api.reopenConnect).toHaveBeenCalledTimes(1))
    expect(screen.queryByRole('alert')).toBeNull()
    api.reopenConnect.mockRejectedValueOnce(new EngineError(500, 'boom'))
    await user.click(screen.getByRole('button', { name: /Open again/ }))
    expect(await screen.findByRole('alert')).toHaveTextContent('boom')
  })

  it('closing while waiting cancels the flow', async () => {
    const { user, onOpenChange } = setup()
    await connectTo(user)
    await screen.findByText('Finish signing in in your browser…')
    await user.keyboard('{Escape}')
    expect(api.cancelConnect).toHaveBeenCalledWith('f1')
    expect(onOpenChange).toHaveBeenCalledWith(false)
  })
})
