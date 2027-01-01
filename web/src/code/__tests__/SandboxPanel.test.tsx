import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

const fetchCodePorts = vi.fn()
vi.mock('@/api/code', async (orig) => ({
  ...(await orig<typeof import('@/api/code')>()),
  fetchCodePorts: (...a: unknown[]) => fetchCodePorts(...a),
  listCodeFiles: vi.fn().mockResolvedValue({ path: '', entries: [] }),
  readCodeFileContent: vi.fn().mockResolvedValue({ content: '# Requirements', truncated: true }),
  fetchCodeBrowserStatus: vi.fn().mockResolvedValue({ state: 'idle', view_available: false, proxy_url: '' }),
  startCodeBrowser: vi.fn().mockResolvedValue({ state: 'idle', view_available: false, proxy_url: '' }),
  listCodeServices: vi.fn().mockResolvedValue([]),
  fetchMakeTargets: vi.fn().mockResolvedValue({ hasMakefile: false, targets: [] }),
  getCodeProcess: vi.fn().mockResolvedValue({ run: null, history: [] }),
}))
const terminalMounts = vi.fn()
const terminalResolvers: Array<(() => Promise<string>) | undefined> = []
vi.mock('@/components/SandboxTerminal', () => ({
  default: ({ wsUrl, resolveUrl }: { wsUrl: string; resolveUrl?: () => Promise<string> }) => { terminalMounts(wsUrl); terminalResolvers.push(resolveUrl); return <div data-testid="terminal">{wsUrl}</div> },
}))
const browserPaneProps = vi.fn()
vi.mock('../BrowserPane', () => ({
  default: (props: { viewerKind?: string }) => { browserPaneProps(props); return <div data-testid="browser-pane" /> },
}))

import SandboxPanel from '../SandboxPanel'
import { resetCodeHost, setCodeHost } from '../codeHost'
import { processBadge } from '../processBadge'
import { codeTerminalWsUrl, setCodeTerminalResolver } from '@/api/code'
import type { CodeProcessView } from '@/api/code'

const base = { sessionId: 's1', container: 'astn-sess-s1', theme: 'dark' as const, refreshSignal: 0, onResume: vi.fn() }

