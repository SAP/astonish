import { useState, type ReactNode } from 'react'
import { AlertCircle, Check, ChevronDown, ChevronRight, Loader, PauseCircle } from 'lucide-react'
import FileEditPreview from './FileEditPreview'
import ToolStepDetail from './ToolStepDetail'
import { toolTitle, toolTitleText, toolView } from './toolPresentation'
import {
  activityStats,
  activitySummary,
  type ActivityEntry,
  type ActivityStats,
  type ToolActivityStep,
} from './toolActivity'

interface ToolActivityBlockProps {
  entries: ActivityEntry[]
  renderMessage: (message: Extract<ActivityEntry, { kind: 'message' }>['message'], index: number) => ReactNode
  /** True when this block is the trailing activity during an active stream. */
  streaming?: boolean
  /** Stable key prefix for the block (e.g. activity start index). */
  blockId: string
}

function StepStatusIcon({ status }: { status: ToolActivityStep['status'] }) {
  if (status === 'running') {
    return <Loader size={12} className="animate-spin shrink-0" style={{ color: 'var(--text-muted)' }} />
  }
  if (status === 'error') {
    return <AlertCircle size={12} className="shrink-0" style={{ color: 'var(--danger)' }} />
  }
  return <Check size={12} className="shrink-0" style={{ color: 'var(--text-muted)' }} />
}

function TrailingMetric({ stats }: { stats: ActivityStats }) {
  if (stats.kind === 'diff') {
    return (
      <span className="flex items-center gap-1.5 shrink-0 text-xs font-medium tabular-nums" data-testid="activity-diff">
        {stats.added > 0 && (
          <span style={{ color: 'var(--success)' }}>+{stats.added}</span>
        )}
        {stats.removed > 0 && (
          <span style={{ color: 'var(--danger)' }}>-{stats.removed}</span>
        )}
      </span>
    )
  }
  return (
    <span
      className="shrink-0 text-[10px] font-medium px-1.5 py-0.5 rounded tabular-nums"
      data-testid="activity-badge"
      style={{
        // --brand is solid text; --accent is a translucent surface tint (unreadable as color).
        color: 'var(--brand)',
        background: 'var(--accent-soft)',
      }}
    >
      {stats.count}
    </span>
  )
}

/**
 * Cursor-style tool activity line with brand lead, secondary rest, and trailing metric.
 * Collapsed by default; expands to paired call/result steps.
 * Uses --brand (not --accent) for lead text so light and dark stay readable.
 */
