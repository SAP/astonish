import { useState } from 'react'
import { Loader2, Workflow } from 'lucide-react'

import { startCodeProcess, type CodeProcessTrack } from '@/api/code'
import { Button } from '@/components/ui/button'
import { TrackSelect } from './CodeComposer'

export interface EscalateFactoryProps {
  sessionId: string
  /** Why the run cannot start right now (shown next to Start). */
  disabledReason?: string
  onStarted: () => void
}

/** "Take it from here (Factory)": hands the session's conversation to a Factory run. */
export default function EscalateFactory({ sessionId, disabledReason, onStarted }: EscalateFactoryProps) {
  const [open, setOpen] = useState(false)
  const [note, setNote] = useState('')
  const [track, setTrack] = useState<CodeProcessTrack | ''>('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  const start = async () => {
    setBusy(true)
    setError(null)
    try {
      const request = note.trim()
      await startCodeProcess(sessionId, { fromConversation: true, ...(request ? { request } : {}), ...(track ? { track } : {}) })
      setOpen(false)
      setNote('')
      onStarted()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  if (!open) {
    return (
      <div className="flex items-center gap-2 text-xs" data-testid="escalate-factory">
        <Button size="sm" variant="outline" onClick={() => setOpen(true)} data-testid="escalate-open">
          <Workflow className="size-3.5" aria-hidden /> Take it from here (Factory)
        </Button>
        <span className="text-muted-foreground">An Orchestrator and a team of agents continue this conversation and deliver it.</span>
      </div>
    )
  }
  return (
    <div className="space-y-2 rounded-lg border border-border p-3 text-xs" data-testid="escalate-factory">
      <p className="font-medium text-foreground">Take it from here (Factory)</p>
      <textarea
        aria-label="Factory note"
        value={note}
        onChange={e => setNote(e.target.value)}
        rows={2}
        placeholder="What should the team deliver? Leave empty to use the conversation."
        className="block w-full resize-y rounded-md border border-[color:var(--border-soft)] bg-background px-2 py-1.5 text-xs text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring/50"
      />
      <div className="flex items-center gap-2">
        <TrackSelect value={track} onChange={setTrack} disabled={busy} />
        <div className="flex-1" />
        {disabledReason && <span className="text-[11px] text-muted-foreground">{disabledReason}</span>}
        <Button size="sm" variant="ghost" onClick={() => { setOpen(false); setError(null) }} disabled={busy}>Cancel</Button>
        <Button size="sm" onClick={() => { void start() }} disabled={busy || !!disabledReason} data-testid="escalate-start">
          {busy ? <Loader2 className="size-3.5 animate-spin" aria-hidden /> : <Workflow className="size-3.5" aria-hidden />} Start
        </Button>
      </div>
      {error && <p role="alert" className="text-destructive">{error}</p>}
    </div>
  )
}
