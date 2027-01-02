import { useEffect, useRef, useState } from 'react'
import { AlertCircle, Check, ChevronDown, ChevronRight, Circle, ListChecks, Loader, Terminal } from 'lucide-react'

import type { PlanMessage, PlanStepInfo } from '@/components/chat/chatTypes'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'
import MarkdownView from './MarkdownView'
import { planAwaitingApproval, planProgress } from './planProgress'

function StepIcon({ status }: { status: PlanStepInfo['status'] }) {
  switch (status) {
    case 'running':
      return <Loader className="mt-0.5 size-3.5 shrink-0 animate-spin text-primary" aria-label="Running" />
    case 'complete':
      return <Check className="mt-0.5 size-3.5 shrink-0 text-[color:var(--success)]" aria-label="Done" />
    case 'failed':
      return <AlertCircle className="mt-0.5 size-3.5 shrink-0 text-destructive" aria-label="Failed" />
    default:
      return <Circle className="mt-1 size-2.5 shrink-0 text-muted-foreground" aria-label="Pending" />
  }
}

function Section({ title, text }: { title: string; text?: string }) {
  const [open, setOpen] = useState(false)
  if (!text) return null
  return (
    <div className="border-t border-border px-3 py-2">
      <button type="button" className="flex w-full items-center gap-1 text-[10px] font-semibold uppercase tracking-wide text-muted-foreground hover:text-foreground" onClick={() => setOpen(o => !o)} aria-expanded={open}>
        {open ? <ChevronDown className="size-3" aria-hidden /> : <ChevronRight className="size-3" aria-hidden />} {title}
      </button>
      {open && <div className="mt-1"><MarkdownView content={text} testIdPrefix="plan-section" compact /></div>}
    </div>
  )
}

export interface CodePlanPaneProps {
  plan: PlanMessage | null
  visible: boolean
  /** The agent is working: approval would race it. */
  disabled?: boolean
  onApprove?: () => void
}

/** Sandbox panel "Plan" tab: the session's latest plan as a live checklist with its own scroll. */
export default function CodePlanPane({ plan, visible, disabled, onApprove }: CodePlanPaneProps) {
  const [expanded, setExpanded] = useState<Set<string>>(() => new Set())
  const runningRef = useRef<HTMLLIElement>(null)
  const runningName = plan?.steps.find(s => s.status === 'running')?.name

  // Keep the running phase in view as the plan advances.
  useEffect(() => {
    if (visible && runningName) runningRef.current?.scrollIntoView?.({ block: 'nearest' })
  }, [visible, runningName])

  if (!plan) {
    return (
      <div className="flex h-full flex-col items-center justify-center gap-2 px-6 text-center" data-testid="code-plan-empty">
        <ListChecks className="size-5 text-muted-foreground" aria-hidden />
        <p className="text-sm font-medium text-foreground">No plan yet</p>
        <p className="max-w-xs text-xs text-muted-foreground">When the agent proposes a plan or a setup checklist, its phases and progress show here.</p>
      </div>
    )
  }

  const p = planProgress(plan)
  const pct = p.total > 0 ? Math.round(((p.done + p.failed) / p.total) * 100) : 0
  const toggle = (name: string) => setExpanded(prev => {
    const next = new Set(prev)
    if (next.has(name)) next.delete(name); else next.add(name)
    return next
  })

  return (
    <div className="h-full overflow-y-auto" data-testid="code-plan-pane">
      <div className="sticky top-0 z-10 space-y-2 border-b border-border bg-[color:var(--header-background)] px-3 py-3">
        <p className="text-sm font-semibold leading-snug text-foreground">{plan.goal}</p>
        <div className="flex items-center justify-between text-[11px] text-muted-foreground">
          <span data-testid="code-plan-status">{p.label}</span>
          <span data-testid="code-plan-count">{p.done}/{p.total} phases</span>
        </div>
        <div className="h-1 overflow-hidden rounded-full bg-muted" aria-hidden>
          <div className={cn('h-full rounded-full transition-all', p.failed > 0 ? 'bg-destructive' : 'bg-primary')} style={{ width: `${pct}%` }} />
        </div>
        {onApprove && planAwaitingApproval(plan) && (
          <Button size="sm" className="w-full" disabled={disabled} onClick={onApprove}>Approve plan</Button>
        )}
      </div>
      <Section title="Context" text={plan.context} />
      <ol className="divide-y divide-border">
        {plan.steps.map((step, i) => {
          const open = expanded.has(step.name)
          const hasMore = !!(step.details || step.verify || step.files?.length)
          return (
            <li key={step.name} ref={step.name === runningName ? runningRef : undefined} className={cn('px-3 py-2', step.status === 'running' && 'bg-primary/5')} data-testid={`code-plan-step-${step.name}`} data-status={step.status}>
              <button type="button" className="flex w-full items-start gap-2 text-left" onClick={() => hasMore && toggle(step.name)} aria-expanded={hasMore ? open : undefined} disabled={!hasMore}>
                <StepIcon status={step.status} />
                <span className="min-w-0 flex-1 text-xs leading-snug">
                  <span className="mr-1 tabular-nums text-muted-foreground">{i + 1}.</span>
                  <span className={cn(step.status === 'complete' ? 'text-muted-foreground line-through' : step.status === 'failed' ? 'text-destructive' : 'text-foreground', step.status === 'running' && 'font-medium')}>
                    {step.description || step.name}
                  </span>
                </span>
                {hasMore && (open ? <ChevronDown className="mt-0.5 size-3 shrink-0 text-muted-foreground" aria-hidden /> : <ChevronRight className="mt-0.5 size-3 shrink-0 text-muted-foreground" aria-hidden />)}
              </button>
              {open && (
                <div className="mt-1.5 space-y-1.5 pl-5.5">
                  {step.files && step.files.length > 0 && (
                    <ul className="space-y-0.5 font-mono text-[10px] text-muted-foreground">
                      {step.files.map((f, fi) => <li key={fi}><span className="mr-1">{f.kind === 'new' ? 'new' : f.kind === 'delete' ? 'delete' : 'modify'}</span>{f.path}</li>)}
                    </ul>
                  )}
                  {step.details && <MarkdownView content={step.details} testIdPrefix="plan-step" compact />}
                  {step.verify && (
                    <p className="flex items-start gap-1 text-[10px] text-muted-foreground"><Terminal className="mt-0.5 size-3 shrink-0" aria-hidden /><code className="break-all">{step.verify}</code></p>
                  )}
                </div>
              )}
            </li>
          )
        })}
      </ol>
      <Section title="What not to change" text={plan.whatNotToDo} />
      <Section title="Verification" text={plan.verification} />
    </div>
  )
}
