import { describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import type { CodeProject, CodeSetupStep } from '@/api/code'
import SetupSteps from '../SetupSteps'

const now = new Date().toISOString()

function step(id: CodeSetupStep['id'], partial: Partial<CodeSetupStep> = {}): CodeSetupStep {
  const titles: Record<CodeSetupStep['id'], string> = {
    understand: 'Understand the project', environment: 'Set up the environment', preview: 'Live preview',
    checks: 'Smoke checks and tests', refresh: 'Keep it fresh',
  }
  return { id, title: titles[id], status: 'pending', advice: 'recommended', reason: 'r-' + id, ...partial }
}

function project(setup: CodeProject['setup']): CodeProject {
  return {
    id: 'p1', slug: 'p', name: 'p', repoOwner: 'o', repoName: 'p', repoUrl: '', defaultBranch: 'main', private: true,
    currentEnv: 0, status: 'ready', steps: [], sessions: [], createdAt: now, updatedAt: now, setup,
  }
}

describe('SetupSteps', () => {
  it('lists the three steps with advice badges and a monorepo summary', () => {
    const p = project({
      repoMap: {
        fileCount: 10, shape: 'multi', hasAgentsMd: false, hasRecipe: false, hasStartScript: false,
        manifests: [{ path: '.', kind: 'go' }, { path: 'web', kind: 'node' }], languages: ['go', 'node'], composeServices: ['db'],
      },
      steps: [
        step('understand'), step('environment'), step('preview', { advice: 'optional' }),
      ],
    })
    render(<SetupSteps project={p} onStart={vi.fn()} onOpenSession={vi.fn()} />)
    for (const id of ['understand', 'environment', 'preview']) expect(screen.getByTestId(`setup-step-${id}`)).toBeInTheDocument()
    expect(screen.getByText('Get started')).toBeInTheDocument()
    expect(screen.getByText(/Code is ready — open a session/)).toBeInTheDocument()
    expect(screen.getByTestId('repo-summary')).toHaveTextContent('2 projects · go, node · 1 service')
    expect(within(screen.getByTestId('setup-step-understand')).getByText('Recommended')).toBeInTheDocument()
    expect(within(screen.getByTestId('setup-step-preview')).getByText('Optional')).toBeInTheDocument()
    expect(screen.queryByTestId('setup-step-checks')).toBeNull()
    expect(screen.queryByTestId('setup-step-refresh')).toBeNull()
  })

  it('marks the preview as not needed for a docs repo; the environment stays optional', () => {
    const p = project({
      repoMap: { fileCount: 3, shape: 'docs', hasAgentsMd: false, hasRecipe: false, hasStartScript: false },
      steps: [
        step('understand'), step('environment', { advice: 'optional' }), step('preview', { advice: 'not_needed' }),
      ],
    })
    render(<SetupSteps project={p} onStart={vi.fn()} onOpenSession={vi.fn()} />)
    expect(screen.getAllByText('Not needed for this repo')).toHaveLength(1)
    expect(within(screen.getByTestId('setup-step-environment')).getByText('Optional')).toBeInTheDocument()
    expect(screen.getByTestId('repo-summary')).toHaveTextContent('Documentation')
  })

  it('Start, Continue, Restart and Redo call back with the step or session', async () => {
    const onStart = vi.fn()
    const onOpenSession = vi.fn()
    const p = project({
      steps: [step('understand', { status: 'done' }), step('environment', { status: 'in_progress', sessionId: 's7' }), step('preview')],
    })
    render(<SetupSteps project={p} onStart={onStart} onOpenSession={onOpenSession} />)
    await userEvent.click(within(screen.getByTestId('setup-step-preview')).getByRole('button', { name: /Start/ }))
    expect(onStart).toHaveBeenCalledWith('preview')
    await userEvent.click(within(screen.getByTestId('setup-step-environment')).getByRole('button', { name: /Continue/ }))
    expect(onOpenSession).toHaveBeenCalledWith('s7')
    await userEvent.click(within(screen.getByTestId('setup-step-environment')).getByRole('button', { name: /Restart/ }))
    expect(onStart).toHaveBeenCalledWith('environment')
    await userEvent.click(within(screen.getByTestId('setup-step-understand')).getByRole('button', { name: /Redo/ }))
    expect(onStart).toHaveBeenCalledWith('understand')
  })

  it('disables actions while a step is starting and shows notes and map errors', () => {
    const p = project({
      repoMap: { fileCount: 0, shape: '', hasAgentsMd: false, hasRecipe: false, hasStartScript: false, error: 'fetch main: boom' },
      steps: [step('understand', { status: 'in_progress', note: 'Commit AGENTS.md first' })],
    })
    render(<SetupSteps project={p} onStart={vi.fn()} onOpenSession={vi.fn()} starting="understand" />)
    expect(screen.getByTestId('repo-map-error')).toHaveTextContent("Couldn't read the repository: fetch main: boom")
    expect(screen.getByTestId('setup-step-note')).toHaveTextContent('Commit AGENTS.md first')
    expect(within(screen.getByTestId('setup-step-understand')).getByRole('button', { name: /Restart/ })).toBeDisabled()
  })

  it('links the branch and pull request of the understand step', () => {
    render(<SetupSteps project={project({ steps: [step('understand', { status: 'done', branch: 'astonish/understand-ab', prUrl: 'https://gh/x/pull/2', prNumber: 2 })] })} onStart={vi.fn()} onOpenSession={vi.fn()} />)
    expect(screen.getByText('astonish/understand-ab')).toBeInTheDocument()
    expect(screen.getByTestId('setup-step-pr-understand')).toHaveAttribute('href', 'https://gh/x/pull/2')
  })

  it('shows no branch or pull request for a saved environment step', () => {
    render(<SetupSteps project={project({ steps: [step('environment', { status: 'done' })] })} onStart={vi.fn()} onOpenSession={vi.fn()} />)
    expect(screen.queryByTestId('setup-step-pr-environment')).toBeNull()
    expect(screen.queryByText(/astonish\//)).toBeNull()
  })

  it('explains when setup is unavailable', () => {
    render(<SetupSteps project={project(undefined)} onStart={vi.fn()} onOpenSession={vi.fn()} />)
    expect(screen.getByText("Setup steps aren't available for this project yet.")).toBeInTheDocument()
  })

  it('disables Start with the missing-secret reason', () => {
    render(<SetupSteps project={project({ steps: [step('environment')] })} onStart={vi.fn()} onOpenSession={vi.fn()} blockedReason="Provide 1 required secret: k" blockedTarget="project-secrets" />)
    expect(screen.getByTestId('setup-steps-blocked')).toHaveTextContent('Provide 1 required secret: k')
    const start = within(screen.getByTestId('setup-step-environment')).getByRole('button', { name: /Start/ })
    expect(start).toBeDisabled()
    expect(start).toHaveAttribute('title', 'Provide 1 required secret: k')
  })
})
