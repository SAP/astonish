import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, renderHook, waitFor } from '@testing-library/react'

const listCodeSessions = vi.fn()
const listCodeProjects = vi.fn()
const createCodeSession = vi.fn()
const createProjectSession = vi.fn()
const getCodeSession = vi.fn()
vi.mock('@/api/code', async (orig) => ({
  ...(await orig<typeof import('@/api/code')>()),
  listCodeSessions: (...a: unknown[]) => listCodeSessions(...a),
  listCodeProjects: (...a: unknown[]) => listCodeProjects(...a),
  createCodeSession: (...a: unknown[]) => createCodeSession(...a),
  createProjectSession: (...a: unknown[]) => createProjectSession(...a),
  getCodeSession: (...a: unknown[]) => getCodeSession(...a),
}))

const patchSessionModel = vi.fn()
vi.mock('@/api/studioChat', async (orig) => ({
  ...(await orig<typeof import('@/api/studioChat')>()),
  patchSessionModel: (...a: unknown[]) => patchSessionModel(...a),
}))

import { CodeApiError, type CodeProject, type CodeSession } from '@/api/code'
import useCodeCloud, { POLL_MS } from '../useCodeCloud'
import { takePendingTurn } from '../pendingTurn'

const now = new Date().toISOString()
const session = (id: string, extra: Partial<CodeSession> = {}): CodeSession => ({ id, title: id, status: 'running', createdAt: now, updatedAt: now, ...extra })
const project = (id: string, name: string): CodeProject => ({
  id, name, slug: id, repoOwner: 'me', repoName: name, repoUrl: '', defaultBranch: 'main', private: true,
  currentEnv: 1, status: 'ready', steps: [], sessions: [], createdAt: now, updatedAt: now,
})

