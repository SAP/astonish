import type { PlanMessage } from '@/components/chat/chatTypes'
import { PlanLifecycle } from '@/components/chat/chatTypes'

/** Progress of a plan: counts and a short status label. */
export function planProgress(plan: PlanMessage) {
  const total = plan.steps.length
  const done = plan.steps.filter(s => s.status === 'complete').length
  const failed = plan.steps.filter(s => s.status === 'failed').length
  const running = plan.steps.find(s => s.status === 'running')
  const finished = total > 0 && done + failed === total
  const label = finished
    ? plan.snapshot && plan.snapshot.document.lifecycle !== PlanLifecycle.Completed ? 'Verification required' : failed > 0 ? 'Partial' : 'Complete'
    : running ? 'In progress' : planAwaitingApproval(plan) ? 'Awaiting approval' : 'Submitted'
  return { total, done, failed, running, finished, label }
}

/** Whether the plan still waits for the user's approval (same rule as the chat PlanPanel). */
export function planAwaitingApproval(plan: PlanMessage): boolean {
  return plan.steps.length > 0 && plan.steps.every(s => s.status === 'pending') && !plan.snapshot?.document.lifecycle && !plan.snapshot?.pending_revision
}

/** Stable identity of a plan across progress updates. */
export function planKey(plan: PlanMessage): string {
  return plan.snapshot?.plan_id || plan.goal
}
