import { ListChecks, Server, type LucideIcon } from 'lucide-react'

import type { PlanMessage } from '@/components/chat/chatTypes'
import CodePlanPane from '@/code/CodePlanPane'
import { planProgress } from '@/code/planProgress'
import { cn } from '@/lib/utils'

/** Tabs of the local session side panel (Files, Git and Terminal come in Phase 2). */
export const LocalPanelTab = { Plan: 'plan' } as const
export type LocalPanelTabId = typeof LocalPanelTab[keyof typeof LocalPanelTab]

const TABS: { id: LocalPanelTabId; label: string; Icon: LucideIcon }[] = [
  { id: LocalPanelTab.Plan, label: 'Plan', Icon: ListChecks },
]

export interface LocalSidePanelProps {
  /** Folder the session works in (shown in the panel header). */
  path: string
  branch: string
  plan: PlanMessage | null
  onApprovePlan?: () => void
  /** The agent is working (plan approval would race it). */
  streaming?: boolean
}

/** Right-hand panel of a local session, laid out like Code Cloud's sandbox panel. */
export default function LocalSidePanel({ path, branch, plan, onApprovePlan, streaming }: LocalSidePanelProps) {
  const tab: LocalPanelTabId = LocalPanelTab.Plan
  const progress = plan ? planProgress(plan) : null
  return (
    <aside className="flex h-full min-h-0 flex-col border-l border-border bg-[color:var(--header-background)]" aria-label="Session panel">
      <div className="flex items-center gap-2 px-3 pt-3 pb-2">
        <span className="flex size-6 items-center justify-center rounded-md bg-muted text-muted-foreground"><Server className="size-3.5" aria-hidden /></span>
        <div className="min-w-0">
          <p className="truncate font-mono text-[11px] text-foreground" title={path}>{path}</p>
          <p className="text-[10px] text-muted-foreground">This Mac · {branch || 'no branch'}</p>
        </div>
      </div>
      <div role="tablist" aria-label="Session views" className="flex gap-1 overflow-x-auto border-b border-border px-2">
        {TABS.map(({ id, label, Icon }) => (
          <button
            key={id}
            type="button"
            role="tab"
            aria-selected={tab === id}
            className={cn(
              '-mb-px inline-flex items-center gap-1.5 border-b-2 px-2.5 py-2 text-xs font-medium transition',
              tab === id ? 'border-primary text-foreground' : 'border-transparent text-muted-foreground hover:text-foreground',
            )}
          >
            <Icon className="size-3.5" aria-hidden />
            {label}
            {id === LocalPanelTab.Plan && progress && progress.total > 0 && (
              <span className={cn('rounded-full px-1.5 text-[10px] tabular-nums', progress.running ? 'bg-primary/15 text-primary' : 'bg-muted text-muted-foreground')} data-testid="plan-tab-count">
                {progress.done}/{progress.total}
              </span>
            )}
          </button>
        ))}
      </div>
      <div role="tabpanel" className="relative min-h-0 flex-1">
        <CodePlanPane plan={plan} visible disabled={streaming} onApprove={onApprovePlan} />
      </div>
    </aside>
  )
}
