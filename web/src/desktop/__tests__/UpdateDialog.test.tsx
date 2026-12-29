import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const tauri = vi.hoisted(() => {
  const listeners = new Map<string, () => void>()
  const channels: Array<{ onmessage: (v: number) => void }> = []
  class Channel<T> {
    onmessage: (v: T) => void = () => {}
    constructor() { channels.push(this as unknown as { onmessage: (v: number) => void }) }
  }
  return {
    invoke: vi.fn(),
    listeners,
    channels,
    Channel,
    listen: vi.fn(async (name: string, cb: () => void) => {
      listeners.set(name, cb)
      return () => { listeners.delete(name) }
    }),
  }
})
vi.mock('@tauri-apps/api/core', () => ({ invoke: tauri.invoke, Channel: tauri.Channel }))
vi.mock('@tauri-apps/api/event', () => ({ listen: tauri.listen }))
vi.mock('@tauri-apps/plugin-dialog', () => ({ open: vi.fn(), ask: vi.fn() }))

import UpdateDialog, { CHECK_UPDATES_EVENT, CHECK_UPDATES_WINDOW_EVENT } from '../UpdateDialog'

const state = () => screen.getByTestId('update-state').getAttribute('data-state')

async function openFromMenu() {
  await waitFor(() => expect(tauri.listeners.has(CHECK_UPDATES_EVENT)).toBe(true))
  await act(async () => { tauri.listeners.get(CHECK_UPDATES_EVENT)!() })
}

function setTauri(on: boolean) {
  const w = window as unknown as Record<string, unknown>
  if (on) w.__TAURI_INTERNALS__ = {}
  else delete w.__TAURI_INTERNALS__
}

beforeEach(() => {
  tauri.invoke.mockReset()
  tauri.listen.mockClear()
  tauri.listeners.clear()
  tauri.channels.length = 0
  setTauri(true)
})
afterEach(() => setTauri(false))

describe('UpdateDialog', () => {
  it('renders nothing outside Tauri', () => {
    setTauri(false)
    const { container } = render(<UpdateDialog />)
    expect(container).toBeEmptyDOMElement()
    window.dispatchEvent(new Event(CHECK_UPDATES_WINDOW_EVENT))
    expect(screen.queryByTestId('update-state')).toBeNull()
    expect(tauri.listen).not.toHaveBeenCalled()
    expect(tauri.invoke).not.toHaveBeenCalled()
  })

  it('stays closed until asked', () => {
    render(<UpdateDialog />)
    expect(screen.queryByTestId('update-state')).toBeNull()
    expect(tauri.invoke).not.toHaveBeenCalled()
  })

  it('checking → up to date', async () => {
    let resolve: (v: unknown) => void = () => {}
    tauri.invoke.mockReturnValueOnce(new Promise(r => { resolve = r }))
    render(<UpdateDialog />)
    await openFromMenu()
    expect(state()).toBe('checking')
    expect(screen.getByText('Checking…')).toBeInTheDocument()
    expect(tauri.invoke).toHaveBeenCalledWith('check_for_update')
    await act(async () => { resolve({ status: 'up_to_date', current: '2.4.0' }) })
    expect(state()).toBe('up_to_date')
    expect(screen.getByText('Astonish is up to date (v2.4.0)')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'OK' }))
    await waitFor(() => expect(screen.queryByTestId('update-state')).toBeNull())
  })

  it('not configured (opened by the window event)', async () => {
    tauri.invoke.mockResolvedValueOnce({ status: 'not_configured', current: '2.4.0' })
    render(<UpdateDialog />)
    await act(async () => { window.dispatchEvent(new Event(CHECK_UPDATES_WINDOW_EVENT)) })
    expect(await screen.findByText('Updates are not configured in this build.')).toBeInTheDocument()
    expect(state()).toBe('not_configured')
  })

  it('available → Later closes', async () => {
    tauri.invoke.mockResolvedValueOnce({ status: 'available', current: '2.4.0', version: '2.5.0', notes: '<b>Fixes</b>\nand more' })
    render(<UpdateDialog />)
    await openFromMenu()
    expect(await screen.findByText('Version 2.5.0 is available')).toBeInTheDocument()
    // Notes are shown as plain text, never as HTML.
    expect(screen.getByTestId('update-notes').textContent).toBe('<b>Fixes</b>\nand more')
    expect(screen.getByTestId('update-notes').querySelector('b')).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Later' }))
    await waitFor(() => expect(screen.queryByTestId('update-state')).toBeNull())
  })

  it('available → Install and restart → downloading with progress; Escape does not close', async () => {
    tauri.invoke.mockResolvedValueOnce({ status: 'available', current: '2.4.0', version: '2.5.0' })
    tauri.invoke.mockReturnValueOnce(new Promise(() => {}))
    render(<UpdateDialog />)
    await openFromMenu()
    await userEvent.click(await screen.findByRole('button', { name: 'Install and restart' }))
    expect(state()).toBe('downloading')
    expect(tauri.invoke).toHaveBeenLastCalledWith('install_update', { onProgress: tauri.channels[0] })
    expect(screen.getByText('Starting download…')).toBeInTheDocument()
    act(() => { tauri.channels[0].onmessage(2 * 1024 * 1024) })
    expect(screen.getByText('Downloaded 2.0 MB…')).toBeInTheDocument()
    expect(screen.getByRole('progressbar')).toHaveAttribute('aria-valuenow', String(2 * 1024 * 1024))
    expect(screen.queryByRole('button', { name: 'Close' })).toBeNull()
    await userEvent.keyboard('{Escape}')
    expect(state()).toBe('downloading')
  })

  it('install error → Retry installs again', async () => {
    tauri.invoke.mockResolvedValueOnce({ status: 'available', current: '2.4.0', version: '2.5.0' })
    tauri.invoke.mockRejectedValueOnce('signature mismatch')
    tauri.invoke.mockReturnValueOnce(new Promise(() => {}))
    render(<UpdateDialog />)
    await openFromMenu()
    await userEvent.click(await screen.findByRole('button', { name: 'Install and restart' }))
    expect(await screen.findByText('signature mismatch')).toBeInTheDocument()
    expect(state()).toBe('error')
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(state()).toBe('downloading')
    expect(tauri.invoke).toHaveBeenLastCalledWith('install_update', expect.anything())
  })

  it('check error → Retry checks again; Escape closes', async () => {
    tauri.invoke.mockRejectedValueOnce(new Error('network down'))
    tauri.invoke.mockResolvedValueOnce({ status: 'up_to_date', current: '2.4.0' })
    render(<UpdateDialog />)
    await openFromMenu()
    expect(await screen.findByText('network down')).toBeInTheDocument()
    expect(state()).toBe('error')
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(await screen.findByText('Astonish is up to date (v2.4.0)')).toBeInTheDocument()
    expect(tauri.invoke).toHaveBeenCalledTimes(2)
    await userEvent.keyboard('{Escape}')
    await waitFor(() => expect(screen.queryByTestId('update-state')).toBeNull())
  })
})
