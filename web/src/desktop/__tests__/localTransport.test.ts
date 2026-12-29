import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const invokeMock = vi.fn()
vi.mock('@tauri-apps/api/core', () => ({ invoke: (...args: unknown[]) => invokeMock(...args) }))
vi.mock('@tauri-apps/api/event', () => ({ listen: vi.fn() }))
vi.mock('@tauri-apps/plugin-dialog', () => ({ open: vi.fn(), ask: vi.fn() }))

import { resetEngineInfo } from '../localEngine'
import { makeLocalTransport, READ_ONLY_TEXT } from '../localTransport'

function sse(frames: Array<[string, unknown]>): Response {
  const text = frames.map(([e, d]) => `event: ${e}\ndata: ${JSON.stringify(d)}\n\n`).join('')
  return new Response(text, { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
}

function json(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
}

/** Runs a transport stream to completion and returns its callbacks' record. */
function run(start: (cb: { onEvent: (t: string, d: Record<string, unknown>) => void; onError: (e: Error) => void; onDone: () => void }) => void) {
  return new Promise<{ events: Array<[string, unknown]>; error: Error | null }>(resolve => {
    const events: Array<[string, unknown]> = []
    start({
      onEvent: (t, d) => events.push([t, d]),
      onError: e => resolve({ events, error: e }),
      onDone: () => resolve({ events, error: null }),
    })
  })
}

describe('makeLocalTransport', () => {
  let fetchMock: ReturnType<typeof vi.fn>
  beforeEach(() => {
    resetEngineInfo()
    ;(window as unknown as Record<string, unknown>).__TAURI_INTERNALS__ = {}
    invokeMock.mockResolvedValue({ baseUrl: 'http://127.0.0.1:1', token: 'tok' })
    fetchMock = vi.fn()
    vi.stubGlobal('fetch', fetchMock)
  })
  afterEach(() => {
    delete (window as unknown as Record<string, unknown>).__TAURI_INTERNALS__
    vi.unstubAllGlobals()
  })

  it('posts the turn flags and dispatches SSE frames in order', async () => {
    fetchMock.mockResolvedValue(sse([['text', { text: 'Hel' }], ['tool_call', { name: 'write_file' }], ['done', {}]]))
    const t = makeLocalTransport('r 1')
    const res = await run(cb => t.connect({ sessionId: 's/1', message: 'hi', graphPlanMode: true, autoApprove: true, ...cb }))
    expect(res.error).toBeNull()
    expect(res.events.map(e => e[0])).toEqual(['text', 'tool_call', 'done'])
    expect(res.events[0][1]).toEqual({ text: 'Hel' })
    const [url, init] = fetchMock.mock.calls[0]
    expect(url).toBe('http://127.0.0.1:1/local/v1/repositories/r%201/sessions/s%2F1/turn')
    expect(init.method).toBe('POST')
    expect(JSON.parse(init.body)).toEqual({ message: 'hi', graphPlanMode: true, approvedPlanExecution: false, autoApprove: true })
    expect(new Headers(init.headers).get('Authorization')).toBe('Bearer tok')
  })

  it('sends pasted images with the turn', async () => {
    fetchMock.mockResolvedValue(sse([['done', {}]]))
    const t = makeLocalTransport('r1')
    const img = { filename: 'image-1.png', mimeType: 'image/png', data: 'aGk=' }
    await run(cb => t.connect({ sessionId: 's1', message: '', attachments: [img], ...cb }))
    expect(JSON.parse(fetchMock.mock.calls[0][1].body).attachments).toEqual([img])
  })

  it('maps 423 to the read-only text', async () => {
    fetchMock.mockResolvedValue(json(423, { error: 'read_only' }))
    const t = makeLocalTransport('r1')
    const res = await run(cb => t.connect({ sessionId: 's1', message: 'hi', ...cb }))
    expect(res.error?.message).toBe(READ_ONLY_TEXT)
  })

  it('attach: 204 ends with done and no events', async () => {
    fetchMock.mockResolvedValue(new Response(null, { status: 204 }))
    const t = makeLocalTransport('r1')
    const res = await run(cb => t.attach({ sessionId: 's1', ...cb }))
    expect(res).toEqual({ events: [], error: null })
    expect(fetchMock.mock.calls[0][0]).toBe('http://127.0.0.1:1/local/v1/repositories/r1/sessions/s1/stream')
  })

  it('history returns messages; status and stop hit the session routes', async () => {
    const t = makeLocalTransport('r1')
    fetchMock.mockResolvedValueOnce(json(200, { messages: [{ type: 'user', content: 'hi' }] }))
    await expect(t.history('s1', 'astonish_code')).resolves.toEqual([{ type: 'user', content: 'hi' }])
    fetchMock.mockResolvedValueOnce(json(200, { running: true }))
    await expect(t.status('s1')).resolves.toEqual({ running: true })
    fetchMock.mockResolvedValueOnce(json(200, {}))
    await t.stop('s1')
    expect(fetchMock.mock.calls[2][0]).toBe('http://127.0.0.1:1/local/v1/repositories/r1/sessions/s1/stop')
    expect(fetchMock.mock.calls[2][1].method).toBe('POST')
  })
})
