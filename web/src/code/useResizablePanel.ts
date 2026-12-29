import { useCallback, useEffect, useRef, useState, type PointerEvent as ReactPointerEvent } from 'react'

export const PANEL_MIN = 320
/** Default width as a share of the session body (15% under the old 55% wide size). */
export const PANEL_DEFAULT_SHARE = 0.55 * 0.85
/** Widest a drag can make the panel, as a share of the session body. */
export const PANEL_MAX_SHARE = 0.7
/** Width used until the body is measured. */
const PANEL_FALLBACK = 560

/** Saved widths use a new key: widths saved under the old 420px default no longer apply. */
function savedKey(key: string): string {
  return `${key}.v2`
}

function loadWidth(key: string): number | null {
  try {
    const raw = window.localStorage.getItem(savedKey(key))
    if (raw === null) return null
    const n = Number(raw)
    return Number.isFinite(n) && n >= PANEL_MIN ? n : null
  } catch {
    return null
  }
}

/** The default panel width for a body of `total` pixels. */
export function defaultPanelWidth(total: number): number {
  return Math.max(PANEL_MIN, Math.round(total * PANEL_DEFAULT_SHARE))
}

/**
 * Width of a right-hand side panel, resized by dragging its left edge.
 * Until the user drags, the panel uses a default share of the session body
 * (it follows window resizes); a dragged width is persisted under
 * `storageKey`. Double-clicking the edge (resetWidth) returns to the default.
 * Shared by the Code Cloud session view and the desktop local session view so
 * both panels behave the same.
 */
export default function useResizablePanel(storageKey: string) {
  const [custom, setCustom] = useState<number | null>(() => loadWidth(storageKey))
  const [total, setTotal] = useState<number | null>(null)
  const bodyRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    const body = bodyRef.current
    if (!body) return
    const measure = () => setTotal(body.getBoundingClientRect().width || null)
    measure()
    if (typeof ResizeObserver === 'undefined') return
    const ro = new ResizeObserver(measure)
    ro.observe(body)
    return () => ro.disconnect()
  }, [])

  useEffect(() => {
    try {
      if (custom === null) window.localStorage.removeItem(savedKey(storageKey))
      else window.localStorage.setItem(savedKey(storageKey), String(Math.round(custom)))
    } catch { /* storage unavailable */ }
  }, [storageKey, custom])

  const startResize = useCallback((e: ReactPointerEvent) => {
    e.preventDefault()
    const body = bodyRef.current
    if (!body) return
    const move = (ev: PointerEvent) => {
      const rect = body.getBoundingClientRect()
      setCustom(Math.min(rect.width * PANEL_MAX_SHARE, Math.max(PANEL_MIN, rect.right - ev.clientX)))
    }
    const up = () => {
      window.removeEventListener('pointermove', move)
      window.removeEventListener('pointerup', up)
    }
    window.addEventListener('pointermove', move)
    window.addEventListener('pointerup', up)
  }, [])

  /** Back to the default width (double-click on the edge). */
  const resetWidth = useCallback(() => setCustom(null), [])

  const base = total ? defaultPanelWidth(total) : PANEL_FALLBACK
  const width = custom === null ? base : total ? Math.min(custom, Math.max(PANEL_MIN, total * PANEL_MAX_SHARE)) : custom
  return { width, bodyRef, startResize, resetWidth }
}
