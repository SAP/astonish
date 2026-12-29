import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const invokeMock = vi.fn()
vi.mock('@tauri-apps/api/core', () => ({ invoke: (...args: unknown[]) => invokeMock(...args) }))
vi.mock('@tauri-apps/plugin-dialog', () => ({ open: vi.fn() }))

import { resetEngineInfo } from '../localEngine'
import { isLocalPreviewUrl, localFiles, localGitSource, localPorts, localServices, openInEngine, OpenTarget, terminalWsUrl, WorkbenchError } from '../localWorkbench'

const BASE = 'http://127.0.0.1:4321/local/v1/repositories/r1/sessions/s1'

function json(status: number, body: unknown, headers: Record<string, string> = {}): Response {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json', ...headers } })
}

describe('localWorkbench', () => {
  let fetchMock: ReturnType<typeof vi.fn>
  beforeEach(() => {
    resetEngineInfo()
    invokeMock.mockReset()
    ;(window as unknown as Record<string, unknown>).__TAURI_INTERNALS__ = {}
    invokeMock.mockResolvedValue({ baseUrl: 'http://127.0.0.1:4321', token: 'tok' })
    fetchMock = vi.fn()
    vi.stubGlobal('fetch', fetchMock)
  })
  afterEach(() => {
    delete (window as unknown as Record<string, unknown>).__TAURI_INTERNALS__
    vi.unstubAllGlobals()
  })

  const lastCall = () => {
    const [url, init] = fetchMock.mock.calls[fetchMock.mock.calls.length - 1]
    return { url: url as string, init: (init ?? {}) as RequestInit }
  }

  it('lists files and reads text with the truncated header', async () => {
    const files = localFiles('r1')
    fetchMock.mockResolvedValueOnce(json(200, { path: 'src', entries: [{ name: 'a.go', path: 'src/a.go', dir: false, size: 3 }] }))
    const listing = await files.list('s1', 'src')
    expect(lastCall().url).toBe(`${BASE}/files?path=src`)
    expect(listing.entries[0].path).toBe('src/a.go')

    fetchMock.mockResolvedValueOnce(new Response('hello', { status: 200, headers: { 'X-Astonish-Truncated': '1' } }))
    expect(await files.read('s1', 'src/a.go')).toEqual({ content: 'hello', truncated: true })
    expect(lastCall().url).toBe(`${BASE}/files/content?path=src%2Fa.go`)
  })

  it('maps a binary file (415) to a status FilesPane recognizes', async () => {
    fetchMock.mockResolvedValueOnce(json(415, { error: 'not a text file' }))
    const err = await localFiles('r1').read('s1', 'logo.png').catch(e => e)
    expect(err).toBeInstanceOf(WorkbenchError)
    expect(err.status).toBe(415)
  })

  it('download reveals the file in Finder, never opening it', async () => {
    fetchMock.mockResolvedValueOnce(json(200, { opened: 'open' }))
    await localFiles('r1').download('s1', 'logo.png')
    const { url, init } = lastCall()
    expect(url).toBe(`${BASE}/open`)
    expect(init.method).toBe('POST')
    expect(JSON.parse(String(init.body))).toEqual({ path: 'logo.png', target: OpenTarget.Finder })
  })

  it('openInEngine posts the target', async () => {
    fetchMock.mockResolvedValueOnce(json(200, { opened: 'cursor' }))
    expect(await openInEngine('r1', 's1', { target: OpenTarget.Editor })).toEqual({ opened: 'cursor' })
    expect(JSON.parse(String(lastCall().init.body))).toEqual({ target: 'editor' })
  })

  it('git source maps every route and body', async () => {
    const git = localGitSource('r1')
    const changes = { repo: true, branch: 'main', changes: [], upstream: 'origin/main', ahead: 1, behind: 0 }

    fetchMock.mockResolvedValueOnce(json(200, changes))
    expect(await git.changes('s1')).toMatchObject({ ahead: 1, upstream: 'origin/main' })
    expect(lastCall().url).toBe(`${BASE}/git/changes`)

    fetchMock.mockResolvedValueOnce(new Response('+x', { status: 200 }))
    expect(await git.diff('s1', 'a b.txt', true)).toBe('+x')
    expect(lastCall().url).toBe(`${BASE}/git/diff?path=a+b.txt&staged=1`)

    fetchMock.mockResolvedValueOnce(json(200, null))
    expect(await git.log('s1')).toEqual([])
    expect(lastCall().url).toBe(`${BASE}/git/log?limit=50`)

    fetchMock.mockResolvedValueOnce(new Response('commit', { status: 200 }))
    await git.show('s1', 'abc1234')
    expect(lastCall().url).toBe(`${BASE}/git/show?rev=abc1234`)

    const writes: Array<[() => Promise<unknown>, string, unknown]> = [
      [() => git.stage('s1', 'all'), 'stage', { all: true }],
      [() => git.unstage('s1', ['a']), 'unstage', { paths: ['a'] }],
      [() => git.discard('s1', ['a']), 'discard', { paths: ['a'] }],
      [() => git.commit('s1', 'msg', { amend: true }), 'commit', { message: 'msg', amend: true }],
      [() => git.checkout('s1', 'dev', true), 'checkout', { branch: 'dev', create: true }],
      [() => git.init('s1'), 'init', {}],
    ]
    for (const [fn, op, body] of writes) {
      fetchMock.mockResolvedValueOnce(json(200, changes))
      await fn()
      const { url, init } = lastCall()
      expect(url).toBe(`${BASE}/git/${op}`)
      expect(init.method).toBe('POST')
      expect(JSON.parse(String(init.body))).toEqual(body)
    }

    fetchMock.mockResolvedValueOnce(json(200, { changes, message: 'Pushed main to origin/main' }))
    expect(await git.push!('s1')).toMatchObject({ message: 'Pushed main to origin/main', changes: { ahead: 1 } })
    expect(lastCall().url).toBe(`${BASE}/git/push`)
    fetchMock.mockResolvedValueOnce(json(409, { error: 'Git could not authenticate.' }))
    await expect(git.pull!('s1')).rejects.toThrow('Git could not authenticate.')
  })

  it('ports scan and terminal URL', async () => {
    fetchMock.mockResolvedValueOnce(json(200, { status: 'ok', ports: [{ port: 3000, url: 'http://localhost:3000', previewUrl: 'http://localhost:3000' }] }))
    expect((await localPorts('r1')('s1')).ports[0].port).toBe(3000)
    expect(lastCall().url).toBe(`${BASE}/ports`)
    expect(await terminalWsUrl('r1', 's1')).toBe('ws://127.0.0.1:4321/local/v1/repositories/r1/sessions/s1/terminal?token=tok')
  })

  it('Preview only frames http://localhost ports', async () => {
    fetchMock.mockResolvedValueOnce(json(200, { status: 'ok', ports: [
      { port: 3000, url: 'http://localhost:3000', previewUrl: 'http://localhost:3000' },
      { port: 4000, url: 'https://evil.example', previewUrl: 'https://evil.example' },
      { port: 5000, url: 'http://localhost:5000', previewUrl: 'javascript:alert(1)' },
    ] }))
    expect((await localPorts('r1')('s1')).ports.map(p => p.port)).toEqual([3000])
    expect(isLocalPreviewUrl('http://127.0.0.1:8765/x')).toBe(true)
    expect(isLocalPreviewUrl('http://u:p@localhost:1')).toBe(false)
    expect(isLocalPreviewUrl('http://localhost')).toBe(false)
  })

  it('services source maps the Makefile and service routes', async () => {
    const svc = localServices('r1')
    fetchMock.mockResolvedValueOnce(json(200, { hasMakefile: true, makeAvailable: true, file: 'Makefile', targets: null }))
    expect((await svc.makeTargets('s1')).targets).toEqual([])
    expect(lastCall().url).toBe(`${BASE}/make/targets`)
    fetchMock.mockResolvedValueOnce(json(202, { service: { name: 'mk-build', status: 'running', command: 'make build' } }))
    expect((await svc.runTarget('s1', 'build')).name).toBe('mk-build')
    expect(lastCall().url).toBe(`${BASE}/make/targets/build/run`)
    expect(lastCall().init.method).toBe('POST')
    fetchMock.mockResolvedValueOnce(json(200, { services: null }))
    expect(await svc.list('s1')).toEqual([])
    expect(lastCall().url).toBe(`${BASE}/services`)
    fetchMock.mockResolvedValueOnce(json(200, { service: { name: 'mk-build', status: 'stopped', command: 'make build' } }))
    await svc.control('s1', 'mk-build', 'stop')
    expect(lastCall().url).toBe(`${BASE}/services/mk-build/stop`)
    expect(lastCall().init.method).toBe('POST')
    fetchMock.mockResolvedValueOnce(json(200, { log: 'built-ok\n' }))
    expect(await svc.logs('s1', 'mk-build', 50)).toBe('built-ok\n')
    expect(lastCall().url).toBe(`${BASE}/services/mk-build/logs?tail=50`)
  })
})
