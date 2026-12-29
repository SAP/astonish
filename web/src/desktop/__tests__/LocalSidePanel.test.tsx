import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const wb = vi.hoisted(() => ({
  list: vi.fn(),
  read: vi.fn(),
  download: vi.fn(),
  ports: vi.fn(),
  terminalUrl: vi.fn(),
  open: vi.fn(),
  services: { makeTargets: vi.fn(), runTarget: vi.fn(), list: vi.fn(), control: vi.fn(), logs: vi.fn() },
  git: {
    changes: vi.fn(), diff: vi.fn(), log: vi.fn(), show: vi.fn(), branches: vi.fn(), stage: vi.fn(),
    unstage: vi.fn(), discard: vi.fn(), commit: vi.fn(), checkout: vi.fn(), init: vi.fn(), push: vi.fn(), pull: vi.fn(),
  },
}))
vi.mock('../localWorkbench', async orig => ({
  ...(await orig<typeof import('../localWorkbench')>()),
  localFiles: () => ({ list: wb.list, read: wb.read, download: wb.download }),
  localGitSource: () => wb.git,
  localPorts: () => wb.ports,
  localServices: () => wb.services,
  terminalWsUrl: (...a: unknown[]) => wb.terminalUrl(...a),
  openInEngine: (...a: unknown[]) => wb.open(...a),
}))
const term = vi.hoisted(() => ({ props: [] as Array<Record<string, unknown>> }))
vi.mock('@/components/SandboxTerminal', () => ({
  default: (p: Record<string, unknown>) => { term.props.push(p); return <div data-testid="terminal">{String(p.wsUrl)}</div> },
}))
vi.mock('@tauri-apps/api/core', () => ({ invoke: vi.fn() }))
vi.mock('@tauri-apps/plugin-dialog', () => ({ open: vi.fn() }))

import LocalSidePanel, { LOCAL_NO_MAKEFILE, LOCAL_PREVIEW_EMPTY, LocalPanelTab } from '../LocalSidePanel'

if (!('ResizeObserver' in globalThis)) {
  class ResizeObserverStub { observe() {} unobserve() {} disconnect() {} }
  ;(globalThis as unknown as { ResizeObserver: typeof ResizeObserverStub }).ResizeObserver = ResizeObserverStub
}

const base = { repoId: 'r1', sessionId: 's1', root: '/src/anvil', branch: 'main', plan: null }

beforeEach(() => {
  vi.clearAllMocks()
  wb.list.mockResolvedValue({ path: '', entries: [{ name: 'README.md', path: 'README.md', dir: false, size: 5 }] })
  wb.read.mockResolvedValue({ content: '# Anvil', truncated: false })
  term.props.length = 0
  wb.ports.mockResolvedValue({ status: 'ok', ports: [] })
  wb.terminalUrl.mockResolvedValue('ws://127.0.0.1:1/local/v1/repositories/r1/sessions/s1/terminal?token=t')
  wb.open.mockResolvedValue({ opened: 'open' })
  wb.services.list.mockResolvedValue([])
  wb.git.changes.mockResolvedValue({ repo: true, branch: 'main', changes: [{ path: 'a.go', index: ' ', worktree: 'M' }], upstream: 'origin/main', ahead: 2, behind: 0 })
})

