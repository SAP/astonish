import { fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import AgentWorkspaceLayout, { AGENT_PANEL_DEFAULT } from '../AgentWorkspaceLayout'

const KEY = 'test-agent-panel-width'

function renderLayout() {
  return render(
    <AgentWorkspaceLayout
      transcript={<div>t</div>}
      panelTabs={[{ id: 'a', label: 'A', render: () => <div>pane</div> }]}
      panelWidthKey={KEY}
    />,
  )
}

describe('AgentWorkspaceLayout panel width', () => {
  afterEach(() => window.localStorage.clear())

  it('starts 30% wider than the old 420px default', () => {
    expect(AGENT_PANEL_DEFAULT).toBe(546)
    renderLayout()
    expect(screen.getByTestId('agent-panel').style.width).toBe('546px')
  })

  it('ignores widths saved under the old key', () => {
    window.localStorage.setItem(KEY, '420')
    renderLayout()
    expect(screen.getByTestId('agent-panel').style.width).toBe('546px')
  })

  it('double-click always restores the default width', () => {
    window.localStorage.setItem(`${KEY}.v2`, '700')
    renderLayout()
    const panel = screen.getByTestId('agent-panel')
    expect(panel.style.width).toBe('700px')
    const edge = screen.getByRole('separator')
    fireEvent.doubleClick(edge)
    expect(panel.style.width).toBe('546px')
    expect(window.localStorage.getItem(`${KEY}.v2`)).toBeNull()
    fireEvent.doubleClick(edge)
    expect(panel.style.width).toBe('546px')
  })

  it('a dragged width is kept, and double-click resets it to the default', () => {
    vi.spyOn(Element.prototype, 'getBoundingClientRect').mockReturnValue(
      { left: 0, top: 0, right: 2000, bottom: 800, width: 2000, height: 800, x: 0, y: 0, toJSON: () => ({}) } as DOMRect,
    )
    renderLayout()
    const panel = screen.getByTestId('agent-panel')
    const edge = screen.getByRole('separator')
    expect(edge).toHaveAttribute('title', 'Drag to resize · double-click to reset')
    fireEvent.pointerDown(edge)
    fireEvent.pointerMove(window, { clientX: 1200 })
    fireEvent.pointerUp(window)
    expect(panel.style.width).toBe('800px')
    expect(window.localStorage.getItem(`${KEY}.v2`)).toBe('800')
    fireEvent.doubleClick(edge)
    expect(panel.style.width).toBe('546px')
    vi.restoreAllMocks()
  })
})
