import { Check, Circle, CircleDot, ExternalLink, GitBranch, Loader2, Play, RotateCcw } from 'lucide-react'

import type { CodeProject, CodeSetupAdvice, CodeSetupStep, CodeSetupStepId } from '@/api/code'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'
import { safeHttpUrl } from './safeUrl'

export interface SetupStepsProps {
  project: CodeProject
  /** Start (or restart/redo) a step in a new session. */
  onStart: (step: CodeSetupStepId) => void
  /** Open an existing step session. */
  onOpenSession: (sessionId: string) => void
  /** The step currently being started, if any. */
  starting?: CodeSetupStepId | null
  /** Why steps cannot start (missing required secrets), if any. */
  blockedReason?: string
  /** Element id of where the block is resolved (scrolled to; the app uses hash routing). */
  blockedTarget?: string
}

const ADVICE_LABEL: Record<CodeSetupAdvice, string> = {
  recommended: 'Recommended',
  optional: 'Optional',
  not_needed: 'Not needed for this repo',
  after_environment: 'After the environment',
}

function repoSummary(project: CodeProject): string {
  const m = project.setup?.repoMap
  if (!m || m.error && !m.shape) return ''
  const projects = new Set((m.manifests ?? []).map(x => x.path)).size
  const shape = m.shape === 'docs' ? 'Documentation' : m.shape === 'single' ? 'Single project' : `${projects} projects`
  const parts = [shape]
  if (m.languages?.length) parts.push(m.languages.join(', '))
  const services = m.composeServices?.length ?? 0
  if (services > 0) parts.push(`${services} service${services === 1 ? '' : 's'}`)
  return parts.join(' · ')
}

function StepIcon({ step }: { step: CodeSetupStep }) {
  if (step.status === 'done') return <Check className="size-4 text-[color:var(--success)]" aria-label="Done" />
  if (step.status === 'in_progress') return <CircleDot className="size-4 text-primary" aria-label="In progress" />
  return <Circle className="size-4 text-muted-foreground" aria-label="Not started" />
}

/** The project's "Get started" list of optional, redoable setup steps (the server returns understand, environment and preview). */
export default function SetupSteps({ project, onStart, onOpenSession, starting = null, blockedReason, blockedTarget }: SetupStepsProps) {
  const steps = project.setup?.steps ?? []
  const repoMap = project.setup?.repoMap
  const summary = repoSummary(project)
  return (
    <section className="space-y-3" data-testid="setup-steps">
      <div className="space-y-1">
        <h2 className="text-[11px] font-semibold uppercase tracking-wide text-muted-foreground">Get started</h2>
        <p className="text-sm text-muted-foreground">
          Code is ready — open a session to edit, commit and push. These optional steps get the most out of Code Cloud.
        </p>
        {summary && <p className="text-xs text-muted-foreground" data-testid="repo-summary">{summary}</p>}
        {repoMap?.error && (
          <p className="text-xs text-muted-foreground" data-testid="repo-map-error">Couldn't read the repository: {repoMap.error}</p>
        )}
      </div>
      {blockedReason && steps.length > 0 && (
        <p className="text-xs text-muted-foreground" data-testid="setup-steps-blocked">
          {blockedReason}
          {blockedTarget && <> — <button type="button" className="font-medium text-primary hover:underline" onClick={() => document.getElementById(blockedTarget)?.scrollIntoView({ behavior: 'smooth' })}>Required secrets</button></>}
        </p>
      )}
      {steps.length === 0 ? (
        <p className="text-xs text-muted-foreground">Setup steps aren't available for this project yet.</p>
      ) : (
        <ul className="divide-y divide-border rounded-xl border border-border">
          {steps.map(step => {
            const busy = starting === step.id
            const muted = step.advice === 'not_needed' || step.advice === 'after_environment'
            return (
              <li key={step.id} className="flex items-start gap-3 px-4 py-3" data-testid={`setup-step-${step.id}`}>
                <span className="mt-0.5"><StepIcon step={step} /></span>
                <div className="min-w-0 flex-1 space-y-0.5">
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="text-sm font-medium text-foreground">{step.title}</span>
                    <Badge
                      variant="outline"
                      className={cn(step.advice === 'recommended' ? 'border-primary/40 text-primary' : 'text-muted-foreground')}
                    >
                      {ADVICE_LABEL[step.advice] ?? step.advice}
                    </Badge>
                  </div>
                  {step.reason && <p className={cn('text-xs', muted ? 'text-muted-foreground/80' : 'text-muted-foreground')}>{step.reason}</p>}
                  {step.note && <p className="text-xs text-muted-foreground" data-testid="setup-step-note">{step.note}</p>}
                  {/* Only the understand step works on a branch now; older rows may still carry one. */}
                  {(step.branch || step.prUrl) && (
                    <p className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground">
                      {step.branch && <span className="inline-flex items-center gap-1 font-mono"><GitBranch className="size-3" aria-hidden />{step.branch}</span>}
                      {step.prUrl && (safeHttpUrl(step.prUrl) ? (
                        <a href={safeHttpUrl(step.prUrl)} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1 font-medium text-primary hover:underline" data-testid={`setup-step-pr-${step.id}`}>
                          Pull request{step.prNumber ? ` #${step.prNumber}` : ''} <ExternalLink className="size-3" aria-hidden />
                        </a>
                      ) : (
                        <span className="font-medium" data-testid={`setup-step-pr-${step.id}`}>Pull request{step.prNumber ? ` #${step.prNumber}` : ''}</span>
                      ))}
                    </p>
                  )}
                </div>
                <div className="flex shrink-0 items-center gap-1">
                  {step.status === 'in_progress' && step.sessionId && (
                    <Button size="sm" variant="outline" onClick={() => onOpenSession(step.sessionId!)} disabled={starting !== null}>
                      Continue
                    </Button>
                  )}
                  <Button
                    size="sm"
                    variant={step.status === 'pending' && step.advice === 'recommended' ? 'default' : 'ghost'}
                    onClick={() => onStart(step.id)}
                    disabled={starting !== null || !!blockedReason}
                    title={blockedReason}
                  >
                    {busy ? <Loader2 className="animate-spin" aria-hidden /> : step.status === 'pending' ? <Play aria-hidden /> : <RotateCcw aria-hidden />}
                    {step.status === 'pending' ? 'Start' : step.status === 'done' ? 'Redo' : 'Restart'}
                  </Button>
                </div>
              </li>
            )
          })}
        </ul>
      )}
    </section>
  )
}
