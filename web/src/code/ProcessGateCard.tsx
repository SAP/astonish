import { useMemo, useState } from 'react'
import { AlertCircle, FileText, Loader2, Lock, RotateCcw } from 'lucide-react'

import {
  CodeApiError, decideCodeProcessGate, getCodeProcess, getCodeProcessGate,
  type CodeProcessGate, type CodeProcessGateDetail, type CodeProcessView,
} from '@/api/code'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'
import { lineDiff } from './gateDiff'

export interface ProcessGateCardProps {
  sessionId: string
  gate: CodeProcessGate
  /** Called with the view after a decision (or a fresh one after a 409). */
  onDecided: (view: CodeProcessView) => void
  /** Opens a document in the Files tab (only when the container runs). */
  onOpenFile?: (path: string) => void
  /** Tighter layout for the chat column. */
  compact?: boolean
}

function errText(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

type GateDetailDoc = CodeProcessGateDetail['documents'][number]

/** One gated document: the full text, or the changes against the approved version (computed once). */
function GateDocDetail({ doc }: { doc: GateDetailDoc }) {
  const diff = useMemo(
    () => (doc.exists && doc.approvedText ? lineDiff(doc.approvedText, doc.text) : null),
    [doc.exists, doc.approvedText, doc.text],
  )
  return (
    <div>
      <p className="mb-0.5 font-mono text-[10px] text-muted-foreground">{doc.path}</p>
      <pre className="max-h-64 overflow-auto rounded-md border border-[color:var(--border-soft)] bg-background p-2 text-[11px] leading-snug whitespace-pre-wrap" data-testid="process-gate-diff">
        {!doc.exists
          ? <span className="text-muted-foreground">The document does not exist.</span>
          : diff
            ? diff.map((l, i) => (
              <div
                key={i}
                className={cn(l.kind === 'add' && 'text-[color:var(--success)]', l.kind === 'del' && 'text-destructive', l.kind === 'same' && 'text-muted-foreground')}
                data-diff={l.kind}
              >
                {l.kind === 'add' ? '+ ' : l.kind === 'del' ? '− ' : '  '}{l.text}
              </div>
            ))
            : doc.text}
      </pre>
      {doc.truncated && (
        <p className="mt-0.5 text-[10px] text-muted-foreground" data-testid="process-gate-truncated">
          Only the start of the document is shown; open it in Files for the full text. Approval covers the whole file.
        </p>
      )}
    </div>
  )
}

/** The gated documents. */
function GateDetail({ detail }: { detail: CodeProcessGateDetail }) {
  return (
    <div className="space-y-2">
      {detail.documents.map(d => <GateDocDetail key={d.path} doc={d} />)}
    </div>
  )
}

/** An approval gate: what to review, and Approve / Request changes. Only the user decides gates. */
export default function ProcessGateCard({ sessionId, gate, onDecided, onOpenFile, compact }: ProcessGateCardProps) {
  const [open, setOpen] = useState(false)
  const [detail, setDetail] = useState<CodeProcessGateDetail | null>(null)
  const [detailBusy, setDetailBusy] = useState(false)
  const [detailError, setDetailError] = useState<string | null>(null)
  const [asking, setAsking] = useState(false)
  const [feedback, setFeedback] = useState('')
  const [busy, setBusy] = useState<null | 'approve' | 'request_changes'>(null)
  const [error, setError] = useState<string | null>(null)
  const changed = gate.documents.some(d => d.changed)

  const loadDetail = async () => {
    setDetailBusy(true)
    setDetailError(null)
    try {
      setDetail(await getCodeProcessGate(sessionId, gate.id))
    } catch (err) {
      setDetailError(errText(err))
    } finally {
      setDetailBusy(false)
    }
  }
  const toggle = () => {
    const next = !open
    setOpen(next)
    if (next && !detail && !detailBusy) void loadDetail()
  }
  const decide = async (decision: 'approve' | 'request_changes') => {
    setBusy(decision)
    setError(null)
    try {
      const view = await decideCodeProcessGate(sessionId, gate.id, decision === 'approve' ? { decision } : { decision, feedback: feedback.trim() })
      onDecided(view)
    } catch (err) {
      if (err instanceof CodeApiError && err.status === 409) {
        setError('This approval was already decided')
        try {
          onDecided(await getCodeProcess(sessionId))
        } catch {
          // The poll refreshes the view later.
        }
      } else {
        setError(errText(err))
      }
    } finally {
      setBusy(null)
    }
  }

  return (
    <div
      className={cn('space-y-2 rounded-lg border border-[color:var(--warning,var(--border))] bg-muted/40 text-xs', compact ? 'p-2.5' : 'p-3')}
      data-testid="process-gate-card"
      data-gate={gate.id}
    >
      <div className="flex items-center gap-2">
        <Lock className="size-3.5 shrink-0 text-[color:var(--warning,var(--foreground))]" aria-hidden />
        <p className="min-w-0 flex-1 font-medium text-foreground">
          Approval needed · {gate.kindLabel} <span className="font-mono text-[10px] text-muted-foreground">{gate.id}</span>
        </p>
        <span className="shrink-0 text-[11px] text-muted-foreground">Approver: {gate.approver}</span>
      </div>
      {gate.reason && <p className="text-muted-foreground">{gate.reason}</p>}
      <div className="flex flex-wrap gap-1">
        {gate.documents.map(d => (
          <button
            key={d.path}
            type="button"
            onClick={() => onOpenFile?.(d.path)}
            disabled={!onOpenFile}
            title={d.path}
            className="inline-flex items-center gap-1 rounded-md border border-[color:var(--border-soft)] px-1.5 py-0.5 font-mono text-[10px] text-foreground hover:bg-[color:var(--item-hover)] disabled:cursor-default disabled:hover:bg-transparent"
          >
            <FileText className="size-3" aria-hidden />
            {d.path.split('/').pop()}
            {(d.changed || d.new || !d.exists) && (
              <span className="font-sans text-muted-foreground">· {!d.exists ? 'missing' : d.changed ? 'changed since approval' : 'new'}</span>
            )}
          </button>
        ))}
      </div>
      <button type="button" onClick={toggle} aria-expanded={open} className="text-[11px] text-primary hover:underline" data-testid="process-gate-toggle">
        {open ? 'Hide' : changed ? 'Show changes' : 'Show document'}
      </button>
      {open && (
        detailBusy ? (
          <div role="status" aria-label="Loading document" className="flex justify-center py-2"><Loader2 className="size-4 animate-spin text-muted-foreground" aria-hidden /></div>
        ) : detailError ? (
          <div role="alert" className="flex items-center gap-2 text-destructive" data-testid="process-gate-detail-error">
            <AlertCircle className="size-3.5" aria-hidden />
            <span className="flex-1">{detailError}</span>
            <Button size="sm" variant="outline" className="h-6 px-2 text-[11px]" onClick={() => { void loadDetail() }}>
              <RotateCcw className="size-3" aria-hidden /> Retry
            </Button>
          </div>
        ) : detail ? <GateDetail detail={detail} /> : null
      )}
      {asking && (
        <div className="space-y-1.5">
          <textarea
            aria-label="What should change?"
            data-testid="process-gate-feedback"
            value={feedback}
            onChange={e => setFeedback(e.target.value)}
            rows={3}
            maxLength={4000}
            placeholder="What should change?"
            className="block w-full resize-y rounded-md border border-[color:var(--border-soft)] bg-background px-2 py-1.5 text-xs text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
          />
        </div>
      )}
      <div className="flex items-center gap-2">
        {asking ? (
          <>
            <Button size="sm" onClick={() => { void decide('request_changes') }} disabled={busy !== null || !feedback.trim()} data-testid="process-gate-send">
              {busy === 'request_changes' && <Loader2 className="size-3.5 animate-spin" aria-hidden />} Send
            </Button>
            <Button size="sm" variant="ghost" onClick={() => { setAsking(false); setFeedback('') }} disabled={busy !== null}>Cancel</Button>
          </>
        ) : (
          <>
            <Button size="sm" onClick={() => { void decide('approve') }} disabled={busy !== null} data-testid="process-gate-approve">
              {busy === 'approve' && <Loader2 className="size-3.5 animate-spin" aria-hidden />} Approve
            </Button>
            <Button size="sm" variant="outline" onClick={() => setAsking(true)} disabled={busy !== null} data-testid="process-gate-request-changes">
              Request changes
            </Button>
          </>
        )}
      </div>
      {error && <p role="alert" className="text-destructive" data-testid="process-gate-error">{error}</p>}
    </div>
  )
}
