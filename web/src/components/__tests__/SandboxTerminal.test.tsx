import { act, render, screen } from '@testing-library/react'
import { StrictMode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

vi.mock('@xterm/xterm', () => ({
  Terminal: class {
    options: Record<string, unknown> = {}
    open() {}
    loadAddon() {}
    write() {}
    writeln() {}
    dispose() {}
    onData() { return { dispose() {} } }
    onResize() { return { dispose() {} } }
  },
}))
vi.mock('@xterm/addon-fit', () => ({ FitAddon: class { fit() {} proposeDimensions() { return { cols: 80, rows: 24 } } } }))
vi.mock('@xterm/addon-web-links', () => ({ WebLinksAddon: class {} }))
vi.mock('@xterm/xterm/css/xterm.css', () => ({}))

import SandboxTerminal from '../SandboxTerminal'

class FakeSocket {
  static OPEN = 1
  static all: FakeSocket[] = []
  readyState = 0
  binaryType = ''
  onopen: (() => void) | null = null
  onclose: (() => void) | null = null
  onmessage: ((e: { data: unknown }) => void) | null = null
  onerror: (() => void) | null = null
  sent: unknown[] = []
  constructor(public url: string) { FakeSocket.all.push(this) }
  send(d: unknown) { this.sent.push(d) }
  // Like a browser: close() reports onclose asynchronously.
  close() { this.readyState = 3; setTimeout(() => this.onclose?.(), 0) }
  open() { this.readyState = 1; this.onopen?.() }
  drop() { this.readyState = 3; this.onclose?.() }
}

if (!('ResizeObserver' in globalThis)) {
  class ResizeObserverStub { observe() {} unobserve() {} disconnect() {} }
  ;(globalThis as unknown as { ResizeObserver: typeof ResizeObserverStub }).ResizeObserver = ResizeObserverStub
}

beforeEach(() => {
  FakeSocket.all = []
  vi.stubGlobal('WebSocket', FakeSocket)
})
afterEach(() => { vi.unstubAllGlobals() })

const flush = () => act(async () => { await new Promise(r => setTimeout(r, 5)) })

describe('SandboxTerminal', () => {
  it('a socket closed by cleanup never shows Reconnect over the live one (StrictMode)', async () => {
    render(<StrictMode><SandboxTerminal wsUrl="ws://x/terminal" theme="dark" reconnectable /></StrictMode>)
    expect(FakeSocket.all.length).toBe(2)
    act(() => { FakeSocket.all[1].open() })
    await flush()
    expect(screen.queryByRole('button', { name: /Reconnect/ })).toBeNull()
  })

  it('an unexpected drop of the live socket shows Reconnect, which opens a new one', async () => {
    render(<SandboxTerminal wsUrl="ws://x/terminal" theme="dark" reconnectable />)
    const live = FakeSocket.all[FakeSocket.all.length - 1]
    act(() => { live.open() })
    act(() => { live.drop() })
    const btn = await screen.findByRole('button', { name: /Reconnect/ })
    act(() => { btn.click() })
    await flush()
    expect(screen.queryByRole('button', { name: /Reconnect/ })).toBeNull()
    expect(FakeSocket.all.length).toBe(2)
  })

  it('a theme change does not reconnect (the shell keeps running)', async () => {
    const { rerender } = render(<SandboxTerminal wsUrl="ws://x/terminal" theme="dark" reconnectable />)
    const n = FakeSocket.all.length
    rerender(<SandboxTerminal wsUrl="ws://x/terminal" theme="light" reconnectable />)
    await flush()
    expect(FakeSocket.all.length).toBe(n)
  })
})
