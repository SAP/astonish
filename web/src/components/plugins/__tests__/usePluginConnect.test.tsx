import { act, renderHook } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { usePluginConnect, type ConnectOutcome } from '../usePluginConnect'

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

interface FakePopup {
  closed: boolean
  location: { href: string }
  close: () => void
}

function fakePopup(): FakePopup {
  const w: FakePopup = { closed: false, location: { href: '' }, close: () => { w.closed = true } }
  return w
}

const relay = (data: Record<string, unknown>, origin = window.location.origin) =>
  window.dispatchEvent(new MessageEvent('message', { data: { type: 'astonish-plugin-oauth', code: '', error: '', error_description: '', ...data }, origin }))

describe('usePluginConnect', () => {
  const originalFetch = globalThis.fetch
  const originalOpen = window.open
  let calls: { url: string; method: string; body?: string }[] = []
  let startStatus = 200
  let popup: FakePopup

  beforeEach(() => {
    calls = []
    startStatus = 200
    popup = fakePopup()
    window.open = vi.fn(() => popup as unknown as Window) as typeof window.open
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
      calls.push({ url, method: init?.method?.toUpperCase() ?? 'GET', body: typeof init?.body === 'string' ? init.body : undefined })
      if (url.endsWith('/oauth/start')) {
        if (startStatus === 409) {
          return json({ error: "Sign-in isn't configured for this plugin. Ask your administrator.", code: 'oauth_client_required' }, 409)
        }
        return json({ authorize_url: 'https://idp.example/authorize?x=1', state: 'st-1', server: 'linear' })
      }
      if (url.endsWith('/oauth/complete')) return json({ key: 'linear@x', state: 'enabled', sign_in: [] })
      return json({})
    }) as typeof fetch
  })

  afterEach(() => {
    globalThis.fetch = originalFetch
    window.open = originalOpen
    vi.useRealTimers()
  })

  const flush = async () => {
    await act(async () => {
      await new Promise(r => setTimeout(r, 0))
    })
  }

  it('opens the popup on the provider page and completes with the relayed code', async () => {
    const { result } = renderHook(() => usePluginConnect())
    let outcome: Promise<ConnectOutcome> = Promise.resolve('error')
    act(() => {
      outcome = result.current.connect('linear@x', ['linear'])
    })
    expect(window.open).toHaveBeenCalledWith('', 'astonish-plugin-oauth', 'popup,width=520,height=720')
    await vi.waitFor(() => expect(popup.location.href).toBe('https://idp.example/authorize?x=1'))
    const start = calls.find(c => c.url.endsWith('/oauth/start'))
    expect(start?.url).toContain(encodeURIComponent('linear@x'))
    expect(JSON.parse(start?.body ?? '{}')).toEqual({ server: 'linear' })

    // A relay for another attempt is ignored.
    act(() => relay({ state: 'other', code: 'nope' }))
    act(() => relay({ state: 'st-1', code: 'the-code' }))
    await act(async () => {
      expect(await outcome).toBe('connected')
    })
    const complete = calls.find(c => c.url.endsWith('/oauth/complete'))
    expect(JSON.parse(complete?.body ?? '{}')).toEqual({ state: 'st-1', code: 'the-code' })
    expect(popup.closed).toBe(true)
    expect(result.current.connecting).toBe(false)
  })

  it('resolves cancelled when the popup is closed', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    const { result } = renderHook(() => usePluginConnect())
    let outcome: Promise<ConnectOutcome> = Promise.resolve('error')
    act(() => {
      outcome = result.current.connect('linear@x', ['linear'])
    })
    await vi.waitFor(() => expect(popup.location.href).not.toBe(''))
    popup.closed = true
    await act(async () => {
      vi.advanceTimersByTime(600)
    })
    await act(async () => {
      expect(await outcome).toBe('cancelled')
    })
    expect(calls.some(c => c.url.endsWith('/oauth/complete'))).toBe(false)
  })

  it('resolves unavailable on 409 and closes the popup', async () => {
    startStatus = 409
    const { result } = renderHook(() => usePluginConnect())
    let outcome: ConnectOutcome = 'error'
    await act(async () => {
      outcome = await result.current.connect('linear@x', ['linear'])
    })
    expect(outcome).toBe('unavailable')
    expect(popup.closed).toBe(true)
    expect(result.current.unavailable).toEqual(['linear'])
  })

  it('ignores messages from another origin', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    const { result } = renderHook(() => usePluginConnect())
    let outcome: Promise<ConnectOutcome> = Promise.resolve('error')
    let settled = false
    act(() => {
      outcome = result.current.connect('linear@x', ['linear'])
      void outcome.then(() => { settled = true })
    })
    await vi.waitFor(() => expect(popup.location.href).not.toBe(''))
    act(() => relay({ state: 'st-1', code: 'evil' }, 'https://evil.example'))
    await flush()
    expect(settled).toBe(false)
    expect(calls.some(c => c.url.endsWith('/oauth/complete'))).toBe(false)
    popup.closed = true
    await act(async () => {
      vi.advanceTimersByTime(600)
    })
    await act(async () => {
      expect(await outcome).toBe('cancelled')
    })
  })

  it('reports a blocked popup', async () => {
    window.open = vi.fn(() => null) as typeof window.open
    const { result } = renderHook(() => usePluginConnect())
    let outcome: ConnectOutcome = 'connected'
    await act(async () => {
      outcome = await result.current.connect('linear@x', ['linear'])
    })
    expect(outcome).toBe('error')
    expect(result.current.error).toBe('Allow pop-ups to connect this plugin.')
    expect(calls.length).toBe(0)
  })

  it('surfaces the provider error description', async () => {
    const { result } = renderHook(() => usePluginConnect())
    let outcome: Promise<ConnectOutcome> = Promise.resolve('connected')
    act(() => {
      outcome = result.current.connect('linear@x', ['linear'])
    })
    await vi.waitFor(() => expect(popup.location.href).not.toBe(''))
    act(() => relay({ state: 'st-1', error: 'access_denied', error_description: 'User denied access' }))
    await act(async () => {
      expect(await outcome).toBe('error')
    })
    expect(result.current.error).toBe('User denied access')
  })
})
