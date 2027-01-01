import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

vi.mock('@/api/code', async orig => ({
  ...(await orig<typeof import('@/api/code')>()),
  fetchCodePorts: vi.fn(),
}))

import { fetchCodePorts } from '@/api/code'
import PreviewPane from '../PreviewPane'
import { resetCodeHost, setCodeHost } from '../codeHost'
import { setCodePreviewResolver, type PreviewSource } from '../previewSource'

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

  it('without a resolver keeps the token exchange (token URL, then plain URL, Reload re-exchanges)', async () => {
    const tokened = { port: 5173, url: 'http://p-5173.x/', previewUrl: 'http://p-5173.x/__astonish_preview?t=1' }
    vi.mocked(fetchCodePorts).mockResolvedValue({ status: 'ok', ports: [tokened] })
    render(<PreviewPane sessionId="s1" visible refreshSignal={0} />)
    const frame = await screen.findByTitle('Preview of port 5173')
    expect(frame).toHaveAttribute('src', tokened.previewUrl)
    fireEvent.load(frame)
    await waitFor(() => expect(screen.getByTitle('Preview of port 5173')).toHaveAttribute('src', tokened.url))
    await userEvent.click(screen.getByRole('button', { name: 'Reload preview' }))
    expect(screen.getByTitle('Preview of port 5173')).toHaveAttribute('src', tokened.previewUrl)
  })

  describe('with a preview resolver', () => {
    const cloud = { port: 5173, url: 'http://p-5173.x/', previewUrl: 'http://p-5173.x/__astonish_preview?t=1' }
    const calls: Array<{ sessionId: string; port: number; resolve: (s: PreviewSource) => void; reject: (e: Error) => void }> = []
    beforeEach(() => {
      calls.length = 0
      setCodePreviewResolver((sessionId, p) => new Promise<PreviewSource>((resolve, reject) => { calls.push({ sessionId, port: p.port, resolve, reject }) }))
      vi.mocked(fetchCodePorts).mockResolvedValue({ status: 'ok', ports: [cloud] })
    })
    afterEach(() => { setCodePreviewResolver(null); resetCodeHost() })

    it('shows Connecting, then the resolved src; the address bar keeps the port URL', async () => {
      render(<PreviewPane sessionId="s1" visible refreshSignal={0} />)
      expect(await screen.findByTestId('preview-resolving')).toHaveTextContent('Connecting to the preview…')
      expect(screen.queryByTitle('Preview of port 5173')).toBeNull()
      expect(calls[0]).toMatchObject({ sessionId: 's1', port: 5173 })
      await act(async () => { calls[0].resolve({ src: 'http://127.0.0.1:50001/', external: 'http://127.0.0.1:50001/' }) })
      expect(screen.getByTitle('Preview of port 5173')).toHaveAttribute('src', 'http://127.0.0.1:50001/')
      expect(screen.getByText('http://p-5173.x/')).toBeInTheDocument()
      // A load never switches to the plain preview-host URL.
      fireEvent.load(screen.getByTitle('Preview of port 5173'))
      expect(screen.getByTitle('Preview of port 5173')).toHaveAttribute('src', 'http://127.0.0.1:50001/')
    })

    it('shows an error with Retry, which resolves again', async () => {
      render(<PreviewPane sessionId="s1" visible refreshSignal={0} />)
      await waitFor(() => expect(calls).toHaveLength(1))
      await act(async () => { calls[0].reject(new Error('Sign in again')) })
      expect(screen.getByTestId('preview-error')).toHaveTextContent("Couldn't open the preview: Sign in again")
      await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
      expect(calls).toHaveLength(2)
      expect(screen.getByTestId('preview-resolving')).toBeInTheDocument()
      await act(async () => { calls[1].resolve({ src: 'http://127.0.0.1:2/', external: 'http://127.0.0.1:2/' }) })
      expect(screen.getByTitle('Preview of port 5173')).toHaveAttribute('src', 'http://127.0.0.1:2/')
    })

    it('Reload resolves again and drops the old src', async () => {
      render(<PreviewPane sessionId="s1" visible refreshSignal={0} />)
      await waitFor(() => expect(calls).toHaveLength(1))
      await act(async () => { calls[0].resolve({ src: 'http://127.0.0.1:1/', external: 'http://127.0.0.1:1/' }) })
      await userEvent.click(screen.getByRole('button', { name: 'Reload preview' }))
      expect(calls).toHaveLength(2)
      expect(screen.queryByTitle('Preview of port 5173')).toBeNull()
    })

    it('Open in new tab uses the host opener with the external address', async () => {
      const openExternal = vi.fn()
      setCodeHost({ openExternal })
      const open = vi.spyOn(window, 'open').mockReturnValue(null)
      render(<PreviewPane sessionId="s1" visible refreshSignal={0} />)
      await waitFor(() => expect(calls).toHaveLength(1))
      await act(async () => { calls[0].resolve({ src: 'http://127.0.0.1:1/', external: 'http://127.0.0.1:1/ext' }) })
      await userEvent.click(screen.getByRole('button', { name: 'Open preview in new tab' }))
      expect(openExternal).toHaveBeenCalledWith('http://127.0.0.1:1/ext')
      expect(open).not.toHaveBeenCalled()
    })

    it('Open in new tab falls back to window.open without a host opener', async () => {
      const open = vi.spyOn(window, 'open').mockReturnValue(null)
      render(<PreviewPane sessionId="s1" visible refreshSignal={0} />)
      await waitFor(() => expect(calls).toHaveLength(1))
      await act(async () => { calls[0].resolve({ src: 'http://127.0.0.1:1/', external: 'http://127.0.0.1:1/ext' }) })
      await userEvent.click(screen.getByRole('button', { name: 'Open preview in new tab' }))
      expect(open).toHaveBeenCalledWith('http://127.0.0.1:1/ext', '_blank', 'noopener')
    })

    it('is not used by a pane with an injected scan (Local Code)', async () => {
      const scan = vi.fn().mockResolvedValue({ status: 'ok', ports: [port] })
      render(<PreviewPane sessionId="s1" visible refreshSignal={0} scan={scan} />)
      await waitFor(() => expect(screen.getByTitle('Preview of port 8765')).toHaveAttribute('src', 'http://localhost:8765'))
      expect(calls).toHaveLength(0)
    })
  })
})
