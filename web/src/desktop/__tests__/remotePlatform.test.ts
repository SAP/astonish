import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const engine = vi.hoisted(() => ({ engineFetch: vi.fn() }))
vi.mock('../localEngine', async importOriginal => {
  const actual = await importOriginal<typeof import('../localEngine')>()
  return { ...actual, engineFetch: engine.engineFetch }
})

import { setActiveTeam } from '@/api/teamContext'
import { EngineError } from '../localEngine'
import {
  PLATFORM_EXPIRED_EVENT, PlatformExpiredError, RemoteErrorCode, remoteFetch, remoteJSON, remotePath, remoteStream,
} from '../remotePlatform'

function sseResponse(chunks: string[]): Response {
  const enc = new TextEncoder()
  const body = new ReadableStream<Uint8Array>({
    start(c) {
      chunks.forEach(ch => c.enqueue(enc.encode(ch)))
      c.close()
    },
  })
  return new Response(body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
}

let expiredEvents = 0
const onExpired = () => { expiredEvents++ }

beforeEach(() => {
  engine.engineFetch.mockReset()
  expiredEvents = 0
  window.addEventListener(PLATFORM_EXPIRED_EVENT, onExpired)
})
afterEach(() => window.removeEventListener(PLATFORM_EXPIRED_EVENT, onExpired))

describe('remotePath', () => {
  it('maps Studio paths onto the engine gateway, query kept', () => {
    expect(remotePath('sessions?app=x')).toBe('/local/v1/remote/sessions?app=x')
    expect(remotePath('/sessions/s1')).toBe('/local/v1/remote/sessions/s1')
  })
  it('refuses traversal and empty paths', () => {
    expect(() => remotePath('../platform')).toThrow()
    expect(() => remotePath('sessions/../../x')).toThrow()
    expect(() => remotePath('')).toThrow()
  })
})

describe('remoteFetch', () => {
  it('calls the engine gateway', async () => {
    engine.engineFetch.mockResolvedValue(new Response(JSON.stringify([{ id: 's1' }]), { status: 200 }))
    expect(await remoteJSON('sessions?app=x')).toEqual([{ id: 's1' }])
    expect(engine.engineFetch).toHaveBeenCalledWith('/local/v1/remote/sessions?app=x', {})
    expect(expiredEvents).toBe(0)
  })

  it('a platform_expired 401 fires the expired event and throws PlatformExpiredError', async () => {
    engine.engineFetch.mockRejectedValue(new EngineError(401, 'expired', { code: RemoteErrorCode.Expired }))
    await expect(remoteFetch('sessions')).rejects.toBeInstanceOf(PlatformExpiredError)
    expect(expiredEvents).toBe(1)
  })

  it('other errors are rethrown without the event', async () => {
    const notConnected = new EngineError(409, 'not connected', { code: RemoteErrorCode.NotConnected })
    engine.engineFetch.mockRejectedValueOnce(notConnected)
    await expect(remoteFetch('sessions')).rejects.toBe(notConnected)
    const plain401 = new EngineError(401, 'unauthorized', {})
    engine.engineFetch.mockRejectedValueOnce(plain401)
    await expect(remoteFetch('sessions')).rejects.toBe(plain401)
    expect(expiredEvents).toBe(0)
  })
})

describe('remoteStream', () => {
  it('delivers SSE frames in order, then onDone', async () => {
    engine.engineFetch.mockResolvedValue(sseResponse(['event: text\ndata: {"n":1}\n\n', 'event: text\nda', 'ta: {"n":2}\n\nevent: done\ndata: {}\n\n']))
    const frames: string[] = []
    const onError = vi.fn()
    await new Promise<void>(resolve => {
      remoteStream('chat', { method: 'POST', body: '{}' }, f => frames.push(`${f.event}:${f.data}`), resolve, onError)
    })
    expect(frames).toEqual(['text:{"n":1}', 'text:{"n":2}', 'done:{}'])
    expect(onError).not.toHaveBeenCalled()
    expect(engine.engineFetch.mock.calls[0][0]).toBe('/local/v1/remote/chat')
    expect(engine.engineFetch.mock.calls[0][1].method).toBe('POST')
  })

  it('abort calls onDone, not onError', async () => {
    engine.engineFetch.mockImplementation((_p: string, init: RequestInit) => new Promise((_r, reject) => {
      init.signal?.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')))
    }))
    const onError = vi.fn()
    const done = new Promise<void>(resolve => {
      const c = remoteStream('sessions/s1/stream', {}, () => {}, resolve, onError)
      c.abort()
    })
    await done
    expect(onError).not.toHaveBeenCalled()
  })

  it('an expired stream reports PlatformExpiredError', async () => {
    engine.engineFetch.mockRejectedValue(new EngineError(401, 'expired', { code: RemoteErrorCode.Expired }))
    const err = await new Promise<Error>(resolve => { remoteStream('chat', {}, () => {}, undefined, resolve) })
    expect(err).toBeInstanceOf(PlatformExpiredError)
    expect(expiredEvents).toBe(1)
  })
})

describe('remoteFetch team', () => {
  afterEach(() => setActiveTeam(null))

  it('sends the active team; a caller-set team wins; none without one', async () => {
    engine.engineFetch.mockResolvedValue(new Response('[]'))
    await remoteFetch('sessions')
    expect(new Headers(engine.engineFetch.mock.calls[0][1].headers).has('X-Astonish-Team')).toBe(false)
    setActiveTeam('research')
    await remoteFetch('sessions')
    expect(new Headers(engine.engineFetch.mock.calls[1][1].headers).get('X-Astonish-Team')).toBe('research')
    await remoteFetch('sessions', { headers: { 'X-Astonish-Team': 'core' } })
    expect(new Headers(engine.engineFetch.mock.calls[2][1].headers).get('X-Astonish-Team')).toBe('core')
  })
})
