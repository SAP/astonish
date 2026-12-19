import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

const listCodeServices = vi.fn()
const controlCodeService = vi.fn()
const fetchCodeServiceLogs = vi.fn()
const fetchMakeTargets = vi.fn()
const runMakeTarget = vi.fn()
const setPinnedTargets = vi.fn()
vi.mock('@/api/code', async (orig) => ({
  ...(await orig<typeof import('@/api/code')>()),
  listCodeServices: (...a: unknown[]) => listCodeServices(...a),
  controlCodeService: (...a: unknown[]) => controlCodeService(...a),
  fetchCodeServiceLogs: (...a: unknown[]) => fetchCodeServiceLogs(...a),
  fetchMakeTargets: (...a: unknown[]) => fetchMakeTargets(...a),
  runMakeTarget: (...a: unknown[]) => runMakeTarget(...a),
  setPinnedTargets: (...a: unknown[]) => setPinnedTargets(...a),
}))

import ServicesPane from '../ServicesPane'

const now = Math.floor(Date.now() / 1000)
const serveSvc = { name: 'mk-serve', status: 'running', command: "make 'serve'", pid: 42, port: 8765, startedAt: String(now - 90), target: 'serve', kind: 'make' }
const buildSvc = { name: 'mk-build', status: 'exited', command: "make 'build'", exitCode: 0, startedAt: String(now - 30), finishedAt: String(now - 18), target: 'build', kind: 'make' }
const failSvc = { name: 'mk-fail', status: 'exited', command: "make 'fail'", exitCode: 3, startedAt: String(now - 20), finishedAt: String(now - 8), target: 'fail', kind: 'make' }
const targets = (over: Record<string, unknown> = {}) => ({
  hasMakefile: true,
  makeAvailable: true,
  file: 'Makefile',
  targets: [
    { name: 'build', description: 'Build it', pinned: false },
    { name: 'fail', pinned: false },
    { name: 'serve', description: 'Serve the page', pinned: true },
  ],
  ...over,
})

