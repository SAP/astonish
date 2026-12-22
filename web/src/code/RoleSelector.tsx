import type { CodeProcessRun } from '@/api/code'
import { cn } from '@/lib/utils'

/** The Orchestrator tab id (the main session). Role tabs use the role id. */
export const ORCHESTRATOR_TAB = ''

export interface RoleSelectorProps {
  run: CodeProcessRun
  /** Selected role id, or ORCHESTRATOR_TAB. */
  selected: string
  onSelect: (roleId: string) => void
}

/**
 * Switches the transcript between the Orchestrator and each role of the
 * run's pack, in pack order. Roles without a session yet are disabled.
 */
export default function RoleSelector({ run, selected, onSelect }: RoleSelectorProps) {
  const tabs = [
    { id: ORCHESTRATOR_TAB, name: 'Orchestrator', sessionId: 'main', running: false, description: 'You talk to the Orchestrator; it talks to the team.' },
    ...run.pack.roles.map(r => ({
      id: r.id,
      name: r.name || r.id,
      sessionId: run.roles[r.id]?.sessionId,
      running: run.roles[r.id]?.status === 'running',
      description: r.description,
    })),
  ]
  return (
    <div role="tablist" aria-label="Agents" className="flex gap-1 overflow-x-auto border-b border-border px-4" data-testid="role-selector">
      {tabs.map(t => {
        const disabled = !t.sessionId
        const active = selected === t.id
        return (
          <button
            key={t.id || 'orchestrator'}
            type="button"
            role="tab"
            aria-selected={active}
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
