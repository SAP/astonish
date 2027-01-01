import { describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

vi.mock('../CodeSessionView', () => ({ default: ({ session }: { session: { id: string } }) => <div data-testid="session-view">{session.id}</div> }))
vi.mock('../ProjectView', () => ({ default: ({ projectId }: { projectId: string }) => <div data-testid="project-view">{projectId}</div> }))
vi.mock('../ImportProjectView', () => ({ default: () => <div data-testid="import-view" /> }))
vi.mock('../ProcessStudio', () => ({ default: ({ packId }: { packId: string }) => <div data-testid="process-studio">{packId}</div> }))
vi.mock('../CodeHome', () => ({
  default: ({ onImport, onStart, starting }: { onImport: () => void; onStart: (r: unknown) => void; starting: boolean }) => (
    <div data-testid="code-home" data-starting={String(starting)}>
      <button type="button" onClick={onImport}>Import</button>
      <button type="button" onClick={() => onStart({ text: 'go', mode: 'normal', autoApprove: false })}>Start</button>
    </div>
  ),
}))

import type { CodeSession } from '@/api/code'
import CodeCloudMain from '../CodeCloudMain'
import type { CodeCloudData } from '../useCodeCloud'

const now = new Date().toISOString()
const s1: CodeSession = { id: 's1', title: 'One', status: 'running', createdAt: now, updatedAt: now }

function data(extra: Partial<CodeCloudData> = {}): CodeCloudData {
  return {
    sessions: [s1], projects: [], projectsLoading: false, loading: false, listError: null, starting: false, startError: null,
    dismissStartError: vi.fn(), start: vi.fn().mockResolvedValue(undefined), newProjectSession: vi.fn(), refresh: vi.fn(),
    refreshAll: vi.fn(), refreshProjects: vi.fn().mockResolvedValue(undefined), retryList: vi.fn(), missing: false,
    lookupError: null, retryLookup: vi.fn(), ...extra,
  }
}

const base = { theme: 'dark' as const, onNavigate: vi.fn() }

describe('CodeCloudMain', () => {
  it('shows the session view for an open session', () => {
    render(<CodeCloudMain {...base} data={data({ activeSession: s1 })} sessionId="s1" />)
    expect(screen.getByTestId('session-view')).toHaveTextContent('s1')
  })

  it('shows the loading placeholder, then not found', () => {
    const { rerender } = render(<CodeCloudMain {...base} data={data()} sessionId="sX" />)
    expect(screen.getByText('Loading session…')).toBeInTheDocument()
    rerender(<CodeCloudMain {...base} data={data({ missing: true })} sessionId="sX" />)
    expect(screen.getByText('Session not found')).toBeInTheDocument()
  })

  it('shows a lookup error with Retry instead of not found', async () => {
    const d = data({ lookupError: 'insufficient_scope' })
    render(<CodeCloudMain {...base} data={d} sessionId="sX" />)
    expect(screen.getByText("Couldn't load the session: insufficient_scope")).toBeInTheDocument()
    expect(screen.queryByText('Session not found')).not.toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(d.retryLookup).toHaveBeenCalledTimes(1)
  })

  it('shows the project page, import and Process Studio', () => {
    const { rerender } = render(<CodeCloudMain {...base} data={data()} sessionId="" projectId="p1" />)
    expect(screen.getByTestId('project-view')).toHaveTextContent('p1')
    rerender(<CodeCloudMain {...base} data={data()} sessionId="" subView="import" />)
    expect(screen.getByTestId('import-view')).toBeInTheDocument()
    rerender(<CodeCloudMain {...base} data={data()} sessionId="" subView="processes" subKey="pk1" />)
    expect(screen.getByTestId('process-studio')).toHaveTextContent('pk1')
  })

  it('shows the home and wires start and import', async () => {
    const onNavigate = vi.fn()
    const d = data({ starting: true })
    render(<CodeCloudMain {...base} onNavigate={onNavigate} data={d} sessionId="" />)
    expect(screen.getByTestId('code-home')).toHaveAttribute('data-starting', 'true')
    await userEvent.click(screen.getByRole('button', { name: 'Start' }))
    expect(d.start).toHaveBeenCalledWith({ text: 'go', mode: 'normal', autoApprove: false })
    await userEvent.click(screen.getByRole('button', { name: 'Import' }))
    expect(onNavigate).toHaveBeenCalledWith('/code/import')
  })
})