describe('ServicesPane', () => {
  beforeEach(() => {
    listCodeServices.mockReset().mockResolvedValue([])
    controlCodeService.mockReset()
    fetchCodeServiceLogs.mockReset()
    fetchMakeTargets.mockReset()
    runMakeTarget.mockReset()
    setPinnedTargets.mockReset()
  })

  it('shows the loading skeleton', () => {
    fetchMakeTargets.mockReturnValue(new Promise(() => {}))
    render(<ServicesPane sessionId="s1" visible />)
    expect(screen.getByTestId('services-loading')).toBeInTheDocument()
  })

  it('shows No Makefile pointing to the environment setup step', async () => {
    fetchMakeTargets.mockResolvedValue({ hasMakefile: false, targets: [] })
    render(<ServicesPane sessionId="s1" visible />)
    expect(await screen.findByText('No Makefile')).toBeInTheDocument()
    expect(screen.getByText(/Set up the environment/)).toBeInTheDocument()
    expect(screen.queryByText(/start-services/)).toBeNull()
  })

  it('shows a Makefile without targets', async () => {
    fetchMakeTargets.mockResolvedValue(targets({ targets: [] }))
    render(<ServicesPane sessionId="s1" visible />)
    expect(await screen.findByText('The Makefile has no targets.')).toBeInTheDocument()
  })

  it('shows a load error with Retry', async () => {
    fetchMakeTargets.mockRejectedValueOnce(new Error('boom')).mockResolvedValue(targets())
    render(<ServicesPane sessionId="s1" visible />)
    expect(await screen.findByText(/Could not load Makefile targets: boom/)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(await screen.findByTestId('target-build')).toBeInTheDocument()
  })

  it('lists every target with its description and a Run button', async () => {
    fetchMakeTargets.mockResolvedValue(targets())
    render(<ServicesPane sessionId="s1" visible />)
    const build = await screen.findByTestId('target-build')
    expect(build).toHaveTextContent('Build it')
    expect(screen.getByTestId('target-serve')).toHaveTextContent('Serve the page')
    expect(screen.getByRole('button', { name: 'Run build' })).toBeEnabled()
    expect(screen.getByRole('button', { name: 'Run fail' })).toBeEnabled()
    expect(screen.queryByRole('button', { name: 'Logs of build' })).toBeNull()
  })

  it('runs a target and reloads', async () => {
    fetchMakeTargets.mockResolvedValue(targets())
    runMakeTarget.mockResolvedValue(buildSvc)
    render(<ServicesPane sessionId="s1" visible />)
    await userEvent.click(await screen.findByRole('button', { name: 'Run build' }))
    expect(runMakeTarget).toHaveBeenCalledWith('s1', 'build')
    await waitFor(() => expect(fetchMakeTargets.mock.calls.length).toBeGreaterThanOrEqual(2))
  })

  it('shows tasks with ✓/✗ and duration, and services running with port, Stop and Restart', async () => {
    fetchMakeTargets.mockResolvedValue(targets({
      targets: [
        { name: 'build', description: 'Build it', pinned: false, service: buildSvc },
        { name: 'fail', pinned: false, service: failSvc },
        { name: 'serve', description: 'Serve the page', pinned: true, service: serveSvc },
      ],
    }))
    render(<ServicesPane sessionId="s1" visible />)
    expect(await screen.findByTestId('target-build')).toHaveTextContent('✓ done in 12s')
    expect(screen.getByTestId('target-fail')).toHaveTextContent('✗ exit 3 · 12s')
    const serve = screen.getByTestId('target-serve')
    expect(serve).toHaveTextContent('running · up 1m')
    expect(serve).toHaveTextContent(':8765')
    expect(screen.queryByRole('button', { name: 'Run serve' })).toBeNull()
    controlCodeService.mockResolvedValue(serveSvc)
    await userEvent.click(screen.getByRole('button', { name: 'Restart serve' }))
    expect(controlCodeService).toHaveBeenCalledWith('s1', 'mk-serve', 'restart')
    await userEvent.click(screen.getByRole('button', { name: 'Stop serve' }))
    expect(controlCodeService).toHaveBeenCalledWith('s1', 'mk-serve', 'stop')
    // Rerun a finished task.
    runMakeTarget.mockResolvedValue(buildSvc)
    await userEvent.click(screen.getByRole('button', { name: 'Run build' }))
    expect(runMakeTarget).toHaveBeenCalledWith('s1', 'build')
  })

  it('opens the log of a target run', async () => {
    fetchMakeTargets.mockResolvedValue(targets({ targets: [{ name: 'build', pinned: false, service: buildSvc }] }))
    fetchCodeServiceLogs.mockResolvedValue('built')
    render(<ServicesPane sessionId="s1" visible />)
    await userEvent.click(await screen.findByRole('button', { name: 'Logs of build' }))
    expect(await screen.findByTestId('service-log-mk-build')).toHaveTextContent('built')
    expect(fetchCodeServiceLogs).toHaveBeenCalledWith('s1', 'mk-build', 200)
  })

  it('shows a run error inline on the row', async () => {
    fetchMakeTargets.mockResolvedValue(targets())
    runMakeTarget.mockRejectedValue(new Error('run failed'))
    render(<ServicesPane sessionId="s1" visible />)
    await userEvent.click(await screen.findByRole('button', { name: 'Run fail' }))
    expect(await screen.findByText('run failed')).toBeInTheDocument()
  })

  it('pins a target only when bound to a project', async () => {
    fetchMakeTargets.mockResolvedValue(targets())
    const { unmount } = render(<ServicesPane sessionId="s1" visible />)
    await screen.findByTestId('target-build')
    expect(screen.queryByRole('button', { name: 'Pin build' })).toBeNull()
    unmount()

    setPinnedTargets.mockResolvedValue({})
    const onPinsChanged = vi.fn()
    render(<ServicesPane sessionId="s1" visible projectId="p1" onPinsChanged={onPinsChanged} />)
    expect(await screen.findByRole('button', { name: 'Unpin serve' })).toHaveAttribute('aria-pressed', 'true')
    await userEvent.click(screen.getByRole('button', { name: 'Pin build' }))
    expect(setPinnedTargets).toHaveBeenCalledWith('p1', ['serve', 'build'])
    await waitFor(() => expect(onPinsChanged).toHaveBeenCalledWith(['serve', 'build']))
    expect(screen.getByRole('button', { name: 'Unpin build' })).toHaveAttribute('aria-pressed', 'true')
  })

  it('reverts a pin when saving fails', async () => {
    fetchMakeTargets.mockResolvedValue(targets())
    setPinnedTargets.mockRejectedValue(new Error('nope'))
    render(<ServicesPane sessionId="s1" visible projectId="p1" />)
    await userEvent.click(await screen.findByRole('button', { name: 'Pin build' }))
    expect(await screen.findByText(/Could not save pinned targets: nope/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Pin build' })).toHaveAttribute('aria-pressed', 'false')
  })

  it('shows other services without a target separately', async () => {
    fetchMakeTargets.mockResolvedValue(targets())
    listCodeServices.mockResolvedValue([serveSvc, { name: 'web', status: 'running', command: 'python3 -m http.server 9000', pid: 7, port: 9000, startedAt: String(now - 10) }])
    render(<ServicesPane sessionId="s1" visible />)
    const web = await screen.findByTestId('service-web')
    expect(web).toHaveTextContent(':9000')
    expect(screen.getByRole('region', { name: 'Other services' })).toBeInTheDocument()
    expect(screen.queryByTestId('service-mk-serve')).toBeNull()
  })
})
