// Light/dark mode and brand theme of the desktop app (stored in the webview).
import { applyBrandTheme, DEFAULT_BRAND_THEME, isShippedBrandTheme, type BrandTheme } from '@/themes/brandTheme'

export const AppearanceMode = {
  System: 'system',
  Light: 'light',
  Dark: 'dark',
} as const
export type AppearanceModeId = typeof AppearanceMode[keyof typeof AppearanceMode]

export interface Appearance {
  mode: AppearanceModeId
  brand: BrandTheme
}

const KEY = 'astonish-desktop-appearance'
const DARK_QUERY = '(prefers-color-scheme: dark)'

export const DEFAULT_APPEARANCE: Appearance = { mode: AppearanceMode.System, brand: DEFAULT_BRAND_THEME }

function isMode(v: unknown): v is AppearanceModeId {
  return v === AppearanceMode.System || v === AppearanceMode.Light || v === AppearanceMode.Dark
}

export function loadAppearance(): Appearance {
  try {
    const raw = window.localStorage.getItem(KEY)
    if (!raw) return { ...DEFAULT_APPEARANCE }
    const v = JSON.parse(raw) as Partial<Appearance>
    return {
      mode: isMode(v.mode) ? v.mode : DEFAULT_APPEARANCE.mode,
      brand: isShippedBrandTheme(v.brand) ? v.brand : DEFAULT_APPEARANCE.brand,
    }
  } catch {
    return { ...DEFAULT_APPEARANCE }
  }
}

export function saveAppearance(a: Appearance): void {
  try {
    window.localStorage.setItem(KEY, JSON.stringify(a))
  } catch {
    /* storage unavailable */
  }
}

function systemDark(): boolean {
  return typeof window.matchMedia === 'function' && window.matchMedia(DARK_QUERY).matches
}

/** Applies the mode (the `dark` class) and the brand pack to the document. */
export function applyAppearance(a: Appearance): void {
  const dark = a.mode === AppearanceMode.Dark || (a.mode === AppearanceMode.System && systemDark())
  document.documentElement.classList.toggle('dark', dark)
  applyBrandTheme(a.brand)
}

/** Calls cb when the OS light/dark setting changes; returns an unsubscribe. */
export function watchSystemAppearance(cb: () => void): () => void {
  if (typeof window.matchMedia !== 'function') return () => {}
  const mq = window.matchMedia(DARK_QUERY)
  mq.addEventListener('change', cb)
  return () => mq.removeEventListener('change', cb)
}
