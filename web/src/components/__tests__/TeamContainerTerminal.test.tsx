import { describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'

vi.mock('../SandboxTerminal', () => ({
  default: ({ wsUrl, banner }: { wsUrl: string; banner?: string }) => <div data-testid="terminal" data-banner={banner}>{wsUrl}</div>,
}))
vi.mock('../../api/sandbox', () => ({ getTeamTerminalWsUrl: (slug: string) => `ws://host/api/teams/${slug}/terminal` }))

import TeamContainerTerminal from '../TeamContainerTerminal'

describe('TeamContainerTerminal', () => {
  it('connects the shared terminal to the team container URL', () => {
    render(<TeamContainerTerminal teamSlug="eng" theme="dark" />)
    const term = screen.getByTestId('terminal')
    expect(term.textContent).toBe('ws://host/api/teams/eng/terminal')
    expect(term.getAttribute('data-banner')).toBe('Connected to team container')
  })
})
