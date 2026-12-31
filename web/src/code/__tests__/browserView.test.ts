import { afterEach, describe, expect, it, vi } from 'vitest'

import { resolveBrowserViewerUrl, setBrowserViewerResolver, viewerUrlFor } from '../browserView'

describe('resolveBrowserViewerUrl', () => {
  afterEach(() => { setBrowserViewerResolver(null) })

  it('defaults to the same-host viewer URL', async () => {
    expect(await resolveBrowserViewerUrl('/api/browser/vnc/s1/')).toBe(viewerUrlFor('/api/browser/vnc/s1/'))
  })

  it('uses a custom resolver, with the proxy URL', async () => {
    const r = vi.fn().mockResolvedValue('http://127.0.0.1:4321/local/v1/vnc/t1/#resize=scale')
    setBrowserViewerResolver(r)
    expect(await resolveBrowserViewerUrl('/api/browser/vnc/s1/')).toBe('http://127.0.0.1:4321/local/v1/vnc/t1/#resize=scale')
    expect(r).toHaveBeenCalledWith('/api/browser/vnc/s1/')
  })

  it('falls back to the default when the resolver rejects', async () => {
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {})
    setBrowserViewerResolver(() => Promise.reject(new Error('no engine')))
    expect(await resolveBrowserViewerUrl('/api/browser/vnc/s1/')).toBe(viewerUrlFor('/api/browser/vnc/s1/'))
    warn.mockRestore()
  })

  it('null restores the default', async () => {
    setBrowserViewerResolver(() => Promise.resolve('x'))
    setBrowserViewerResolver(null)
    expect(await resolveBrowserViewerUrl('/api/browser/vnc/s1/')).toBe(viewerUrlFor('/api/browser/vnc/s1/'))
  })
})
