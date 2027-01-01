import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { CodeApiError, type CodeBrowserStatus } from '@/api/code'
import BrowserPane from '../BrowserPane'
import { BrowserViewerKind, setBrowserViewerResolver, viewerUrlFor } from '../browserView'

const ready = { state: 'running', view_available: true, proxy_url: '/api/browser/vnc/s1/' }
const stopped = { state: 'stopped', view_available: false, proxy_url: '/api/browser/vnc/s1/' }

describe('viewerUrlFor', () => {
  it('points KasmVNC at the proxied websocket and scales locally', () => {
    const url = new URL(viewerUrlFor('/api/browser/vnc/s1/', 'http://h', null))
    expect(url.pathname).toBe('/api/browser/vnc/s1/')
    expect(url.searchParams.get('path')).toBe('api/browser/vnc/s1/websockify')
    expect(url.hash).toContain('resize=scale')
  })

  it('keeps an explicit path', () => {
    const url = new URL(viewerUrlFor('/api/browser/vnc/s1/?path=x/websockify', 'http://h', null))
    expect(url.searchParams.get('path')).toBe('x/websockify')
  })

  it('carries the selected team to the viewer page and its websocket', () => {
    const url = new URL(viewerUrlFor('/api/browser/vnc/s1/', 'http://h', 'design'))
    expect(url.searchParams.get('team')).toBe('design')
    expect(url.searchParams.get('path')).toBe('api/browser/vnc/s1/websockify?team=design')
    expect(new URL(viewerUrlFor('/api/browser/vnc/s1/', 'http://h', null)).searchParams.has('team')).toBe(false)
  })
})

