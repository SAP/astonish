import { CheckCircle2, Circle, Clock, Loader2, RotateCcw, XCircle } from 'lucide-react'

import {
  CODE_PIPELINE_STEPS, codeStepLabel,
  type CodeProject, type CodeProjectStep, type CodeStepId, type CodeStepStatus,
} from '@/api/code'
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
    case 'waiting':
      return <Clock className="size-4 text-[color:var(--warning)]" aria-hidden />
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
  waiting: 'waiting',
  done: 'done',
  failed: 'failed',
}

/**
 * Steps to render. The server returns every step of its pipeline in order;
 * older servers return only the steps that started, so when all reported ids
 * belong to the pipeline kind, unreported steps are filled in as pending at
 * their position. Otherwise the server's order is used as is.
 */
function pipelineRows(project: CodeProject): CodeProjectStep[] {
  const server = project.steps ?? []
  const expected = CODE_PIPELINE_STEPS[project.pipeline ?? 'publish'] ?? CODE_PIPELINE_STEPS.publish
  const known = new Set<string>(expected)
  if (!server.every(s => known.has(s.id)) || server.length >= expected.length) return server
  const byId = new Map(server.map(s => [s.id, s]))
  return expected.map(id => byId.get(id) ?? { id, status: 'pending' as const })
}

/** Environment pipeline (publish: snapshot of the origin session; environment: snapshot of a saved session) with per-step status, duration and log tail. Legacy rebuild rows still render; unknown step ids render by id. */
export default function PublishPipeline({ project, onRetry, retrying }: PublishPipelineProps) {
  return (
    <ol className="divide-y divide-[color:var(--border-soft)] rounded-xl border border-border" aria-label="Pipeline">
      {pipelineRows(project).map(step => {
        const { id } = step
        const label = codeStepLabel(id)
        const status: CodeStepStatus = step.status ?? 'pending'
        const duration = formatStepDuration(step.startedAt, step.finishedAt)
        const expanded = status === 'running' || status === 'failed' || status === 'waiting'
        const log = [step.log, status === 'failed' ? step.error : undefined].filter(Boolean).join('\n')
        return (
          <li key={id} className="px-4 py-2.5" data-step={id} data-status={status} aria-label={`${label} ${STATUS_TEXT[status] ?? status}`}>
            <div className="flex items-center gap-3">
              <StepIcon status={status} />
              <span className={cn('flex-1 text-sm', status === 'pending' ? 'text-muted-foreground' : 'text-foreground')}>{label}</span>
              {status === 'waiting' && <span className="text-xs text-[color:var(--warning)]">waiting</span>}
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