describe('SandboxPanel', () => {
  beforeEach(() => {
    fetchCodePorts.mockReset()
    terminalMounts.mockReset()
    terminalResolvers.length = 0
    browserPaneProps.mockReset()
    setCodeTerminalResolver(null)
    resetCodeHost()
  })

  it('shows the empty preview state', async () => {
    fetchCodePorts.mockResolvedValue({ status: 'running', ports: [] })
    render(<SandboxPanel {...base} running />)
    expect(await screen.findByText('No app running yet')).toBeInTheDocument()
    expect(screen.getByText('from @base · isolated')).toBeInTheDocument()
  })

  it('shows the env version a project session was built from', async () => {
    fetchCodePorts.mockResolvedValue({ status: 'running', ports: [] })
    render(<SandboxPanel {...base} source="Env v1" running />)
    expect(await screen.findByText('from Env v1 · isolated')).toBeInTheDocument()
  })

  it('renders a detected port in an iframe using the token preview URL', async () => {
    fetchCodePorts.mockResolvedValue({ status: 'running', ports: [{ port: 5173, url: 'http://c-5173.localhost:9393/', previewUrl: 'http://c-5173.localhost:9393/__astonish_preview?t=x' }] })
    render(<SandboxPanel {...base} running />)
    const frame = await screen.findByTitle('Preview of port 5173')
    expect(frame.getAttribute('src')).toBe('http://c-5173.localhost:9393/__astonish_preview?t=x')
    expect(screen.getByText('http://c-5173.localhost:9393/')).toBeInTheDocument()
    fireEvent.load(frame)
    await waitFor(() => expect(screen.getByTitle('Preview of port 5173').getAttribute('src')).toBe('http://c-5173.localhost:9393/'))
    await userEvent.click(screen.getByRole('button', { name: 'Reload preview' }))
    // Reload re-exchanges a fresh token (cookie may have been revoked by pause/resume).
    expect(screen.getByTitle('Preview of port 5173').getAttribute('src')).toBe('http://c-5173.localhost:9393/__astonish_preview?t=x')
  })

  it('shows a Container stopped card with Resume when paused', async () => {
    const onResume = vi.fn()
    render(<SandboxPanel {...base} running={false} onResume={onResume} />)
    expect(screen.getByText('Container stopped')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /Resume/ }))
    expect(onResume).toHaveBeenCalledOnce()
    expect(fetchCodePorts).not.toHaveBeenCalled()
  })

  it('keeps the terminal mounted when switching tabs', async () => {
    fetchCodePorts.mockResolvedValue({ status: 'running', ports: [] })
    render(<SandboxPanel {...base} running />)
    await userEvent.click(screen.getByRole('tab', { name: /Terminal/ }))
    expect(screen.getByTestId('terminal').textContent).toContain('/api/code/sessions/s1/terminal')
    await userEvent.click(screen.getByRole('tab', { name: /Files/ }))
    await waitFor(() => expect(screen.getByText('No files yet')).toBeInTheDocument())
    await userEvent.click(screen.getByRole('tab', { name: /Terminal/ }))
    expect(screen.getByTestId('terminal')).toBeInTheDocument()
    expect(terminalMounts.mock.calls.length).toBeGreaterThanOrEqual(1)
    // Same instance: the mock function component re-renders, but never unmounted → one data-testid.
    expect(screen.getAllByTestId('terminal')).toHaveLength(1)
  })

  it('has a Services tab that mounts the services pane', async () => {
    fetchCodePorts.mockResolvedValue({ status: 'running', ports: [] })
    render(<SandboxPanel {...base} running />)
    const tabs = screen.getAllByRole('tab').map(t => t.textContent)
    expect(tabs.slice(0, 4)).toEqual(['Plan', 'Process', 'Preview', 'Services'])
    await userEvent.click(screen.getByRole('tab', { name: /Services/ }))
    expect(await screen.findByText('No Makefile')).toBeInTheDocument()
  })

  it('Plan tab shows the empty state, then the live plan with progress and approval', async () => {
    fetchCodePorts.mockResolvedValue({ status: 'running', ports: [] })
    const { rerender } = render(<SandboxPanel {...base} running />)
    await userEvent.click(screen.getByRole('tab', { name: /Plan/ }))
    expect(screen.getByTestId('code-plan-empty')).toHaveTextContent('No plan yet')
    const onApprovePlan = vi.fn()
    const plan = {
      type: 'plan' as const, goal: 'Set up the environment', context: 'why',
      steps: [
        { name: 'go', description: 'Install Go 1.26.1', status: 'pending' as const, details: 'apt + tarball', verify: 'go version' },
        { name: 'svc', description: 'Start daemon on :9393', status: 'pending' as const },
      ],
    }
    rerender(<SandboxPanel {...base} running plan={plan} onApprovePlan={onApprovePlan} />)
    expect(screen.getByTestId('plan-tab-count')).toHaveTextContent('0/2')
    expect(screen.getByTestId('code-plan-status')).toHaveTextContent('Awaiting approval')
    await userEvent.click(screen.getByRole('button', { name: 'Approve plan' }))
    expect(onApprovePlan).toHaveBeenCalledOnce()
    // Details expand on click.
    expect(screen.queryByText('apt + tarball')).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: /Install Go 1.26.1/ }))
    expect(screen.getByText('apt + tarball')).toBeInTheDocument()
    const running = { ...plan, snapshot: { document: { lifecycle: 'executing' } } as never, steps: [{ ...plan.steps[0], status: 'complete' as const }, { ...plan.steps[1], status: 'running' as const }] }
    rerender(<SandboxPanel {...base} running plan={running} onApprovePlan={onApprovePlan} />)
    expect(screen.getByTestId('plan-tab-count')).toHaveTextContent('1/2')
    expect(screen.getByTestId('code-plan-status')).toHaveTextContent('In progress')
    expect(screen.getByTestId('code-plan-step-svc')).toHaveAttribute('data-status', 'running')
    expect(screen.queryByRole('button', { name: 'Approve plan' })).toBeNull()
  })

  it('focus selects the Plan tab, which stays available while paused', () => {
    const plan = { type: 'plan' as const, goal: 'G', steps: [{ name: 'a', description: 'Step A', status: 'running' as const }] }
    render(<SandboxPanel {...base} running={false} plan={plan} focus={{ tab: 'plan', seq: 1 }} />)
    expect(screen.getByRole('tab', { name: /Plan/ })).toHaveAttribute('aria-selected', 'true')
    expect(screen.getByText('Step A')).toBeInTheDocument()
    expect(screen.queryByText('Container stopped')).toBeNull()
  })

  it('has a Process tab that renders while the container is stopped and shows the badge', async () => {
    const item = (id: string, status: string) => ({ id, kind: 'K', title: id, owner: 'r', status, docs: [], loops: 0 })
    const view = { run: { status: 'running', items: [item('a', 'done'), item('b', 'active'), item('c', 'cancelled'), item('d', 'open')] }, history: [] } as unknown as CodeProcessView
    render(<SandboxPanel {...base} running={false} focus={{ tab: 'process', seq: 1 }} process={view} />)
    expect(screen.getByRole('tab', { name: /Process/ })).toHaveAttribute('aria-selected', 'true')
    expect(screen.getByTestId('process-tab-badge')).toHaveTextContent('1/3')
    expect(await screen.findByText('No process run in this session.')).toBeInTheDocument()
    expect(screen.queryByText('Container stopped')).toBeNull()
  })

  it('a link into a closed panel reads the file once', async () => {
    fetchCodePorts.mockResolvedValue({ status: 'running', ports: [] })
    const { readCodeFileContent } = await import('@/api/code')
    vi.mocked(readCodeFileContent).mockClear()
    render(<SandboxPanel {...base} running focus={{ tab: 'files', seq: 3, path: 'docs/c/requirements.md' }} />)
    expect(await screen.findByTestId('file-markdown')).toHaveTextContent('Requirements')
    await new Promise(r => setTimeout(r, 20))
    expect(readCodeFileContent).toHaveBeenCalledTimes(1)
  })

  it('a file link opens that file directly in the Files tab', async () => {
    fetchCodePorts.mockResolvedValue({ status: 'running', ports: [] })
    const { rerender } = render(<SandboxPanel {...base} running />)
    rerender(<SandboxPanel {...base} running focus={{ tab: 'files', seq: 1, path: 'docs/c/requirements.md' }} />)
    expect(screen.getByRole('tab', { name: /Files/ })).toHaveAttribute('aria-selected', 'true')
    expect(await screen.findByTestId('file-markdown')).toHaveTextContent('Requirements')
    expect(screen.getByTestId('files-path')).toHaveTextContent('workspace/docs/c/requirements.md')
    expect(screen.getByTestId('file-truncated')).toHaveTextContent('first 256 KB')
    // Back goes to the file's folder.
    await userEvent.click(screen.getByRole('button', { name: 'Back' }))
    expect(screen.getByTestId('files-path')).toHaveTextContent('workspace/docs/c')
  })

  it('process badge shows done, failed and nothing without a run', () => {
    const v = (status: string) => ({ run: { status, items: [] }, history: [] }) as unknown as CodeProcessView
    expect(processBadge(null)).toBeNull()
    expect(processBadge({ run: null, history: [] })).toBeNull()
    expect(processBadge(v('delivered'))?.text).toBe('✓')
    expect(processBadge(v('failed'))?.text).toBe('!')
    expect(processBadge(v('cancelled'))).toBeNull()
    expect(processBadge(v('waiting_user'))).toEqual({ text: '0/0', tone: 'active' })
  })

  it('the web terminal connects to the same host with no resolver', async () => {
    fetchCodePorts.mockResolvedValue({ status: 'running', ports: [] })
    render(<SandboxPanel {...base} running />)
    await userEvent.click(screen.getByRole('tab', { name: /Terminal/ }))
    expect(terminalMounts).toHaveBeenLastCalledWith(codeTerminalWsUrl('s1'))
    expect(terminalResolvers.length).toBeGreaterThan(0)
    expect(terminalResolvers.every(r => r === undefined)).toBe(true)
  })

  it('with a resolver installed the terminal resolves its URL per connect', async () => {
    const r = vi.fn().mockResolvedValue('ws://127.0.0.1:1/local/v1/code-terminal/t')
    setCodeTerminalResolver(r)
    fetchCodePorts.mockResolvedValue({ status: 'running', ports: [] })
    render(<SandboxPanel {...base} running />)
    await userEvent.click(screen.getByRole('tab', { name: /Terminal/ }))
    const resolveUrl = terminalResolvers[terminalResolvers.length - 1]
    expect(resolveUrl).toBeTypeOf('function')
    await expect(resolveUrl!()).resolves.toBe('ws://127.0.0.1:1/local/v1/code-terminal/t')
    expect(r).toHaveBeenCalledWith('s1')
  })

  it('the Computer tab shows the Code kind of browser viewer', async () => {
    fetchCodePorts.mockResolvedValue({ status: 'running', ports: [] })
    render(<SandboxPanel {...base} running />)
    await userEvent.click(screen.getByRole('tab', { name: /Computer/ }))
    expect(screen.getByTestId('browser-pane')).toBeInTheDocument()
    expect(browserPaneProps).toHaveBeenLastCalledWith(expect.objectContaining({ sessionId: 's1', viewerKind: 'code' }))
  })

  describe('with a host that cannot run browser-only panes', () => {
    beforeEach(() => {
      setCodeHost({ terminal: false, preview: false, computer: false, credentials: false, browserUrl: r => `https://web.example/#${r}` })
    })

    it('shows Open in browser for Preview, Terminal and Computer and opens no terminal socket', async () => {
      fetchCodePorts.mockResolvedValue({ status: 'running', ports: [] })
      const { fetchCodeBrowserStatus } = await import('@/api/code')
      vi.mocked(fetchCodeBrowserStatus).mockClear()
      render(<SandboxPanel {...base} running />)
      expect(screen.getByText('Open in the browser to use the preview for now.')).toBeInTheDocument()
      expect(screen.getByRole('link', { name: /Open in browser/ })).toHaveAttribute('href', 'https://web.example/#/code/s/s1')
      await userEvent.click(screen.getByRole('tab', { name: /Terminal/ }))
      expect(screen.getByText('Open in the browser to use the terminal for now.')).toBeInTheDocument()
      await userEvent.click(screen.getByRole('tab', { name: /Computer/ }))
      expect(screen.getByText('Open in the browser to use the computer view for now.')).toBeInTheDocument()
      expect(terminalMounts).not.toHaveBeenCalled()
      expect(screen.queryByTestId('terminal')).toBeNull()
      expect(fetchCodePorts).not.toHaveBeenCalled()
      expect(fetchCodeBrowserStatus).not.toHaveBeenCalled()
      // The tabs stay, and other panes still work.
      expect(screen.getAllByRole('tab')).toHaveLength(8)
      await userEvent.click(screen.getByRole('tab', { name: /Files/ }))
      await waitFor(() => expect(screen.getByText('No files yet')).toBeInTheDocument())
    })
  })
})
