import { act, render, screen } from '@testing-library/react'
import { StrictMode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const lines: string[] = []
vi.mock('@xterm/xterm', () => ({
  Terminal: class {
    options: Record<string, unknown> = {}
    open() {}
    loadAddon() {}
    write() {}
    writeln(l: string) { lines.push(l) }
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
  lines.length = 0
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

  describe('with resolveUrl', () => {
    function deferred() {
      let resolve!: (u: string) => void
      let reject!: (e: Error) => void
      const promise = new Promise<string>((res, rej) => { resolve = res; reject = rej })
      return { promise, resolve, reject }
    }

    it('writes Connecting, then opens the resolved URL (not wsUrl)', async () => {
      const d = deferred()
      const resolveUrl = vi.fn(() => d.promise)
      render(<SandboxTerminal wsUrl="ws://x/terminal" theme="dark" reconnectable resolveUrl={resolveUrl} />)
      expect(FakeSocket.all).toHaveLength(0)
      expect(lines.some(l => l.includes('--- Connecting ---'))).toBe(true)
      await act(async () => { d.resolve('ws://127.0.0.1:1/local/v1/code-terminal/t1') })
      expect(FakeSocket.all.map(s => s.url)).toEqual(['ws://127.0.0.1:1/local/v1/code-terminal/t1'])
    })

    it('a rejection shows the error and Reconnect, which resolves again', async () => {
      const resolveUrl = vi.fn()
        .mockRejectedValueOnce(new Error('Sign in again'))
        .mockResolvedValueOnce('ws://e/local/v1/code-terminal/t2')
      render(<SandboxTerminal wsUrl="" theme="dark" reconnectable resolveUrl={resolveUrl} />)
      const btn = await screen.findByRole('button', { name: /Reconnect/ })
      expect(lines.some(l => l.includes('--- Could not connect: Sign in again ---'))).toBe(true)
      expect(FakeSocket.all).toHaveLength(0)
      await act(async () => { btn.click() })
      await flush()
      expect(resolveUrl).toHaveBeenCalledTimes(2)
      expect(FakeSocket.all.map(s => s.url)).toEqual(['ws://e/local/v1/code-terminal/t2'])
      expect(screen.queryByRole('button', { name: /Reconnect/ })).toBeNull()
    })

    it('Reconnect after a drop resolves a fresh URL', async () => {
      let n = 0
      const resolveUrl = vi.fn(() => Promise.resolve(`ws://e/t${++n}`))
      render(<SandboxTerminal wsUrl="" theme="dark" reconnectable resolveUrl={resolveUrl} />)
      await flush()
      act(() => { FakeSocket.all[0].open() })
      act(() => { FakeSocket.all[0].drop() })
      const btn = await screen.findByRole('button', { name: /Reconnect/ })
      await act(async () => { btn.click() })
      await flush()
      expect(FakeSocket.all.map(s => s.url)).toEqual(['ws://e/t1', 'ws://e/t2'])
    })

    it('ignores a URL resolved for a torn-down attempt (StrictMode)', async () => {
      const ds = [deferred(), deferred()]
      let i = 0
      const resolveUrl = vi.fn(() => ds[i++].promise)
      render(<StrictMode><SandboxTerminal wsUrl="" theme="dark" reconnectable resolveUrl={resolveUrl} /></StrictMode>)
      expect(resolveUrl).toHaveBeenCalledTimes(2)
      await act(async () => { ds[0].resolve('ws://e/stale') })
      expect(FakeSocket.all).toHaveLength(0)
      await act(async () => { ds[1].resolve('ws://e/fresh') })
      expect(FakeSocket.all.map(s => s.url)).toEqual(['ws://e/fresh'])
    })

    it('a parent re-render with a new resolveUrl function does not reconnect', async () => {
      const { rerender } = render(<SandboxTerminal wsUrl="" theme="dark" reconnectable resolveUrl={() => Promise.resolve('ws://e/a')} />)
      await flush()
      rerender(<SandboxTerminal wsUrl="" theme="dark" reconnectable resolveUrl={() => Promise.resolve('ws://e/b')} />)
      await flush()
      expect(FakeSocket.all.map(s => s.url)).toEqual(['ws://e/a'])
    })
  })
})