describe('useCodeCloud', () => {
  beforeEach(() => {
    for (const f of [listCodeSessions, listCodeProjects, createCodeSession, createProjectSession, getCodeSession]) f.mockReset()
    listCodeSessions.mockResolvedValue([session('s1')])
    listCodeProjects.mockResolvedValue([project('p1', 'Repo One')])
    getCodeSession.mockRejectedValue(new Error('not found'))
  })
  afterEach(() => { vi.useRealTimers() })

  it('loads sessions and projects on first render', async () => {
    const { result } = renderHook(() => useCodeCloud({ sessionId: '', onNavigate: vi.fn() }))
    expect(result.current.loading).toBe(true)
    await waitFor(() => expect(result.current.loading).toBe(false))
    await waitFor(() => expect(result.current.projectsLoading).toBe(false))
    expect(result.current.sessions.map(s => s.id)).toEqual(['s1'])
    expect(result.current.projects.map(p => p.id)).toEqual(['p1'])
    expect(result.current.listError).toBeNull()
  })

  it('reports a list error and retries', async () => {
    listCodeSessions.mockRejectedValueOnce(new Error('down'))
    const { result } = renderHook(() => useCodeCloud({ sessionId: '', onNavigate: vi.fn() }))
    await waitFor(() => expect(result.current.listError).toBe('down'))
    act(() => result.current.retryList())
    await waitFor(() => expect(result.current.listError).toBeNull())
    expect(result.current.sessions).toHaveLength(1)
  })

  it('start shows an optimistic row, then the created session, and navigates', async () => {
    let resolve!: (s: CodeSession) => void
    createCodeSession.mockReturnValue(new Promise<CodeSession>(r => { resolve = r }))
    const onNavigate = vi.fn()
    const { result } = renderHook(() => useCodeCloud({ sessionId: '', onNavigate }))
    await waitFor(() => expect(result.current.loading).toBe(false))
    let done!: Promise<void>
    act(() => { done = result.current.start({ text: 'Fix the bug', mode: 'normal', autoApprove: false }) })
    expect(result.current.starting).toBe(true)
    expect(result.current.sessions[0].id).toMatch(/^pending-/)
    expect(result.current.sessions[0].status).toBe('starting')
    await act(async () => { resolve(session('new1', { status: 'starting' })); await done })
    expect(result.current.starting).toBe(false)
    expect(result.current.sessions.map(s => s.id)).toEqual(['new1', 's1'])
    expect(onNavigate).toHaveBeenCalledWith('/code/s/new1')
    expect(takePendingTurn('new1')?.text).toBe('Fix the bug')
  })

  it('a model picked on the home is pinned on the new session for its mode', async () => {
    createCodeSession.mockResolvedValue(session('new9', { status: 'starting' }))
    patchSessionModel.mockReset().mockResolvedValue({})
    const { result } = renderHook(() => useCodeCloud({ sessionId: '', onNavigate: vi.fn() }))
    await waitFor(() => expect(result.current.loading).toBe(false))
    await act(async () => { await result.current.start({ text: 'Plan it', mode: 'plan', autoApprove: false, provider: 'anthropic', model: 'claude-4' }) })
    expect(patchSessionModel).toHaveBeenCalledWith('new9', 'anthropic', 'claude-4', 'plan')
    expect(takePendingTurn('new9')).toMatchObject({ text: 'Plan it', provider: 'anthropic', model: 'claude-4' })
  })

  it('a start without a pick does not patch the session model', async () => {
    createCodeSession.mockResolvedValue(session('new10', { status: 'starting' }))
    patchSessionModel.mockReset()
    const { result } = renderHook(() => useCodeCloud({ sessionId: '', onNavigate: vi.fn() }))
    await waitFor(() => expect(result.current.loading).toBe(false))
    await act(async () => { await result.current.start({ text: 'x', mode: 'normal', autoApprove: false }) })
    expect(patchSessionModel).not.toHaveBeenCalled()
  })

  it('a failed start removes the optimistic row and can be retried', async () => {
    createCodeSession.mockRejectedValueOnce(new Error('quota')).mockResolvedValueOnce(session('new2'))
    const onNavigate = vi.fn()
    const { result } = renderHook(() => useCodeCloud({ sessionId: '', onNavigate }))
    await waitFor(() => expect(result.current.loading).toBe(false))
    expect(result.current.retryStart).toBeUndefined()
    await act(async () => { await result.current.start({ text: 'x', mode: 'normal', autoApprove: false }) })
    expect(result.current.startError).toBe('quota')
    expect(result.current.sessions.map(s => s.id)).toEqual(['s1'])
    act(() => result.current.dismissStartError())
    expect(result.current.startError).toBeNull()
    await act(async () => { result.current.retryStart?.() })
    await waitFor(() => expect(onNavigate).toHaveBeenCalledWith('/code/s/new2'))
  })

  it('newProjectSession adds an optimistic row named after the project and navigates', async () => {
    let resolve!: (s: CodeSession) => void
    createProjectSession.mockReturnValue(new Promise<CodeSession>(r => { resolve = r }))
    const onNavigate = vi.fn()
    const { result } = renderHook(() => useCodeCloud({ sessionId: '', onNavigate }))
    await waitFor(() => expect(result.current.projects).toHaveLength(1))
    let done!: Promise<void>
    act(() => { done = result.current.newProjectSession('p1') })
    expect(result.current.sessions[0]).toMatchObject({ title: 'Repo One', projectId: 'p1', status: 'starting' })
    expect(createProjectSession).toHaveBeenCalledWith('p1')
    listCodeSessions.mockResolvedValue([session('ps1', { projectId: 'p1' }), session('s1')])
    await act(async () => { resolve(session('ps1', { projectId: 'p1' })); await done })
    await waitFor(() => expect(result.current.sessions.map(s => s.id)).toEqual(['ps1', 's1']))
    expect(onNavigate).toHaveBeenCalledWith('/code/s/ps1')
  })

  it('polls while a session is starting', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    listCodeSessions.mockResolvedValue([session('s1', { status: 'starting' })])
    const { result } = renderHook(() => useCodeCloud({ sessionId: '', onNavigate: vi.fn() }))
    await waitFor(() => expect(result.current.loading).toBe(false))
    const before = listCodeSessions.mock.calls.length
    await act(async () => { await vi.advanceTimersByTimeAsync(POLL_MS + 10) })
    expect(listCodeSessions.mock.calls.length).toBeGreaterThan(before)
  })

  it('does not poll when nothing is starting or running', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true })
    listCodeSessions.mockResolvedValue([session('s1', { status: 'paused' })])
    const { result } = renderHook(() => useCodeCloud({ sessionId: '', onNavigate: vi.fn() }))
    await waitFor(() => expect(result.current.loading).toBe(false))
    const before = listCodeSessions.mock.calls.length
    await act(async () => { await vi.advanceTimersByTimeAsync(POLL_MS * 2) })
    expect(listCodeSessions.mock.calls.length).toBe(before)
  })

  it('fetches nothing when disabled, and loads once enabled', async () => {
    const { result, rerender } = renderHook(({ enabled }) => useCodeCloud({ sessionId: 'sX', onNavigate: vi.fn(), enabled }), { initialProps: { enabled: false } })
    await new Promise(r => setTimeout(r, 20))
    expect(listCodeSessions).not.toHaveBeenCalled()
    expect(listCodeProjects).not.toHaveBeenCalled()
    expect(getCodeSession).not.toHaveBeenCalled()
    expect(result.current.loading).toBe(false)
    rerender({ enabled: true })
    await waitFor(() => expect(result.current.sessions.map(s => s.id)).toEqual(['s1']))
  })

  it('a reloadKey change clears the lists and loads them again', async () => {
    const { result, rerender } = renderHook(({ k }) => useCodeCloud({ sessionId: '', onNavigate: vi.fn(), reloadKey: k }), { initialProps: { k: 'team-a' } })
    await waitFor(() => expect(result.current.sessions.map(s => s.id)).toEqual(['s1']))
    listCodeSessions.mockResolvedValue([session('s2')])
    listCodeProjects.mockResolvedValue([])
    rerender({ k: 'team-b' })
    expect(result.current.sessions).toEqual([])
    expect(result.current.loading).toBe(true)
    await waitFor(() => expect(result.current.sessions.map(s => s.id)).toEqual(['s2']))
    expect(result.current.projects).toEqual([])
  })

  it('looks up a deep-linked session not in the list and reports a missing one', async () => {
    getCodeSession.mockImplementation(async (id: string) => {
      if (id === 'deep') return session('deep')
      throw new CodeApiError('session not found', 404)
    })
    const { result, rerender } = renderHook(({ id }) => useCodeCloud({ sessionId: id, onNavigate: vi.fn() }), { initialProps: { id: 'deep' } })
    await waitFor(() => expect(result.current.activeSession?.id).toBe('deep'))
    expect(result.current.missing).toBe(false)
    rerender({ id: 'gone' })
    await waitFor(() => expect(result.current.missing).toBe(true))
    expect(result.current.activeSession).toBeUndefined()
    expect(result.current.lookupError).toBeNull()
  })

  it.each([
    ['403', new CodeApiError('insufficient_scope', 403), 'insufficient_scope'],
    ['500', new CodeApiError('internal error', 500), 'internal error'],
    ['network', new TypeError('Failed to fetch'), 'Failed to fetch'],
  ])('a %s lookup failure is an error, not missing, and Retry looks again', async (_name, failure, message) => {
    getCodeSession.mockRejectedValueOnce(failure)
    const { result } = renderHook(() => useCodeCloud({ sessionId: 'deep', onNavigate: vi.fn() }))
    await waitFor(() => expect(result.current.lookupError).toBe(message))
    expect(result.current.missing).toBe(false)
    expect(result.current.activeSession).toBeUndefined()
    getCodeSession.mockResolvedValueOnce(session('deep'))
    act(() => { result.current.retryLookup() })
    await waitFor(() => expect(result.current.activeSession?.id).toBe('deep'))
    expect(result.current.lookupError).toBeNull()
    expect(result.current.missing).toBe(false)
  })
})
