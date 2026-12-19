import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

const listCodeServices = vi.fn()
const controlCodeService = vi.fn()
const fetchCodeServiceLogs = vi.fn()
vi.mock('@/api/code', async (orig) => ({
  ...(await orig<typeof import('@/api/code')>()),
  listCodeServices: (...a: unknown[]) => listCodeServices(...a),
  controlCodeService: (...a: unknown[]) => controlCodeService(...a),
  fetchCodeServiceLogs: (...a: unknown[]) => fetchCodeServiceLogs(...a),
}))

import ServicesPane from '../ServicesPane'

const running = { name: 'web', status: 'running', command: 'python3 -m http.server 8765', pid: 42, port: 8765, startedAt: String(Math.floor(Date.now() / 1000) - 90) }

describe('ServicesPane', () => {
  beforeEach(() => {
    listCodeServices.mockReset()
    controlCodeService.mockReset()
    fetchCodeServiceLogs.mockReset()
  })

  it('shows the empty state', async () => {
    listCodeServices.mockResolvedValue([])
    render(<ServicesPane sessionId="s1" visible />)
    expect(await screen.findByText('No services yet')).toBeInTheDocument()
    expect(screen.getByText(/start-services.sh appear here/)).toBeInTheDocument()
  })

  it('lists services with status, port, pid and the right buttons', async () => {
    listCodeServices.mockResolvedValue([running, { name: 'worker', status: 'exited', command: 'false', exitCode: 1 }, { name: 'db', status: 'stopped', command: 'pg' }])
    render(<ServicesPane sessionId="s1" visible />)
    const row = await screen.findByTestId('service-web')
    expect(row).toHaveTextContent(':8765')
    expect(row).toHaveTextContent('pid 42')
    expect(row).toHaveTextContent('up 1m')
    expect(screen.getByRole('button', { name: 'Stop web' })).toBeInTheDocument()
    expect(screen.getByTestId('service-worker')).toHaveTextContent('exited 1')
    expect(screen.getByRole('button', { name: 'Start worker' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Start db' })).toBeInTheDocument()
  })

  it('restarts through the API and reloads', async () => {
    listCodeServices.mockResolvedValue([running])
    controlCodeService.mockResolvedValue({ ...running, pid: 43 })
    render(<ServicesPane sessionId="s1" visible />)
    await userEvent.click(await screen.findByRole('button', { name: 'Restart web' }))
    expect(controlCodeService).toHaveBeenCalledWith('s1', 'web', 'restart')
    await waitFor(() => expect(listCodeServices.mock.calls.length).toBeGreaterThanOrEqual(2))
  })

  it('shows an inline error when an action fails', async () => {
    listCodeServices.mockResolvedValue([running])
    controlCodeService.mockRejectedValue(new Error('stop failed'))
    render(<ServicesPane sessionId="s1" visible />)
    await userEvent.click(await screen.findByRole('button', { name: 'Stop web' }))
    expect(await screen.findByText('stop failed')).toBeInTheDocument()
  })

  it('shows a load error with Retry', async () => {
    listCodeServices.mockRejectedValueOnce(new Error('boom')).mockResolvedValue([])
    render(<ServicesPane sessionId="s1" visible />)
    expect(await screen.findByText(/Could not load services: boom/)).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(await screen.findByText('No services yet')).toBeInTheDocument()
  })

  it('opens the logs', async () => {
    listCodeServices.mockResolvedValue([running])
    fetchCodeServiceLogs.mockResolvedValue('Serving HTTP on 0.0.0.0 port 8765')
    render(<ServicesPane sessionId="s1" visible />)
    await userEvent.click(await screen.findByRole('button', { name: 'Logs of web' }))
    expect(await screen.findByTestId('service-log-web')).toHaveTextContent('Serving HTTP')
    expect(fetchCodeServiceLogs).toHaveBeenCalledWith('s1', 'web', 200)
  })
})
