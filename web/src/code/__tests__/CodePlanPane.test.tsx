import { describe, expect, it } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import CodePlanPane from '../CodePlanPane'

const context = '## Problem\nFleet is **obsolete**.\n\n- `pkg/fleet`: 42 files\n- a Studio view'
const plan = {
  type: 'plan' as const,
  goal: 'Remove Fleet',
  context,
  whatNotToDo: '- Do **not** touch `pkg/drill`',
  steps: [{ name: 'move', description: 'Move credential injection', status: 'pending' as const, details: '## Steps\n1. Create `pkg/credinject`' }],
}

describe('CodePlanPane markdown sections', () => {
  it('renders a section as markdown, with Source showing the text as written', async () => {
    render(<CodePlanPane plan={plan} visible />)
    await userEvent.click(screen.getByRole('button', { name: /Context/ }))
    const md = screen.getByTestId('plan-section-markdown')
    expect(within(md).getByRole('heading', { name: 'Problem' })).toBeInTheDocument()
    expect(within(md).getByText('obsolete').tagName).toBe('STRONG')
    expect(within(md).getAllByRole('listitem')).toHaveLength(2)
    expect(md).not.toHaveTextContent('## Problem')
    expect(screen.getByRole('button', { name: 'Preview' })).toHaveAttribute('aria-pressed', 'true')

    await userEvent.click(screen.getByRole('button', { name: 'Source' }))
    expect(screen.getByTestId('plan-section-raw').textContent).toBe(context)
    expect(screen.queryByTestId('plan-section-markdown')).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Preview' }))
    expect(screen.getByTestId('plan-section-markdown')).toBeInTheDocument()
  })

  it('renders step details as markdown too', async () => {
    render(<CodePlanPane plan={plan} visible />)
    await userEvent.click(screen.getByRole('button', { name: /Move credential injection/ }))
    const md = screen.getByTestId('plan-step-markdown')
    expect(within(md).getByRole('heading', { name: 'Steps' })).toBeInTheDocument()
    expect(within(md).getByText('pkg/credinject').tagName).toBe('CODE')
  })
})
