import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

vi.mock('@/api/code', async orig => ({
  ...(await orig<typeof import('@/api/code')>()),
  fetchCodePorts: vi.fn(),
}))

import { fetchCodePorts } from '@/api/code'
import PreviewPane from '../PreviewPane'

const port = { port: 8765, url: 'http://localhost:8765', previewUrl: 'http://localhost:8765' }

describe('PreviewPane', () => {
  beforeEach(() => { vi.resetAllMocks() })
  afterEach(() => { vi.restoreAllMocks() })

  it('scans with the Code Cloud API by default and shows the default texts', async () => {
    vi.mocked(fetchCodePorts).mockResolvedValue({ status: 'ok', ports: [] })
    render(<PreviewPane sessionId="s1" visible refreshSignal={0} />)
    expect(await screen.findByText('No app running yet')).toBeInTheDocument()
    expect(screen.getByText('When the agent starts a server it appears here automatically.')).toBeInTheDocument()
    expect(fetchCodePorts).toHaveBeenCalledWith('s1')
  })

  it('default scan error text', async () => {
    vi.mocked(fetchCodePorts).mockRejectedValue(new Error('boom'))
    render(<PreviewPane sessionId="s1" visible refreshSignal={0} />)
    expect(await screen.findByText('Could not scan the container for running apps.')).toBeInTheDocument()
  })

  it('default Open in new tab uses window.open', async () => {
    vi.mocked(fetchCodePorts).mockResolvedValue({ status: 'ok', ports: [port] })
    const open = vi.spyOn(window, 'open').mockReturnValue(null)
    render(<PreviewPane sessionId="s1" visible refreshSignal={0} />)
    await userEvent.click(await screen.findByRole('button', { name: 'Open preview in new tab' }))
    expect(open).toHaveBeenCalledWith('http://localhost:8765', '_blank', 'noopener')
  })

  it('uses an injected scan, openExternal and texts', async () => {
    const scan = vi.fn().mockResolvedValue({ status: 'ok', ports: [] })
    render(<PreviewPane sessionId="s1" visible refreshSignal={0} scan={scan} emptyText="Start a server in this folder." />)
    expect(await screen.findByText('Start a server in this folder.')).toBeInTheDocument()
    expect(scan).toHaveBeenCalledWith('s1')
    expect(fetchCodePorts).not.toHaveBeenCalled()
  })

  it('injected scan error text and openExternal', async () => {
    const failing = vi.fn().mockRejectedValue(new Error('no lsof'))
    const { unmount } = render(<PreviewPane sessionId="s1" visible refreshSignal={0} scan={failing} scanErrorText="lsof is required." />)
    expect(await screen.findByText('lsof is required.')).toBeInTheDocument()
    unmount()

    const openExternal = vi.fn()
    const open = vi.spyOn(window, 'open').mockReturnValue(null)
    render(<PreviewPane sessionId="s1" visible refreshSignal={0} scan={vi.fn().mockResolvedValue({ status: 'ok', ports: [port] })} openExternal={openExternal} />)
    await waitFor(() => expect(screen.getByTitle('Preview of port 8765')).toHaveAttribute('src', 'http://localhost:8765'))
    await userEvent.click(screen.getByRole('button', { name: 'Open preview in new tab' }))
    expect(openExternal).toHaveBeenCalledWith(port)
    expect(open).not.toHaveBeenCalled()
  })
})
