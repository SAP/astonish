import { describe, it, expect, vi, afterEach } from 'vitest'
import { fetchAgents, fetchAgent, saveAgent, deleteAgent, fetchTools, checkMcpDependencies, installInlineMcpServer, fetchStandardServers, installStandardServer } from '../../api/agents'

// Helper to mock fetch
function mockFetch(data: unknown, ok = true, statusText = 'OK', status = 200) {
  return vi.fn().mockResolvedValue({
    ok,
    status,
    statusText,
    json: () => Promise.resolve(data),
    text: () => Promise.resolve(typeof data === 'string' ? data : JSON.stringify(data)),
  })
}

// Helper to extract headers from the fetch mock call
function getCallHeaders(fetchMock: ReturnType<typeof vi.fn>, callIndex = 0): Headers {
  return fetchMock.mock.calls[callIndex][1]?.headers as Headers
}

describe('agents API', () => {
  const originalFetch = globalThis.fetch

  afterEach(() => {
    globalThis.fetch = originalFetch
  })

  describe('fetchAgents', () => {
    it('calls GET /api/agents and returns data', async () => {
      const expected = { agents: [{ id: '1', name: 'a', description: 'd', source: 's' }] }
      globalThis.fetch = mockFetch(expected)

      const result = await fetchAgents()
      expect(result).toEqual(expected)
      expect(globalThis.fetch).toHaveBeenCalledWith('/api/agents', expect.objectContaining({ headers: expect.any(Headers) }))
    })

    it('throws on non-ok response', async () => {
      globalThis.fetch = mockFetch(null, false, 'Not Found')
      await expect(fetchAgents()).rejects.toThrow('Failed to fetch agents: Not Found')
    })
  })

  describe('fetchAgent', () => {
    it('calls GET /api/agents/:name', async () => {
      const expected = { name: 'test', source: 's', yaml: 'y', config: {} }
      globalThis.fetch = mockFetch(expected)

      const result = await fetchAgent('test')
      expect(result).toEqual(expected)
      expect(globalThis.fetch).toHaveBeenCalledWith('/api/agents/test', expect.objectContaining({ headers: expect.any(Headers) }))
    })

    it('encodes agent name', async () => {
      globalThis.fetch = mockFetch({})
      await fetchAgent('my agent')
      expect(globalThis.fetch).toHaveBeenCalledWith('/api/agents/my%20agent', expect.objectContaining({ headers: expect.any(Headers) }))
    })
  })

  describe('saveAgent', () => {
    it('calls PUT /api/agents/:name with yaml body', async () => {
      const expected = { status: 'ok', path: '/path' }
      globalThis.fetch = mockFetch(expected)

      const result = await saveAgent('test', 'yaml: content')
      expect(result).toEqual(expected)
      expect(globalThis.fetch).toHaveBeenCalledWith('/api/agents/test', expect.objectContaining({
        method: 'PUT',
        body: JSON.stringify({ yaml: 'yaml: content' }),
      }))
      const headers = getCallHeaders(globalThis.fetch as ReturnType<typeof vi.fn>)
      expect(headers.get('Content-Type')).toBe('application/json')
    })
  })

  describe('deleteAgent', () => {
    it('calls DELETE /api/agents/:name', async () => {
      const expected = { status: 'ok', deleted: 'test' }
      globalThis.fetch = mockFetch(expected)

      const result = await deleteAgent('test')
      expect(result).toEqual(expected)
      expect(globalThis.fetch).toHaveBeenCalledWith('/api/agents/test', expect.objectContaining({ method: 'DELETE' }))
    })
  })

  describe('fetchTools', () => {
    it('calls GET /api/tools', async () => {
      const expected = { tools: [{ name: 't', description: 'd', source: 's' }] }
      globalThis.fetch = mockFetch(expected)

      const result = await fetchTools()
      expect(result).toEqual(expected)
      expect(globalThis.fetch).toHaveBeenCalledWith('/api/tools', expect.objectContaining({ headers: expect.any(Headers) }))
    })
  })

  describe('checkMcpDependencies', () => {
    it('calls POST with dependencies array', async () => {
      const deps = [{ server: 's', tools: ['t'], source: 'src' }]
      const expected = { dependencies: deps, all_installed: true, missing: 0 }
      globalThis.fetch = mockFetch(expected)

      const result = await checkMcpDependencies(deps)
      expect(result).toEqual(expected)
      expect(globalThis.fetch).toHaveBeenCalledWith('/api/mcp-dependencies/check', expect.objectContaining({
        method: 'POST',
        body: JSON.stringify({ dependencies: deps }),
      }))
      const headers = getCallHeaders(globalThis.fetch as ReturnType<typeof vi.fn>)
      expect(headers.get('Content-Type')).toBe('application/json')
    })
  })

  describe('installInlineMcpServer', () => {
    it('calls POST with serverName and config', async () => {
      const expected = { status: 'ok', serverName: 's' }
      globalThis.fetch = mockFetch(expected)

      await installInlineMcpServer('my-server', { cmd: 'echo' })
      expect(globalThis.fetch).toHaveBeenCalledWith('/api/mcp/install-inline?scope=team', expect.objectContaining({
        method: 'POST',
        body: JSON.stringify({ serverName: 'my-server', config: { cmd: 'echo' } }),
      }))
      const headers = getCallHeaders(globalThis.fetch as ReturnType<typeof vi.fn>)
      expect(headers.get('Content-Type')).toBe('application/json')
    })
  })

  describe('fetchStandardServers', () => {
    it('calls GET /api/standard-servers', async () => {
      const expected = { servers: [{ id: '1', name: 'n', description: 'd', installed: true }] }
      globalThis.fetch = mockFetch(expected)

      const result = await fetchStandardServers()
      expect(result).toEqual(expected)
    })
  })

  describe('installStandardServer', () => {
    it('calls POST with env', async () => {
      globalThis.fetch = mockFetch({ status: 'ok', serverName: 's', toolsLoaded: 1 })

      await installStandardServer('my-id', { API_KEY: 'abc' })
      expect(globalThis.fetch).toHaveBeenCalledWith('/api/standard-servers/my-id/install', expect.objectContaining({
        method: 'POST',
        body: JSON.stringify({ env: { API_KEY: 'abc' } }),
      }))
      const headers = getCallHeaders(globalThis.fetch as ReturnType<typeof vi.fn>)
      expect(headers.get('Content-Type')).toBe('application/json')
    })
  })
})