describe('BrowserPane', () => {
  it('offers Launch when the browser is not running and shows the live view after', async () => {
    const api = { start: vi.fn().mockResolvedValue(ready), status: vi.fn().mockResolvedValue(stopped) }
    render(<BrowserPane sessionId="s1" visible api={api} />)
    expect(await screen.findByText('Browser not running')).toBeInTheDocument()
    expect(api.start).not.toHaveBeenCalled()
    await userEvent.click(screen.getByRole('button', { name: /Launch browser/ }))
    const frame = await screen.findByTitle('Container browser')
    expect(frame.getAttribute('src')).toContain('/api/browser/vnc/s1/')
    expect(frame.getAttribute('src')).toContain('path=api%2Fbrowser%2Fvnc%2Fs1%2Fwebsockify')
    expect(api.start).toHaveBeenCalledWith('s1')
  })

  it('shows an already running browser, and can hide and show it', async () => {
    const api = { start: vi.fn(), status: vi.fn().mockResolvedValue(ready) }
    render(<BrowserPane sessionId="s1" visible api={api} />)
    expect(await screen.findByTitle('Container browser')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /Hide/ }))
    expect(screen.queryByTitle('Container browser')).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /Show browser/ }))
    expect(screen.getByTitle('Container browser')).toBeInTheDocument()
  })

  it('launches and shows the browser when the agent uses a browser tool', async () => {
    const api = { start: vi.fn().mockResolvedValue(ready), status: vi.fn().mockResolvedValue(stopped) }
    const { rerender } = render(<BrowserPane sessionId="s1" visible={false} api={api} />)
    rerender(<BrowserPane sessionId="s1" visible activitySignal={1} api={api} />)
    expect(await screen.findByTitle('Container browser')).toBeInTheDocument()
    expect(api.start).toHaveBeenCalledWith('s1')
  })

  it('shows a human step with its reason, opens the browser, and reports Done', async () => {
    const api = { start: vi.fn().mockResolvedValue(ready), status: vi.fn().mockResolvedValue(stopped) }
    const onHumanDone = vi.fn()
    render(<BrowserPane sessionId="s1" visible humanRequest="Log in to YouTube" onHumanDone={onHumanDone} api={api} />)
    expect(screen.getByTestId('browser-human-request')).toHaveTextContent('Log in to YouTube')
    expect(await screen.findByTitle('Container browser')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Done' }))
    expect(onHumanDone).toHaveBeenCalledTimes(1)
  })

  it('shows a deployment notice about human steps when given one', () => {
    const api = { start: vi.fn().mockResolvedValue(ready), status: vi.fn().mockResolvedValue(stopped) }
    const { rerender } = render(<BrowserPane sessionId="s1" visible humanNotice="Human browser steps need a single API server." api={api} />)
    expect(screen.getByTestId('browser-human-notice')).toHaveTextContent('single API server')
    rerender(<BrowserPane sessionId="s1" visible api={api} />)
    expect(screen.queryByTestId('browser-human-notice')).toBeNull()
  })

  it('does not start while paused', () => {
    const api = { start: vi.fn().mockResolvedValue(ready), status: vi.fn().mockResolvedValue(ready) }
    render(<BrowserPane sessionId="s1" visible running={false} activitySignal={1} api={api} />)
    expect(api.start).not.toHaveBeenCalled()
    expect(screen.getByText('Session paused')).toBeInTheDocument()
  })

  it('shows a start error and retries', async () => {
    const api = { start: vi.fn().mockRejectedValueOnce(new Error('KasmVNC is required')).mockResolvedValue(ready), status: vi.fn().mockResolvedValue(stopped) }
    render(<BrowserPane sessionId="s1" visible api={api} />)
    await userEvent.click(await screen.findByRole('button', { name: /Launch browser/ }))
    expect(await screen.findByRole('alert')).toHaveTextContent('KasmVNC is required')
    await userEvent.click(screen.getByRole('button', { name: /Try again/ }))
    await waitFor(() => expect(api.start).toHaveBeenCalledTimes(2))
    expect(await screen.findByTitle('Container browser')).toBeInTheDocument()
  })

  it('ignores a status reply that started before a launch and lands after it', async () => {
    let resolveStatus: (s: CodeBrowserStatus) => void = () => {}
    const api = {
      start: vi.fn().mockResolvedValue(ready),
      status: vi.fn().mockImplementation(() => new Promise<CodeBrowserStatus>(r => { resolveStatus = r })),
    }
    render(<BrowserPane sessionId="s1" visible api={api} />)
    await userEvent.click(screen.getByRole('button', { name: /Launch browser/ }))
    expect(await screen.findByTitle('Container browser')).toBeInTheDocument()
    await act(async () => { resolveStatus(stopped) })
    expect(screen.getByTitle('Container browser')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Launch browser/ })).not.toBeInTheDocument()
    expect(screen.getByTestId('browser-state')).toHaveTextContent('running')
  })

  it('ignores a reply for the previous session after the session changes', async () => {
    const pending: Record<string, (s: CodeBrowserStatus) => void> = {}
    const api = {
      start: vi.fn(),
      status: vi.fn().mockImplementation((id: string) => new Promise<CodeBrowserStatus>(r => { pending[id] = r })),
    }
    const { rerender } = render(<BrowserPane sessionId="s1" visible api={api} />)
    rerender(<BrowserPane sessionId="s2" visible api={api} />)
    await waitFor(() => expect(api.status).toHaveBeenCalledWith('s2'))
    await act(async () => { pending.s1(ready) })
    expect(screen.queryByTitle('Container browser')).not.toBeInTheDocument()
    await act(async () => { pending.s2(stopped) })
    expect(screen.getByText('Browser not running')).toBeInTheDocument()
  })

  it('shows a persistent status error instead of looking not started', async () => {
    const api = { start: vi.fn(), status: vi.fn().mockRejectedValue(new CodeApiError('forbidden', 403)) }
    render(<BrowserPane sessionId="s1" visible api={api} />)
    expect(await screen.findByTestId('browser-status-error')).toHaveTextContent("You can't view this browser")
    expect(screen.queryByText('Browser not running')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Launch browser/ })).not.toBeInTheDocument()
    expect(screen.getByTestId('browser-state')).toHaveTextContent('unavailable')
  })

  it('keeps the last state on a transient status error', async () => {
    const api = { start: vi.fn(), status: vi.fn().mockRejectedValue(new TypeError('Failed to fetch')) }
    render(<BrowserPane sessionId="s1" visible api={api} />)
    await waitFor(() => expect(api.status).toHaveBeenCalled())
    expect(screen.queryByTestId('browser-status-error')).not.toBeInTheDocument()
    expect(screen.getByText('Browser not running')).toBeInTheDocument()
  })
})

