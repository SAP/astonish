import { describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import type { CodeSession, CodeStartup } from '@/api/code'
import SessionStartupOverlay from '../SessionStartupOverlay'

const base: CodeSession = { id: 's1', title: 't', status: 'starting', createdAt: '', updatedAt: '' }
const steps = (over: Partial<Record<string, string>> = {}): CodeStartup['steps'] => [
  { id: 'container', label: 'Starting container from Env v1', status: 'done' },
  { id: 'code', label: 'Getting the latest main', status: 'running' },
  { id: 'secrets', label: 'Applying project secrets', status: 'pending' },
  { id: 'ready', label: 'Ready', status: 'pending' },
].map(s => ({ ...s, status: (over[s.id] ?? s.status) })) as CodeStartup['steps']

describe('SessionStartupOverlay', () => {
  it('shows the steps while starting', () => {
    render(<SessionStartupOverlay session={{ ...base, startup: { steps: steps(), current: 'code', done: false } }} onRetry={vi.fn()} />)
    expect(screen.getByText('Starting your session')).toBeInTheDocument()
    expect(screen.getByText('Getting the latest main').closest('li')).toHaveAttribute('data-status', 'running')
    expect(screen.getByText('Starting container from Env v1').closest('li')).toHaveAttribute('data-status', 'done')
    expect(screen.getByText(/Nothing is built or run on start/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Retry/ })).not.toBeInTheDocument()
  })

  it('shows the failing step, its error and Retry', async () => {
    const onRetry = vi.fn().mockRejectedValueOnce(new Error('still broken')).mockResolvedValue(undefined)
    const startup: CodeStartup = { steps: steps({ code: 'failed' }), failedStep: 'code', error: 'clone failed', done: false }
    render(<SessionStartupOverlay session={{ ...base, status: 'error', error: 'clone failed', startup }} onRetry={onRetry} />)
    expect(screen.getByText('Session did not start')).toBeInTheDocument()
    expect(screen.getByRole('alert')).toHaveTextContent('Getting the latest main: clone failed')
    await userEvent.click(screen.getByRole('button', { name: /Retry/ }))
    expect(await screen.findByText('still broken')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /Retry/ }))
    await waitFor(() => expect(onRetry).toHaveBeenCalledTimes(2))
  })

  it('shows a generic spinner when starting without a startup block', () => {
    render(<SessionStartupOverlay session={base} onRetry={vi.fn()} />)
    expect(screen.getByText('Starting container…')).toBeInTheDocument()
  })

  it('renders nothing once ready', () => {
    const { container } = render(<SessionStartupOverlay session={{ ...base, status: 'running', startup: { steps: steps({ code: 'done', secrets: 'done', ready: 'done' }), done: true } }} onRetry={vi.fn()} />)
    expect(container).toBeEmptyDOMElement()
  })
})
