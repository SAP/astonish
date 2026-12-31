import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'

import CodeComposer from '../CodeComposer'
import { CodeMode } from '../codeModes'

describe('CodeComposer height', () => {
  // Regression: a composer first laid out inside a hidden section (desktop
  // app at startup) measured scrollHeight 0, was clamped to one row and
  // clipped its placeholder until the next keystroke.
  it('does not measure while hidden and fits once it has a size', () => {
    const callbacks: Array<() => void> = []
    const original = globalThis.ResizeObserver
    globalThis.ResizeObserver = class { constructor(cb: () => void) { callbacks.push(cb) } observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver
    let width = 0
    let height = 0
    const proto = HTMLTextAreaElement.prototype
    const cw = Object.getOwnPropertyDescriptor(HTMLElement.prototype, 'clientWidth')
    const sh = Object.getOwnPropertyDescriptor(Element.prototype, 'scrollHeight')
    Object.defineProperty(proto, 'clientWidth', { configurable: true, get: () => width })
    Object.defineProperty(proto, 'scrollHeight', { configurable: true, get: () => height })
    try {
      render(<CodeComposer value="" onChange={() => {}} onSubmit={() => {}} mode={CodeMode.Normal} onModeChange={() => {}}
        autoApprove={false} onAutoApproveChange={() => {}} placeholder="Describe what you want to change in astonish…" variant="hero" />)
      const box = screen.getByRole('textbox', { name: 'Message Astonish' })
      expect(box.style.height).toBe('') // hidden: left alone, not clamped to one row
      width = 700
      height = 56
      callbacks.forEach(cb => cb())
      expect(box.style.height).toBe('56px')
    } finally {
      globalThis.ResizeObserver = original
      delete (proto as unknown as Record<string, unknown>).clientWidth
      delete (proto as unknown as Record<string, unknown>).scrollHeight
      if (cw) Object.defineProperty(HTMLElement.prototype, 'clientWidth', cw)
      if (sh) Object.defineProperty(Element.prototype, 'scrollHeight', sh)
    }
  })
})