export default function ToolActivityBlock({ entries, renderMessage, streaming = false, blockId }: ToolActivityBlockProps) {
  const [expanded, setExpanded] = useState(false)
  const [expandedSteps, setExpandedSteps] = useState<Set<number>>(new Set())

  const steps = entries.flatMap(entry => entry.kind === 'tool' ? [entry.step] : [])
  const summary = activitySummary(steps, { streaming })
  const stats = activityStats(steps)
  const showSpinner = summary.variant === 'running'
  if (!entries.length) return null

  const toggleStep = (stepIndex: number) => {
    setExpandedSteps(prev => {
      const next = new Set(prev)
      if (next.has(stepIndex)) next.delete(stepIndex)
      else next.add(stepIndex)
      return next
    })
  }

  return (
    <div
      className="my-0.5 text-sm"
      data-testid="tool-activity-block"
      data-block-id={blockId}
    >
      <button
        type="button"
        onClick={() => setExpanded(v => !v)}
        className="group inline-flex max-w-full items-center gap-1.5 py-0.5 text-left"
        style={{
          cursor: 'pointer',
          background: 'transparent',
          border: 'none',
        }}
        aria-expanded={expanded}
        aria-label={summary.text}
      >
        {showSpinner && (
          <Loader size={12} className="animate-spin shrink-0" style={{ color: 'var(--brand)' }} />
        )}
        {summary.variant === 'error' && !showSpinner && (
          <AlertCircle size={12} className="shrink-0" style={{ color: 'var(--danger)' }} />
        )}
        <span className="text-xs truncate min-w-0">
          {/* --brand works in light + dark; --accent is only a soft fill, not text */}
          <span style={{ color: 'var(--brand)', fontWeight: 500 }}>
            {summary.lead}
          </span>
          {summary.rest && (
            <span style={{ color: 'var(--text-secondary)', fontWeight: 400 }}>
              {summary.rest}
            </span>
          )}
          {summary.errorSuffix && (
            <span style={{ color: 'var(--danger)', fontWeight: 400 }}>
              {summary.errorSuffix}
            </span>
          )}
        </span>
        {!showSpinner && <TrailingMetric stats={stats} />}
        <span
          className="shrink-0 opacity-0 group-hover:opacity-100 transition-opacity"
          data-testid="activity-chevron"
          aria-hidden
        >
          {expanded ? (
            <ChevronDown size={14} style={{ color: 'var(--text-secondary)' }} />
          ) : (
            <ChevronRight size={14} style={{ color: 'var(--text-secondary)' }} />
          )}
        </span>
      </button>

      {expanded && (
        <div
          className="mt-1 rounded-lg overflow-hidden"
          style={{
            border: '1px solid var(--border-color)',
            background: 'var(--bg-secondary)',
          }}
        >
          {entries.map((entry) => {
            if (entry.kind === 'message') return (
              <div key={`${blockId}-message-${entry.index}`} className="p-3 min-w-0" data-activity-index={entry.index}>
                {renderMessage(entry.message, entry.index)}
              </div>
            )
            if (entry.kind === 'process') return (
              <div key={`${blockId}-process-${entry.index}`} className="px-3 py-2 text-xs text-muted-foreground whitespace-pre-wrap" data-activity-index={entry.index}>
                {entry.note.text}
              </div>
            )
            const step = entry.step
            const stepIndex = step.callIndex
            const stepOpen = expandedSteps.has(stepIndex)
            // A call that never got a result and is no longer streaming was
            // stopped for an approval (or interrupted): not "running".
            const stalled = step.status === 'running' && !streaming
            const title = toolTitle(step.toolName, step.args, stalled ? 'request' : step.status === 'running' ? 'running' : 'past')
            return (
              <div key={`${blockId}-step-${stepIndex}`} data-activity-index={entry.index}>
                {stepIndex > 0 && (
                  <div style={{ borderTop: '1px solid var(--border-color)' }} />
                )}
                <button
                  type="button"
                  onClick={() => toggleStep(stepIndex)}
                  className="w-full flex items-center gap-2 px-3 py-1.5 text-left hover:bg-black/5 dark:hover:bg-white/5"
                  style={{ color: 'var(--text-secondary)' }}
                  aria-expanded={stepOpen}
                  title={toolTitleText(title)}
                >
                  {stepOpen ? (
                    <ChevronDown size={12} className="shrink-0" style={{ color: 'var(--text-muted)' }} />
                  ) : (
                    <ChevronRight size={12} className="shrink-0" style={{ color: 'var(--text-muted)' }} />
                  )}
                  {stalled ? <PauseCircle size={12} className="shrink-0" style={{ color: 'var(--text-muted)' }} aria-label="No result" /> : <StepStatusIcon status={step.status} />}
                  <span className="min-w-0 flex-1 truncate text-xs" data-testid="tool-step-title">
                    <span style={{ color: 'var(--text-primary)' }}>{title.verb}</span>
                    {title.detail && (
                      <>
                        {' '}
                        <span className={title.mono ? 'font-mono' : undefined} style={{ color: 'var(--text-secondary)' }}>{title.detail}</span>
                      </>
                    )}
                  </span>
                  <code className="shrink-0 font-mono text-[10px]" style={{ color: 'var(--text-muted)' }}>{step.toolName}</code>
                </button>
                {stepOpen && (
                  <div className="px-3 pb-2 space-y-2">
                    <FileEditPreview step={step} />
                    <ToolStepDetail
                      view={toolView(step.toolName, step.args, step.result, step.status === 'running')}
                      waiting={!stalled && step.status === 'running' && step.result === undefined}
                    />
                    {stalled && (
                      <div className="py-1 text-xs" style={{ color: 'var(--text-muted)' }} data-testid="tool-step-stalled">
                        No result: the call waits for an approval or was interrupted.
                      </div>
                    )}
                  </div>
                )}
              </div>
            )
          })}

        </div>
      )}
    </div>
  )
}
