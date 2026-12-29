import { act, renderHook } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const engine = vi.hoisted(() => ({ listSessions: vi.fn(), renameSession: vi.fn(), deleteSession: vi.fn() }))
vi.mock('../localEngine', async orig => ({ ...(await orig<typeof import('../localEngine')>()), ...engine }))
vi.mock('@tauri-apps/api/core', () => ({ invoke: vi.fn() }))
vi.mock('@tauri-apps/plugin-dialog', () => ({ open: vi.fn() }))

import type { LocalSession, Repository } from '../localEngine'
import useLocalSessions from '../useLocalSessions'

const repo: Repository = { id: 'r1', name: 'anvil', path: '/a', branch: 'main', remote: '', isGit: true, missing: false, addedAt: '' }
const repos = [repo]
const noop = () => {}
const s = (id: string, title: string): LocalSession => ({ id, title, updatedAt: '2020-01-01T00:00:00Z', messageCount: 1, working: false, readOnly: false })

function deferred<T>() {
  let resolve: (v: T) => void = () => {}
  const promise = new Promise<T>(r => { resolve = r })
  return { promise, resolve }
}

beforeEach(() => { Object.values(engine).forEach(f => f.mockReset()) })

describe('useLocalSessions', () => {
  it('a poll started before a delete does not resurrect the deleted row', async () => {
    engine.listSessions.mockResolvedValue([s('a', 'A'), s('b', 'B')])
    const { result } = renderHook(() => useLocalSessions(repos, noop))
    await act(async () => { await result.current.refresh() })
    const stale = deferred<LocalSession[]>()
    engine.listSessions.mockReturnValueOnce(stale.promise)
    engine.deleteSession.mockResolvedValue(undefined)
    let poll: Promise<void> = Promise.resolve()
    act(() => { poll = result.current.refresh() })
    await act(async () => { await result.current.remove('r1', 'a') })
    await act(async () => { stale.resolve([s('a', 'A'), s('b', 'B')]); await poll })
    expect(result.current.byRepo.r1.map(x => x.id)).toEqual(['b'])
  })

  it('a poll started before a rename does not revert the title', async () => {
    engine.listSessions.mockResolvedValue([s('a', 'Old')])
    const { result } = renderHook(() => useLocalSessions(repos, noop))
    await act(async () => { await result.current.refresh() })
    const stale = deferred<LocalSession[]>()
    engine.listSessions.mockReturnValueOnce(stale.promise)
    engine.renameSession.mockResolvedValue({ id: 'a', title: 'New' })
    let poll: Promise<void> = Promise.resolve()
    act(() => { poll = result.current.refresh() })
    await act(async () => { await result.current.rename('r1', 'a', 'New') })
    await act(async () => { stale.resolve([s('a', 'Old')]); await poll })
    expect(result.current.byRepo.r1[0].title).toBe('New')
  })
})
