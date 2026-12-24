import { useRef } from 'react'

import { cn } from '@/lib/utils'
import type { AgentTabRole } from './types'

/** The lead tab id (the main session). Role tabs use the role id. */
export const LEAD_TAB = ''

export interface AgentTabsProps {
  /** Name of the lead agent: 'Orchestrator' (Code), 'Employee' (Bots). */
  leadLabel: string
  /** Tab id of the lead; defaults to LEAD_TAB. */
  leadId?: string
  /** Title of the lead tab. */
  leadDescription?: string
  /** Pack roles, in display order. */
  roles: AgentTabRole[]
  /** Selected tab id (a role id or the lead id). */
  selected: string
  onSelect: (id: string) => void
}

/**
 * Switches the transcript between the lead agent and each role. Roles without
 * a session yet are disabled ("Not involved yet"); running roles pulse.
 * ArrowLeft/ArrowRight move between enabled tabs.
 */
export default function AgentTabs({ leadLabel, leadId = LEAD_TAB, leadDescription, roles, selected, onSelect }: AgentTabsProps) {
  const listRef = useRef<HTMLDivElement>(null)
  const tabs: AgentTabRole[] = [
    { id: leadId, name: leadLabel, sessionId: 'main', running: false, description: leadDescription ?? `You talk to the ${leadLabel}; it talks to the team.` },
    ...roles,
  ]
  const enabled = tabs.filter(t => !!t.sessionId)

  const onKeyDown = (e: React.KeyboardEvent) => {
    if (e.key !== 'ArrowRight' && e.key !== 'ArrowLeft') return
    if (enabled.length === 0) return
    e.preventDefault()
    const cur = enabled.findIndex(t => t.id === selected)
    const step = e.key === 'ArrowRight' ? 1 : -1
    const next = enabled[(cur < 0 ? 0 : cur + step + enabled.length) % enabled.length]
    onSelect(next.id)
    const idx = tabs.findIndex(t => t.id === next.id)
    listRef.current?.querySelectorAll<HTMLButtonElement>('[role="tab"]')[idx]?.focus()
  }

  return (
    <div ref={listRef} role="tablist" aria-label="Agents" onKeyDown={onKeyDown} className="flex gap-1 overflow-x-auto border-b border-border px-4" data-testid="role-selector">
      {tabs.map(t => {
        const disabled = !t.sessionId
        const active = selected === t.id
        return (
          <button
            key={t.id || 'lead'}
            type="button"
            role="tab"
            aria-selected={active}
            tabIndex={active ? 0 : -1}
            disabled={disabled}
            title={disabled ? 'Not involved yet' : t.description || t.name}
            onClick={() => onSelect(t.id)}
            className={cn(
              '-mb-px inline-flex shrink-0 items-center gap-1.5 border-b-2 px-2.5 py-2 text-xs font-medium transition',
              active ? 'border-primary text-foreground' : 'border-transparent text-muted-foreground hover:text-foreground',
              disabled && 'cursor-not-allowed opacity-50 hover:text-muted-foreground',
            )}
          >
            {t.name}
            {t.running && <span className="size-1.5 animate-pulse rounded-full bg-primary" aria-label="working" data-testid="role-running" />}
          </button>
        )
      })}
    </div>
  )
}
