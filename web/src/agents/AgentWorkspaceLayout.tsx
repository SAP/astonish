import { useCallback, useEffect, useRef, useState, type ReactNode } from 'react'

import { cn } from '@/lib/utils'

export const AGENT_PANEL_MIN = 320
/** Default panel width: 30% wider than the old 420px default. */
export const AGENT_PANEL_DEFAULT = Math.round(420 * 1.3)

export interface AgentPanelTab {
  id: string
  label: string
  /** Small count or marker next to the label. */
  badge?: ReactNode
  render: () => ReactNode
}

export interface AgentWorkspaceLayoutProps {
  header?: ReactNode
  /** AgentTabs (or nothing for a single-agent workspace). */
  tabs?: ReactNode
  transcript: ReactNode
  composer?: ReactNode
  /** Overlays inside the transcript column (startup, banners). */
  overlay?: ReactNode
  /** Right panel tabs; the panel is hidden when empty. */
  panelTabs?: AgentPanelTab[]
  /** Selected panel tab (controlled); defaults to the first tab. */
  panelTab?: string
  onPanelTabChange?: (id: string) => void
  /** localStorage key of the panel width. */
  panelWidthKey: string
  panelLabel?: string
}

/** Saved widths use a new key: widths saved under the old default/toggle no longer apply. */
function savedKey(key: string): string {
  return `${key}.v2`
}

/** A width the user dragged to, or null for the default. */
function loadWidth(key: string): number | null {
  try {
    const raw = window.localStorage.getItem(savedKey(key))
    if (raw === null) return null
    const n = Number(raw)
    return Number.isFinite(n) && n >= AGENT_PANEL_MIN ? n : null
  } catch {
    return null
  }
}

/**
 * The agent workspace: header, agent tabs, transcript and composer on the
 * left, a resizable tabbed panel on the right. A dragged panel width persists
 * in localStorage and double-clicking the edge restores the default. Every
 * panel pane stays mounted (hidden when not selected) so terminals, iframes
 * and polling survive tab switches.
 */
export default function AgentWorkspaceLayout({
  header, tabs, transcript, composer, overlay, panelTabs = [], panelTab, onPanelTabChange, panelWidthKey, panelLabel = 'Workspace panel',
}: AgentWorkspaceLayoutProps) {
  const bodyRef = useRef<HTMLDivElement>(null)
  const [custom, setCustom] = useState<number | null>(() => loadWidth(panelWidthKey))
  const width = custom ?? AGENT_PANEL_DEFAULT
  const [localTab, setLocalTab] = useState(panelTabs[0]?.id ?? '')
  const selected = panelTab ?? (panelTabs.some(t => t.id === localTab) ? localTab : panelTabs[0]?.id ?? '')
  const select = useCallback((id: string) => {
    setLocalTab(id)
    onPanelTabChange?.(id)
  }, [onPanelTabChange])

  useEffect(() => {
    try {
      if (custom === null) window.localStorage.removeItem(savedKey(panelWidthKey))
      else window.localStorage.setItem(savedKey(panelWidthKey), String(Math.round(custom)))
    } catch { /* storage unavailable */ }
  }, [panelWidthKey, custom])

  const startResize = (e: React.PointerEvent) => {
    e.preventDefault()
    const body = bodyRef.current
    if (!body) return
    const move = (ev: PointerEvent) => {
      const rect = body.getBoundingClientRect()
      setCustom(Math.min(rect.width * 0.7, Math.max(AGENT_PANEL_MIN, rect.right - ev.clientX)))
    }
    const up = () => {
      window.removeEventListener('pointermove', move)
      window.removeEventListener('pointerup', up)
    }
    window.addEventListener('pointermove', move)
    window.addEventListener('pointerup', up)
  }
  /** Double-click on the edge always returns to the default width. */
  const resetWidth = () => setCustom(null)

  return (
    <div className="flex h-full min-h-0 flex-col" data-testid="agent-workspace">
      {header}
      <div ref={bodyRef} className="flex min-h-0 flex-1">
        <section className="relative flex min-w-0 flex-1 flex-col">
          {overlay}
          {tabs}
          {transcript}
          {composer}
        </section>
        {panelTabs.length > 0 && (
          <div className="relative flex shrink-0" style={{ width }} data-testid="agent-panel">
            <div
              role="separator"
              aria-orientation="vertical"
              aria-label={`Resize ${panelLabel.toLowerCase()}`}
              onPointerDown={startResize}
              onDoubleClick={resetWidth}
              title="Drag to resize · double-click to reset"
              className="absolute inset-y-0 -left-1 z-10 w-2 cursor-col-resize hover:bg-primary/20"
            />
            <div className="flex min-w-0 flex-1 flex-col border-l border-border bg-[color:var(--panel-bg,var(--background))]">
              <div role="tablist" aria-label={panelLabel} className="flex h-10 shrink-0 items-center gap-1 overflow-x-auto border-b border-border px-2">
                {panelTabs.map(t => (
                  <button
                    key={t.id}
                    type="button"
                    role="tab"
                    aria-selected={selected === t.id}
                    onClick={() => select(t.id)}
                    className={cn(
                      'inline-flex shrink-0 items-center gap-1.5 rounded-md px-2.5 py-1 text-xs font-medium transition',
                      selected === t.id ? 'bg-[color:var(--item-hover)] text-foreground' : 'text-muted-foreground hover:text-foreground',
                    )}
                  >
                    {t.label}
                    {t.badge !== undefined && t.badge !== null && t.badge !== false && (
                      <span className="rounded-full bg-muted px-1.5 text-[10px] text-muted-foreground">{t.badge}</span>
                    )}
                  </button>
                ))}
              </div>
              <div className="relative min-h-0 flex-1">
                {panelTabs.map(t => (
                  <div key={t.id} role="tabpanel" aria-label={t.label} hidden={selected !== t.id} className="absolute inset-0">
                    {t.render()}
                  </div>
                ))}
              </div>
            </div>
          </div>
        )}
      </div>
    </div>
  )
}