describe('BrowserPane viewer resolver', () => {
  afterEach(() => { setBrowserViewerResolver(null) })

  /** A resolver whose answers the test settles one by one. */
  function pendingResolver() {
    const calls: Array<{ proxy: string; kind: string; resolve: (url: string) => void; reject: (err: Error) => void }> = []
    setBrowserViewerResolver((proxy, kind) => new Promise<string>((resolve, reject) => { calls.push({ proxy, kind, resolve, reject }) }))
    return calls
  }

  it('shows the resolving state, then the iframe with the resolved URL', async () => {
    const calls = pendingResolver()
    const api = { start: vi.fn(), status: vi.fn().mockResolvedValue(ready) }
    render(<BrowserPane sessionId="s1" visible api={api} />)
    expect(await screen.findByTestId('browser-resolving')).toHaveTextContent('Connecting to the browser')
    expect(screen.queryByTitle('Container browser')).not.toBeInTheDocument()
    expect(calls[0].proxy).toBe('/api/browser/vnc/s1/')
    await act(async () => { calls[0].resolve('http://127.0.0.1:4321/local/v1/vnc/t1/') })
    expect(screen.getByTitle('Container browser').getAttribute('src')).toBe('http://127.0.0.1:4321/local/v1/vnc/t1/')
  })

  it('shows a resolver failure with Reconnect, which resolves again', async () => {
    const calls = pendingResolver()
    const api = { start: vi.fn(), status: vi.fn().mockResolvedValue(ready) }
    render(<BrowserPane sessionId="s1" visible api={api} />)
    await waitFor(() => expect(calls).toHaveLength(1))
    await act(async () => { calls[0].reject(new Error('Sign in again to use Bots')) })
    expect(screen.getByTestId('browser-viewer-error')).toHaveTextContent("Couldn't connect to the browser: Sign in again to use Bots")
    expect(screen.queryByTitle('Container browser')).not.toBeInTheDocument()
    expect(screen.queryByRole('link', { name: /Pop out/ })).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /Reconnect/ }))
    expect(calls).toHaveLength(2)
    expect(screen.getByTestId('browser-resolving')).toBeInTheDocument()
    await act(async () => { calls[1].resolve('http://127.0.0.1:4321/local/v1/vnc/t2/') })
    expect(screen.getByTitle('Container browser').getAttribute('src')).toBe('http://127.0.0.1:4321/local/v1/vnc/t2/')
  })

  it('Reconnect drops the old URL before loading the new one', async () => {
    const calls = pendingResolver()
    const api = { start: vi.fn(), status: vi.fn().mockResolvedValue(ready) }
    render(<BrowserPane sessionId="s1" visible api={api} />)
    await waitFor(() => expect(calls).toHaveLength(1))
    await act(async () => { calls[0].resolve('http://e/local/v1/vnc/old/') })
    const first = screen.getByTitle('Container browser')
    await userEvent.click(screen.getByRole('button', { name: /Reconnect/ }))
    // The old URL is not reloaded: no iframe until the new ticket arrives.
    expect(screen.queryByTitle('Container browser')).not.toBeInTheDocument()
    expect(screen.getByTestId('browser-resolving')).toBeInTheDocument()
    await act(async () => { calls[1].resolve('http://e/local/v1/vnc/new/') })
    const second = screen.getByTitle('Container browser')
    expect(second.getAttribute('src')).toBe('http://e/local/v1/vnc/new/')
    expect(second).not.toBe(first)
  })

  it('ignores a resolution for a previous proxy URL', async () => {
    const calls = pendingResolver()
    const other = { ...ready, proxy_url: '/api/browser/vnc/s2/' }
    const status = vi.fn().mockResolvedValue(ready)
    const api = { start: vi.fn(), status }
    const { rerender } = render(<BrowserPane sessionId="s1" visible api={api} />)
    await waitFor(() => expect(calls).toHaveLength(1))
    // The browser restarts behind a new proxy URL before the first answer.
    status.mockResolvedValue(other)
    rerender(<BrowserPane sessionId="s2" visible api={api} />)
    await waitFor(() => expect(calls.map(c => c.proxy)).toContain('/api/browser/vnc/s2/'))
    await act(async () => { calls[0].resolve('http://e/local/v1/vnc/stale/') })
    expect(screen.queryByTitle('Container browser')).not.toBeInTheDocument()
    const fresh = calls.find(c => c.proxy === '/api/browser/vnc/s2/')!
    await act(async () => { fresh.resolve('http://e/local/v1/vnc/fresh/') })
    expect(screen.getByTitle('Container browser').getAttribute('src')).toBe('http://e/local/v1/vnc/fresh/')
  })

  it('passes the Bot kind by default and the given viewerKind otherwise', async () => {
    const calls = pendingResolver()
    const api = { start: vi.fn(), status: vi.fn().mockResolvedValue(ready) }
    const { unmount } = render(<BrowserPane sessionId="s1" visible api={api} />)
    await waitFor(() => expect(calls).toHaveLength(1))
    expect(calls[0].kind).toBe('bot')
    unmount()
    render(<BrowserPane sessionId="s1" visible api={api} viewerKind={BrowserViewerKind.Code} />)
    await waitFor(() => expect(calls).toHaveLength(2))
    expect(calls[1].kind).toBe('code')
  })
})
