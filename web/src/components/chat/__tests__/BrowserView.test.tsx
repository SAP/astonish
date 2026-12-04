import { fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import BrowserView from '../BrowserView'

const data = {
  vncProxyUrl: '/api/browser/vnc/session/?token=secret&path=api/browser/vnc/session/websockify#resize=remote',
  pageUrl: 'https://example.com', pageTitle: 'Example', reason: 'Shared browser',
}

describe('BrowserView fit-to-panel', () => {
  let resize: () => void
  const disconnect = vi.fn()
  beforeEach(() => {
    vi.stubGlobal('ResizeObserver', class {
      constructor(callback: () => void) { resize = callback }
      observe() {}
      disconnect = disconnect
    })
  })
  afterEach(() => vi.unstubAllGlobals())
  it.each([false, true])('uses client scaling with fillHeight=%s without altering the token or WebSocket path', (fillHeight) => {
    const { unmount } = render(<BrowserView data={data} theme="dark" onDone={() => {}} fillHeight={fillHeight} />)
    const iframe = screen.getByTitle('Browser View') as HTMLIFrameElement
    const url = new URL(iframe.src)
    expect(new URLSearchParams(url.hash.slice(1)).get('resize')).toBe('scale')
    expect(url.searchParams.get('token')).toBe('secret')
    expect(url.searchParams.get('path')).toBe('api/browser/vnc/session/websockify')
    const post = vi.spyOn(iframe.contentWindow!, 'postMessage')
    fireEvent.load(iframe)
    expect(post).toHaveBeenCalledWith({ action: 'resize', value: 'scale' }, window.location.origin)
    fireEvent.click(screen.getByTitle('Fullscreen'))
    expect(new URL(iframe.src).hash).toContain('resize=scale')
    expect(post).toHaveBeenCalledTimes(2)
    resize()
    expect(post).toHaveBeenCalledTimes(3)
    expect(screen.getByTitle('Open in new tab')).toHaveAttribute('href', iframe.src)
    unmount()
    expect(disconnect).toHaveBeenCalled()
  })
})
