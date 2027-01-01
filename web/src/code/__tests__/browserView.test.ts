import { afterEach, describe, expect, it, vi } from 'vitest'

import { BrowserViewerKind, resolveBrowserViewerUrl, setBrowserViewerResolver, viewerUrlFor } from '../browserView'

describe('resolveBrowserViewerUrl', () => {
  afterEach(() => { setBrowserViewerResolver(null) })

  it('defaults to the same-host viewer URL', async () => {
    expect(await resolveBrowserViewerUrl('/api/browser/vnc/s1/')).toBe(viewerUrlFor('/api/browser/vnc/s1/'))
  })

  it('uses a custom resolver, with the proxy URL', async () => {
    const r = vi.fn().mockResolvedValue('http://127.0.0.1:4321/local/v1/vnc/t1/#resize=scale')
    setBrowserViewerResolver(r)
    expect(await resolveBrowserViewerUrl('/api/browser/vnc/s1/')).toBe('http://127.0.0.1:4321/local/v1/vnc/t1/#resize=scale')
    expect(r).toHaveBeenCalledWith('/api/browser/vnc/s1/', 'bot')
  })

  it('rejects when the custom resolver rejects (no same-host fallback)', async () => {
    setBrowserViewerResolver(() => Promise.reject(new Error('no engine')))
    await expect(resolveBrowserViewerUrl('/api/browser/vnc/s1/')).rejects.toThrow('no engine')
  })

  it('rejects when the custom resolver answers no URL', async () => {
    setBrowserViewerResolver(() => Promise.resolve(''))
    await expect(resolveBrowserViewerUrl('/api/browser/vnc/s1/')).rejects.toThrow('no viewer URL')
  })

  it('null restores the default', async () => {
    setBrowserViewerResolver(() => Promise.resolve('x'))
    setBrowserViewerResolver(null)
    expect(await resolveBrowserViewerUrl('/api/browser/vnc/s1/')).toBe(viewerUrlFor('/api/browser/vnc/s1/'))
  })

  it('passes the viewer kind, Bot by default', async () => {
    const r = vi.fn().mockResolvedValue('u')
    setBrowserViewerResolver(r)
    await resolveBrowserViewerUrl('/p/')
    await resolveBrowserViewerUrl('/p/', BrowserViewerKind.Code)
    expect(r.mock.calls).toEqual([['/p/', 'bot'], ['/p/', 'code']])
  })

  it('a one-argument resolver still works (the kind is optional to read)', async () => {
    setBrowserViewerResolver((proxyUrl: string) => Promise.resolve(`x${proxyUrl}`))
    expect(await resolveBrowserViewerUrl('/p/', BrowserViewerKind.Code)).toBe('x/p/')
  })

  it('the default ignores the kind', async () => {
    expect(await resolveBrowserViewerUrl('/api/browser/vnc/s1/', BrowserViewerKind.Code)).toBe(viewerUrlFor('/api/browser/vnc/s1/'))
  })
})
