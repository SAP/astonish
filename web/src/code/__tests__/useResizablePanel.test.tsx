import { act, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import useResizablePanel, { PANEL_DEFAULT_SHARE, PANEL_MIN, defaultPanelWidth } from '../useResizablePanel'

const KEY = 'test-panel'
let bodyWidth = 1000

function Harness() {
  const { width, bodyRef, startResize, resetWidth } = useResizablePanel(KEY)
  return (
    <div ref={bodyRef} data-testid="body">
      <div role="separator" aria-label="edge" onPointerDown={startResize} onDoubleClick={resetWidth} />
      <output aria-label="width">{Math.round(width)}</output>
    </div>
  )
}

describe('useResizablePanel', () => {
  beforeEach(() => {
    window.localStorage.clear()
    bodyWidth = 1000
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(() => ({
      width: bodyWidth, right: bodyWidth, left: 0, top: 0, bottom: 800, height: 800, x: 0, y: 0, toJSON: () => ({}),
    }) as DOMRect)
  })
  afterEach(() => vi.restoreAllMocks())

  it('starts at the default share of the body (15% under the old wide size)', () => {
    render(<Harness />)
    expect(PANEL_DEFAULT_SHARE).toBeCloseTo(0.4675)
    expect(screen.getByLabelText('width')).toHaveTextContent(String(defaultPanelWidth(1000)))
    expect(defaultPanelWidth(1000)).toBe(468)
    expect(defaultPanelWidth(400)).toBe(PANEL_MIN)
  })

  it('keeps a dragged width, and double-click returns to the default', () => {
    render(<Harness />)
    const edge = screen.getByRole('separator', { name: 'edge' })
    fireEvent.pointerDown(edge)
    act(() => {
      window.dispatchEvent(new MouseEvent('pointermove', { clientX: 400 }) as PointerEvent)
      window.dispatchEvent(new MouseEvent('pointerup'))
    })
    expect(screen.getByLabelText('width')).toHaveTextContent('600')
    expect(window.localStorage.getItem(`${KEY}.v2`)).toBe('600')
    fireEvent.doubleClick(edge)
    expect(screen.getByLabelText('width')).toHaveTextContent('468')
    expect(window.localStorage.getItem(`${KEY}.v2`)).toBeNull()
    // A second double-click stays at the default (no wide toggle).
    fireEvent.doubleClick(edge)
    expect(screen.getByLabelText('width')).toHaveTextContent('468')
  })

  it('restores a saved width and ignores widths from the old default', () => {
    window.localStorage.setItem(KEY, '420')
    window.localStorage.setItem(`${KEY}.v2`, '520')
    render(<Harness />)
    expect(screen.getByLabelText('width')).toHaveTextContent('520')
  })
})
