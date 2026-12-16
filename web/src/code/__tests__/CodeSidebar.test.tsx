import { describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import CodeSidebar from '../CodeSidebar'
import type { CodeSession } from '@/api/code'

const now = new Date().toISOString()

function session(partial: Partial<CodeSession> & Pick<CodeSession, 'id' | 'title' | 'status'>): CodeSession {
  return { createdAt: now, updatedAt: now, ...partial }
}

describe('CodeSidebar', () => {
  it('shows the brand row and empty state', () => {
    render(<CodeSidebar sessions={[]} loading={false} activeId="" onNavigate={vi.fn()} />)
    expect(screen.getByText('Astonish Code')).toBeInTheDocument()
    expect(screen.getByText('Cloud')).toBeInTheDocument()
    expect(screen.getByText('No sessions yet')).toBeInTheDocument()
    expect(screen.getByText(/spins up a container/)).toBeInTheDocument()
  })

  it('shows skeleton rows while loading', () => {
    render(<CodeSidebar sessions={[]} loading activeId="" onNavigate={vi.fn()} />)
    expect(screen.getByTestId('code-sessions-loading')).toBeInTheDocument()
    expect(screen.queryByText('No sessions yet')).not.toBeInTheDocument()
  })

  it('shows an error with Retry', async () => {
    const onRetry = vi.fn()
    render(<CodeSidebar sessions={[]} loading={false} error="boom" activeId="" onNavigate={vi.fn()} onRetry={onRetry} />)
    await userEvent.click(screen.getByRole('button', { name: /Retry/ }))
    expect(onRetry).toHaveBeenCalledOnce()
  })

  it('lists sessions with status aria-labels and highlights the active one', async () => {
    const onNavigate = vi.fn()
    const sessions = [
      session({ id: 'a', title: 'Todo app', status: 'running' }),
      session({ id: 'b', title: 'Blog', status: 'paused' }),
      session({ id: 'c', title: 'Broken', status: 'error' }),
      session({ id: 'd', title: 'Fresh', status: 'starting' }),
      session({ id: 'e', title: 'Busy', status: 'running', isRunning: true }),
    ]
    render(<CodeSidebar sessions={sessions} loading={false} activeId="b" onNavigate={onNavigate} />)

    expect(screen.getByRole('button', { name: 'session Todo app running' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'session Broken error' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'session Fresh starting' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'session Busy working' })).toBeInTheDocument()
    const active = screen.getByRole('button', { name: 'session Blog paused' })
    expect(active).toHaveAttribute('aria-current', 'page')
    expect(active.className).toContain('bg-[color:var(--item-active)]')
    expect(screen.getByText('5')).toBeInTheDocument()
    expect(screen.getAllByText('just now').length).toBe(5)

    await userEvent.click(screen.getByRole('button', { name: 'session Todo app running' }))
    expect(onNavigate).toHaveBeenCalledWith('/code/s/a')
  })

  it('New session navigates to /code', async () => {
    const onNavigate = vi.fn()
    render(<CodeSidebar sessions={[]} loading={false} activeId="x" onNavigate={onNavigate} />)
    await userEvent.click(screen.getByRole('button', { name: /New session/ }))
    expect(onNavigate).toHaveBeenCalledWith('/code')
  })
})