describe('LocalSidePanel', () => {
  it('shows Plan, Files and Git tabs and the folder header', () => {
    render(<LocalSidePanel {...base} />)
    expect(screen.getAllByRole('tab').map(t => t.textContent)).toEqual(['Plan', 'Files', 'Git', 'Terminal', 'Preview', 'Services'])
    expect(screen.getByText('/src/anvil')).toBeInTheDocument()
    expect(screen.getByText('This Mac · main')).toBeInTheDocument()
    expect(screen.getByRole('tab', { name: 'Plan' })).toHaveAttribute('aria-selected', 'true')
  })

  it('Files lists the folder through the engine and opens a file', async () => {
    render(<LocalSidePanel {...base} />)
    await userEvent.click(screen.getByRole('tab', { name: 'Files' }))
    await userEvent.click(await screen.findByText('README.md'))
    expect(wb.list).toHaveBeenCalledWith('s1', '')
    await waitFor(() => expect(wb.read).toHaveBeenCalledWith('s1', 'README.md'))
    expect(await screen.findByText(/Anvil/)).toBeInTheDocument()
  })

  it('Git uses the local source with Push and Pull', async () => {
    render(<LocalSidePanel {...base} />)
    await userEvent.click(screen.getByRole('tab', { name: 'Git' }))
    expect(await screen.findByTestId('git-ahead-behind')).toHaveTextContent('↑2 ↓0')
    expect(screen.getByRole('button', { name: /^Push$/ })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Pull/ })).toBeInTheDocument()
    expect(wb.git.changes).toHaveBeenCalledWith('s1')
  })

  it('panes mount once and keep their state across tab switches', async () => {
    render(<LocalSidePanel {...base} />)
    await userEvent.click(screen.getByRole('tab', { name: 'Files' }))
    await userEvent.click(await screen.findByText('README.md'))
    await screen.findByText(/Anvil/)
    await userEvent.click(screen.getByRole('tab', { name: 'Git' }))
    await userEvent.click(screen.getByRole('tab', { name: 'Files' }))
    expect(screen.getByText(/Anvil/)).toBeInTheDocument()
    expect(wb.read).toHaveBeenCalledTimes(1)
  })

  it('a focus with a path opens that file in the Files tab', async () => {
    const { rerender } = render(<LocalSidePanel {...base} />)
    rerender(<LocalSidePanel {...base} focus={{ tab: LocalPanelTab.Files, seq: 1, path: 'docs/guide.md' }} />)
    await waitFor(() => expect(wb.read).toHaveBeenCalledWith('s1', 'docs/guide.md'))
    expect(screen.getByRole('tab', { name: 'Files' })).toHaveAttribute('aria-selected', 'true')
  })

  it('Terminal connects with the token URL and stays mounted across tabs', async () => {
    render(<LocalSidePanel {...base} />)
    await userEvent.click(screen.getByRole('tab', { name: 'Terminal' }))
    expect(await screen.findByTestId('terminal')).toHaveTextContent('/sessions/s1/terminal?token=t')
    expect(wb.terminalUrl).toHaveBeenCalledWith('r1', 's1')
    expect(term.props[0]).toMatchObject({ banner: '/src/anvil', reconnectable: true })
    await userEvent.click(screen.getByRole('tab', { name: 'Files' }))
    await userEvent.click(screen.getByRole('tab', { name: 'Terminal' }))
    expect(wb.terminalUrl).toHaveBeenCalledTimes(1)
    expect(screen.getByTestId('terminal')).toBeInTheDocument()
  })

  it('Preview scans the local folder and opens apps in the browser', async () => {
    render(<LocalSidePanel {...base} />)
    await userEvent.click(screen.getByRole('tab', { name: 'Preview' }))
    expect(await screen.findByText(LOCAL_PREVIEW_EMPTY)).toBeInTheDocument()
    expect(wb.ports).toHaveBeenCalledWith('s1')
    wb.ports.mockResolvedValue({ status: 'ok', ports: [{ port: 8765, url: 'http://localhost:8765', previewUrl: 'http://localhost:8765' }] })
    await userEvent.click(screen.getByRole('tab', { name: 'Plan' }))
    await userEvent.click(screen.getByRole('tab', { name: 'Preview' }))
    await userEvent.click(await screen.findByRole('button', { name: 'Open preview in new tab' }))
    expect(wb.open).toHaveBeenCalledWith('r1', 's1', { url: 'http://localhost:8765', target: 'browser' })
  })

  it('Services lists the folder Makefile targets and runs one on this Mac', async () => {
    wb.services.makeTargets.mockResolvedValue({ hasMakefile: true, makeAvailable: true, file: 'Makefile', targets: [{ name: 'build', description: 'Build it', pinned: false }] })
    wb.services.runTarget.mockResolvedValue({ name: 'mk-build', status: 'running', command: 'make build', target: 'build' })
    render(<LocalSidePanel {...base} />)
    await userEvent.click(screen.getByRole('tab', { name: 'Services' }))
    expect(await screen.findByText('Build it')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Pin build' })).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Run build' }))
    expect(wb.services.runTarget).toHaveBeenCalledWith('s1', 'build')
  })

  it('Services explains how to add a Makefile when the folder has none', async () => {
    wb.services.makeTargets.mockResolvedValue({ hasMakefile: false, targets: [] })
    render(<LocalSidePanel {...base} />)
    await userEvent.click(screen.getByRole('tab', { name: 'Services' }))
    expect(await screen.findByText(LOCAL_NO_MAKEFILE)).toBeInTheDocument()
  })
})
