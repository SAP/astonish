import { useCallback, useEffect, useRef, useState, type PointerEvent as ReactPointerEvent } from 'react'

export const PANEL_DEFAULT = 420
export const PANEL_MIN = 320

function loadWidth(key: string): number {
  try {
    const n = Number(window.localStorage.getItem(key))
    return Number.isFinite(n) && n >= PANEL_MIN ? n : PANEL_DEFAULT
  } catch {
    return PANEL_DEFAULT
  }
}

/**
 * Width of a right-hand side panel, resized by dragging its left edge and
 * persisted under `storageKey`. Shared by the Code Cloud session view and the
 * desktop local session view so both panels behave the same.
 */
export default function useResizablePanel(storageKey: string) {
  const [width, setWidth] = useState(() => loadWidth(storageKey))
  const bodyRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    try { window.localStorage.setItem(storageKey, String(Math.round(width))) } catch { /* storage unavailable */ }
  }, [storageKey, width])

  const startResize = useCallback((e: ReactPointerEvent) => {
    e.preventDefault()
    const body = bodyRef.current
    if (!body) return
    const move = (ev: PointerEvent) => {
      const rect = body.getBoundingClientRect()
      setWidth(Math.min(rect.width * 0.7, Math.max(PANEL_MIN, rect.right - ev.clientX)))
    }
    const up = () => {
      window.removeEventListener('pointermove', move)
      window.removeEventListener('pointerup', up)
    }
    window.addEventListener('pointermove', move)
    window.addEventListener('pointerup', up)
  }, [])

  const toggleWide = useCallback(() => {
    const total = bodyRef.current?.getBoundingClientRect().width ?? 1200
    setWidth(w => (w > total * 0.5 ? PANEL_DEFAULT : total * 0.55))
  }, [])

  return { width, bodyRef, startResize, toggleWide }
}
