import { describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import BrowserPane from '../BrowserPane'

const ready = { state: 'running', view_available: true, proxy_url: '/api/browser/vnc/s1/' }

describe('BrowserPane', () => {
  it('starts the browser when the tab opens and shows the live view', async () => {
    const api = { start: vi.fn().mockResolvedValue(ready), status: vi.fn().mockResolvedValue(ready) }
    render(<BrowserPane sessionId="s1" visible api={api} />)
    expect(screen.getByText('Starting the container browser…')).toBeInTheDocument()
    const frame = await screen.findByTitle('Container browser')
    expect(frame.getAttribute('src')).toContain('/api/browser/vnc/s1/')
    expect(frame.getAttribute('src')).toContain('resize=scale')
    expect(api.start).toHaveBeenCalledWith('s1')
  })

  it('does not start while hidden or paused', () => {
    const api = { start: vi.fn().mockResolvedValue(ready), status: vi.fn().mockResolvedValue(ready) }
    const { rerender } = render(<BrowserPane sessionId="s1" visible={false} api={api} />)
    rerender(<BrowserPane sessionId="s1" visible running={false} api={api} />)
    expect(api.start).not.toHaveBeenCalled()
    expect(screen.getByText('Session paused')).toBeInTheDocument()
  })

  it('shows a start error and retries', async () => {
    const api = { start: vi.fn().mockRejectedValueOnce(new Error('KasmVNC is required')).mockResolvedValue(ready), status: vi.fn().mockResolvedValue(ready) }
    render(<BrowserPane sessionId="s1" visible api={api} />)
    expect(await screen.findByRole('alert')).toHaveTextContent('KasmVNC is required')
    await userEvent.click(screen.getByRole('button', { name: /Try again/ }))
    await waitFor(() => expect(api.start).toHaveBeenCalledTimes(2))
    expect(await screen.findByTitle('Container browser')).toBeInTheDocument()
  })
})
