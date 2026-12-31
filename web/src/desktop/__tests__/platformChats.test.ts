import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const engine = vi.hoisted(() => ({ engineFetch: vi.fn() }))
vi.mock('../localEngine', async importOriginal => {
  const actual = await importOriginal<typeof import('../localEngine')>()
  return { ...actual, engineFetch: engine.engineFetch }
})

import { EngineError } from '../localEngine'
import { deletePlatformChat, listPlatformChats } from '../platformChats'
import { PLATFORM_EXPIRED_EVENT, PlatformExpiredError } from '../remotePlatform'

function json(body: unknown): Response {
  return new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })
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

  it('deletes a chat', async () => {
    engine.engineFetch.mockResolvedValue(json({}))
    await deletePlatformChat('s 1')
    expect(engine.engineFetch).toHaveBeenCalledWith('/local/v1/remote/sessions/s%201', { method: 'DELETE' })
  })

  it('an expired sign-in on the list reports PlatformExpiredError and fires the event', async () => {
    engine.engineFetch.mockRejectedValue(new EngineError(401, 'expired', { code: 'platform_expired', error: 'expired' }))
    await expect(listPlatformChats()).rejects.toBeInstanceOf(PlatformExpiredError)
    expect(expired).toBe(1)
  })
})


