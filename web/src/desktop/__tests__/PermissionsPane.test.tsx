import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it } from 'vitest'

import { loadAutoApproveDefault } from '../desktopPrefs'
import PermissionsPane, { AUTO_APPROVE_WARNING } from '../settings/PermissionsPane'

describe('PermissionsPane', () => {
  beforeEach(() => { window.localStorage.clear() })

  it('defaults off and saves the auto-approve default with a warning', async () => {
    render(<PermissionsPane />)
    const sw = screen.getByRole('switch', { name: 'Auto-approve tools in new sessions' })
    expect(sw).toHaveAttribute('data-state', 'unchecked')
    expect(screen.queryByText(AUTO_APPROVE_WARNING)).toBeNull()
    await userEvent.click(sw)
    expect(loadAutoApproveDefault()).toBe(true)
    expect(screen.getByText(AUTO_APPROVE_WARNING)).toBeInTheDocument()
    await userEvent.click(sw)
    expect(loadAutoApproveDefault()).toBe(false)
    expect(screen.getByText(/shield button in the session header/)).toBeInTheDocument()
  })
})
