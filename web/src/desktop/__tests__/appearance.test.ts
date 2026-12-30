import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { AppearanceMode, applyAppearance, DEFAULT_APPEARANCE, loadAppearance, saveAppearance, watchSystemAppearance } from '../appearance'

function mockMatchMedia(dark: boolean) {
  const listeners: Array<() => void> = []
  const mq = { matches: dark, addEventListener: (_: string, cb: () => void) => listeners.push(cb), removeEventListener: vi.fn() }
  vi.stubGlobal('matchMedia', vi.fn(() => mq))
  Object.defineProperty(window, 'matchMedia', { value: vi.fn(() => mq), configurable: true })
  return { mq, listeners }
}

describe('appearance', () => {
  beforeEach(() => { window.localStorage.clear(); document.documentElement.classList.remove('dark') })
  afterEach(() => { vi.unstubAllGlobals() })

  it('loads defaults and round-trips', () => {
    expect(loadAppearance()).toEqual(DEFAULT_APPEARANCE)
    saveAppearance({ mode: AppearanceMode.Light, brand: 'ember' })
    expect(loadAppearance()).toEqual({ mode: 'light', brand: 'ember' })
    window.localStorage.setItem('astonish-desktop-appearance', '{"mode":"bogus","brand":"nope"}')
    expect(loadAppearance()).toEqual(DEFAULT_APPEARANCE)
  })

  it('applies dark, light and system modes and the brand pack', () => {
    mockMatchMedia(true)
    applyAppearance({ mode: AppearanceMode.Light, brand: 'sage' })
    expect(document.documentElement.classList.contains('dark')).toBe(false)
    expect(document.documentElement.dataset.theme).toBe('sage')
    applyAppearance({ mode: AppearanceMode.Dark, brand: 'neutral' })
    expect(document.documentElement.classList.contains('dark')).toBe(true)
    applyAppearance({ mode: AppearanceMode.Light, brand: 'neutral' })
    applyAppearance({ mode: AppearanceMode.System, brand: 'neutral' })
    expect(document.documentElement.classList.contains('dark')).toBe(true)
  })

  it('watches the system setting', () => {
    const { listeners } = mockMatchMedia(false)
    const cb = vi.fn()
    const off = watchSystemAppearance(cb)
    listeners.forEach(l => l())
    expect(cb).toHaveBeenCalled()
    off()
  })
})
