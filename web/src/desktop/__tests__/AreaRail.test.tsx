import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'

import AreaRail, { DesktopArea } from '../AreaRail'

describe('AreaRail', () => {
  it('marks the current area and switches on click', async () => {
    const onChange = vi.fn()
    render(<AreaRail area={DesktopArea.Code} onChange={onChange} />)
    expect(screen.getByRole('navigation', { name: 'Areas' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Code' })).toHaveAttribute('aria-current', 'page')
    expect(screen.getByRole('button', { name: 'Platform' })).not.toHaveAttribute('aria-current')
    expect(screen.getByRole('button', { name: 'Platform' })).toHaveAttribute('title', 'Platform (⌘2)')
    await userEvent.click(screen.getByRole('button', { name: 'Platform' }))
    expect(onChange).toHaveBeenCalledWith(DesktopArea.Platform)
  })

  it('shows a dot on Platform while a chat works there and another area is shown', () => {
    const { rerender } = render(<AreaRail area={DesktopArea.Code} onChange={vi.fn()} platformBusy />)
    expect(screen.getByLabelText('A chat is working')).toBeInTheDocument()
    rerender(<AreaRail area={DesktopArea.Platform} onChange={vi.fn()} platformBusy />)
    expect(screen.queryByLabelText('A chat is working')).toBeNull()
  })
})
