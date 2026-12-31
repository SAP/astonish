import { afterEach, describe, expect, it, vi } from 'vitest'
import { DEFAULT_APP_SANDBOX_URL, resolveAppSandboxUrl, setAppSandboxResolver } from '../appSandbox'

describe('appSandbox', () => {
  afterEach(() => {
    setAppSandboxResolver(null)
    vi.restoreAllMocks()
  })

  it('resolves the web sandbox route by default', async () => {
    expect(DEFAULT_APP_SANDBOX_URL).toBe('/api/app-preview/sandbox-full')
    expect(await resolveAppSandboxUrl()).toBe('/api/app-preview/sandbox-full')
  })

  it('uses a custom resolver on every call', async () => {
    let base = 'http://127.0.0.1:1111'
    setAppSandboxResolver(async () => `${base}/sandbox`)
    expect(await resolveAppSandboxUrl()).toBe('http://127.0.0.1:1111/sandbox')
    base = 'http://127.0.0.1:2222'
    expect(await resolveAppSandboxUrl()).toBe('http://127.0.0.1:2222/sandbox')
  })

  it('falls back to the default when the resolver rejects', async () => {
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {})
    setAppSandboxResolver(() => Promise.reject(new Error('engine unavailable')))
    expect(await resolveAppSandboxUrl()).toBe('/api/app-preview/sandbox-full')
    expect(warn).toHaveBeenCalled()
  })

  it('null restores the default resolver', async () => {
    setAppSandboxResolver(async () => 'http://x/sandbox')
    setAppSandboxResolver(null)
    expect(await resolveAppSandboxUrl()).toBe('/api/app-preview/sandbox-full')
  })
})
