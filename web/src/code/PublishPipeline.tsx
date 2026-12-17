import { CheckCircle2, Circle, Loader2, RotateCcw, XCircle } from 'lucide-react'

import { CODE_PUBLISH_STEPS, type CodeProject, type CodeProjectStep, type CodeStepId, type CodeStepStatus } from '@/api/code'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'
import { formatStepDuration } from './projectFormat'

export interface PublishPipelineProps {
  project: CodeProject
  onRetry: (step: CodeStepId) => void
  retrying?: boolean
}

function StepIcon({ status }: { status: CodeStepStatus }) {
  switch (status) {
    case 'running':
      return <Loader2 className="size-4 animate-spin text-primary" aria-hidden />
    case 'done':
      return <CheckCircle2 className="size-4 text-[color:var(--success)]" aria-hidden />
    case 'failed':
      return <XCircle className="size-4 text-destructive" aria-hidden />
    default:
      return <Circle className="size-4 text-muted-foreground/60" aria-hidden />
  }
}

const STATUS_TEXT: Record<CodeStepStatus, string> = {
  pending: 'pending',
  running: 'running',
  done: 'done',
  failed: 'failed',
}

/** Seven-step publish pipeline with per-step status, duration and log tail. */
export default function PublishPipeline({ project, onRetry, retrying }: PublishPipelineProps) {
  const byId = new Map<CodeStepId, CodeProjectStep>((project.steps ?? []).map(s => [s.id, s]))
  return (
    <ol className="divide-y divide-[color:var(--border-soft)] rounded-xl border border-border" aria-label="Publish pipeline">
      {CODE_PUBLISH_STEPS.map(({ id, label }) => {
        const step = byId.get(id)
        const status: CodeStepStatus = step?.status ?? 'pending'
        const duration = formatStepDuration(step?.startedAt, step?.finishedAt)
        const expanded = status === 'running' || status === 'failed'
        const log = [step?.log, status === 'failed' ? step?.error : undefined].filter(Boolean).join('\n')
        return (
          <li key={id} className="px-4 py-2.5" data-step={id} data-status={status} aria-label={`${label} ${STATUS_TEXT[status]}`}>
            <div className="flex items-center gap-3">
              <StepIcon status={status} />
              <span className={cn('flex-1 text-sm', status === 'pending' ? 'text-muted-foreground' : 'text-foreground')}>{label}</span>
              {duration && <span className="text-xs tabular-nums text-muted-foreground">{duration}</span>}
            </div>
            {expanded && log && (
              <pre className="mt-2 max-h-48 overflow-auto whitespace-pre-wrap rounded-md bg-muted px-3 py-2 font-mono text-xs text-muted-foreground" data-testid={`step-log-${id}`}>
                {log}
              </pre>
            )}
            {status === 'failed' && (
              <div className="mt-2">
                <Button size="sm" variant="outline" onClick={() => onRetry(id)} disabled={retrying}>
                  {retrying ? <Loader2 className="animate-spin" aria-hidden /> : <RotateCcw aria-hidden />}
                  Retry from this step
                </Button>
              </div>
            )}
          </li>
        )
      })}
    </ol>
  )
}
