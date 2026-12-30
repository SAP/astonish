import { act, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const api = vi.hoisted(() => ({ startProviderAuth: vi.fn(), providerAuthStatus: vi.fn(), cancelProviderAuth: vi.fn() }))
vi.mock('../localSettings', async orig => ({ ...(await orig<typeof import('../localSettings')>()), ...api }))
vi.mock('@tauri-apps/api/core', () => ({ invoke: vi.fn() }))
vi.mock('@tauri-apps/plugin-dialog', () => ({ open: vi.fn() }))

import DeviceCodeSignIn, { EXPIRED_TEXT, POLL_MS } from '../settings/DeviceCodeSignIn'

const flow = { flowId: 'f1', userCode: 'ABCD-1234', verificationUrl: 'https://github.com/login/device', expiresIn: 900, opened: true }

describe('DeviceCodeSignIn', () => {
  beforeEach(() => {
    Object.values(api).forEach(f => f.mockReset())
    api.startProviderAuth.mockResolvedValue(flow)
    api.cancelProviderAuth.mockResolvedValue(undefined)
    vi.useFakeTimers({ shouldAdvanceTime: true })
  })
  afterEach(() => { vi.useRealTimers() })

  it('shows the code, copies it and finishes', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true })
    api.providerAuthStatus.mockResolvedValueOnce({ status: 'pending' }).mockResolvedValue({ status: 'done', provider: 'gh' })
    const onDone = vi.fn()
    render(<DeviceCodeSignIn kind="copilot" name="gh" onDone={onDone} />)
    await userEvent.click(screen.getByRole('button', { name: 'Sign in with GitHub' }))
    expect(await screen.findByTestId('user-code')).toHaveTextContent('ABCD-1234')
    expect(screen.getByText('Waiting for you to approve…')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /Copy code/ }))
    expect(writeText).toHaveBeenCalledWith('ABCD-1234')
    await act(async () => { await vi.advanceTimersByTimeAsync(POLL_MS * 2 + 10) })
    expect(onDone).toHaveBeenCalledWith('gh')
  })

  it('shows the link when the browser did not open, and expiry', async () => {
    api.startProviderAuth.mockResolvedValue({ ...flow, opened: false })
    api.providerAuthStatus.mockResolvedValue({ status: 'expired' })
    render(<DeviceCodeSignIn kind="xai" name="x" onDone={vi.fn()} />)
    await userEvent.click(screen.getByRole('button', { name: 'Sign in with xAI' }))
    expect(await screen.findByText('Open this link in your browser:')).toBeInTheDocument()
    await act(async () => { await vi.advanceTimersByTimeAsync(POLL_MS + 10) })
    expect(await screen.findByText(EXPIRED_TEXT)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Try again' })).toBeInTheDocument()
  })

  it('cancels a pending flow on unmount', async () => {
    api.providerAuthStatus.mockResolvedValue({ status: 'pending' })
    const { unmount } = render(<DeviceCodeSignIn kind="copilot" name="gh" onDone={vi.fn()} />)
    await userEvent.click(screen.getByRole('button', { name: 'Sign in with GitHub' }))
    await screen.findByTestId('user-code')
    unmount()
    expect(api.cancelProviderAuth).toHaveBeenCalledWith('f1')
  })

  it('shows a start failure', async () => {
    api.startProviderAuth.mockRejectedValue(new Error('network down'))
    render(<DeviceCodeSignIn kind="copilot" name="gh" onDone={vi.fn()} />)
    await userEvent.click(screen.getByRole('button', { name: 'Sign in with GitHub' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('network down')
  })
})
