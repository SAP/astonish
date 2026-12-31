import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const engine = vi.hoisted(() => ({ engineFetch: vi.fn() }))
vi.mock('../localEngine', async importOriginal => {
  const actual = await importOriginal<typeof import('../localEngine')>()
  return { ...actual, engineFetch: engine.engineFetch }
})

import { EngineError } from '../localEngine'
import { deletePlatformChat, listPlatformChats, makePlatformTransport, platformChatHistory } from '../platformChats'
import { PLATFORM_EXPIRED_EVENT, PlatformExpiredError } from '../remotePlatform'

function json(body: unknown): Response {
  return new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })
}

function sse(text: string): Response {
  const enc = new TextEncoder()
  return new Response(new ReadableStream<Uint8Array>({ start(c) { c.enqueue(enc.encode(text)); c.close() } }), { status: 200 })
}

let expired = 0
const onExpired = () => { expired++ }
beforeEach(() => { engine.engineFetch.mockReset(); expired = 0; window.addEventListener(PLATFORM_EXPIRED_EVENT, onExpired) })
afterEach(() => window.removeEventListener(PLATFORM_EXPIRED_EVENT, onExpired))

describe('platform chat API', () => {
  it('lists chats, normalized', async () => {
    engine.engineFetch.mockResolvedValue(json([
      { id: 's1', title: 'Hello', updatedAt: 'u', createdAt: 'c', messageCount: 2 },
      { id: 's2' },
      { title: 'no id' },
      null,
    ]))
    expect(await listPlatformChats()).toEqual([
      { id: 's1', title: 'Hello', updatedAt: 'u', createdAt: 'c', messageCount: 2 },
      { id: 's2', title: '', updatedAt: '', createdAt: '', messageCount: 0 },
    ])
    expect(engine.engineFetch).toHaveBeenCalledWith('/local/v1/remote/sessions', {})
  })

  it('a non-array list answer is no chats', async () => {
    engine.engineFetch.mockResolvedValue(json({ error: 'x' }))
    expect(await listPlatformChats()).toEqual([])
  })

  it('deletes and reads history with the Studio app name', async () => {
    engine.engineFetch.mockResolvedValue(json({}))
    await deletePlatformChat('s 1')
    expect(engine.engineFetch).toHaveBeenCalledWith('/local/v1/remote/sessions/s%201', { method: 'DELETE' })
    engine.engineFetch.mockResolvedValue(json({ messages: [{ type: 'user', content: 'hi' }] }))
    expect(await platformChatHistory('s1')).toEqual([{ type: 'user', content: 'hi' }])
    expect(engine.engineFetch).toHaveBeenLastCalledWith('/local/v1/remote/sessions/s1?app=astonish', {})
    engine.engineFetch.mockResolvedValue(json({}))
    expect(await platformChatHistory('s1')).toEqual([])
  })
})

describe('makePlatformTransport', () => {
  it('connect posts a Studio turn without plan flags and delivers frames in order', async () => {
    engine.engineFetch.mockResolvedValue(sse('event: session\ndata: {"sessionId":"c1","isNew":true}\n\nevent: text\ndata: {"text":"po"}\n\nevent: text\ndata: {"text":"ng"}\n\nevent: done\ndata: {"done":true}\n\n'))
    const events: Array<[string, Record<string, unknown>]> = []
    await new Promise<void>(resolve => {
      makePlatformTransport().connect({
        sessionId: '', message: 'hi', autoApprove: true, graphPlanMode: true, planMode: true, approvedPlanExecution: true, attachments: [],
        onEvent: (t, d) => events.push([t, d]), onDone: resolve,
      })
    })
    const [path, init] = engine.engineFetch.mock.calls[0]
    expect(path).toBe('/local/v1/remote/chat')
    expect(init.method).toBe('POST')
    expect(JSON.parse(init.body)).toEqual({ sessionId: '', message: 'hi', appName: 'astonish', autoApprove: true })
    expect(events).toEqual([
      ['session', { sessionId: 'c1', isNew: true }], ['text', { text: 'po' }], ['text', { text: 'ng' }], ['done', { done: true }],
    ])
  })

  it('connect sends attachments when present; bad frame data becomes {}', async () => {
    engine.engineFetch.mockResolvedValue(sse('event: text\ndata: not json\n\n'))
    const events: Array<[string, Record<string, unknown>]> = []
    const att = [{ filename: 'a.png', mimeType: 'image/png', data: 'AAAA' }]
    await new Promise<void>(resolve => {
      makePlatformTransport().connect({ sessionId: 's1', message: '', attachments: att, onEvent: (t, d) => events.push([t, d]), onDone: resolve })
    })
    expect(JSON.parse(engine.engineFetch.mock.calls[0][1].body)).toEqual({ sessionId: 's1', message: '', appName: 'astonish', autoApprove: false, attachments: att })
    expect(events).toEqual([['text', {}]])
  })

  it('attach, status, stop and history use the session routes', async () => {
    const t = makePlatformTransport()
    engine.engineFetch.mockResolvedValue(sse(''))
    await new Promise<void>(resolve => { t.attach({ sessionId: 's 1', onEvent: () => {}, onDone: resolve }) })
    expect(engine.engineFetch.mock.calls[0][0]).toBe('/local/v1/remote/sessions/s%201/stream')
    engine.engineFetch.mockResolvedValue(json({ running: true }))
    expect(await t.status('s1')).toEqual({ running: true })
    expect(engine.engineFetch).toHaveBeenLastCalledWith('/local/v1/remote/sessions/s1/status', {})
    engine.engineFetch.mockResolvedValue(json({}))
    expect(await t.status('s1')).toEqual({ running: false })
    engine.engineFetch.mockResolvedValue(json({}))
    await t.stop('s1')
    expect(engine.engineFetch).toHaveBeenLastCalledWith('/local/v1/remote/sessions/s1/stop', { method: 'POST' })
    engine.engineFetch.mockRejectedValue(new EngineError(502, 'down'))
    await expect(t.stop('s1')).resolves.toBeUndefined()
    engine.engineFetch.mockResolvedValue(json({ messages: [{ type: 'agent', content: 'x' }] }))
    expect(await t.history('s1', 'astonish')).toEqual([{ type: 'agent', content: 'x' }])
  })

  it('an expired sign-in on connect reports PlatformExpiredError and fires the event', async () => {
    engine.engineFetch.mockRejectedValue(new EngineError(401, 'expired', { code: 'platform_expired' }))
    const err = await new Promise<Error>(resolve => {
      makePlatformTransport().connect({ sessionId: 's1', message: 'hi', onEvent: () => {}, onError: resolve })
    })
    expect(err).toBeInstanceOf(PlatformExpiredError)
    expect(expired).toBe(1)
  })
})
