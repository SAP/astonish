import { useState } from 'react'
import { Check, Loader2, Sparkles, X } from 'lucide-react'

import { assistCodeLibraryPack, type CodeLibraryProposal } from '@/api/code'
import { Button } from '@/components/ui/button'
import { Textarea } from '@/components/ui/textarea'
import PackFlow from './PackFlow'
import type { PackDraft } from './packDraft'

export interface PackAssistProps {
  draft: PackDraft
  /** Applies the proposed pack to the draft (the user still saves). */
  onApply: (next: PackDraft) => void
}

const EXAMPLES = 'For example: "Add a security review after QA that needs approval when the risk is high", or "Skip the UX design for bug fixes".'

/** "Describe a change": the model proposes changes, the server validates them, and the user reviews the new flow before applying. */
export default function PackAssist({ draft, onApply }: PackAssistProps) {
  const [open, setOpen] = useState(false)
  const [text, setText] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [proposal, setProposal] = useState<CodeLibraryProposal | null>(null)

  const propose = async () => {
    setBusy(true)
    setError(null)
    setProposal(null)
    try {
      const p = await assistCodeLibraryPack({ pack: draft, request: text.trim() })
      if (!p.ok || !p.pack) setError(p.error || 'The model could not propose a valid change.')
      else setProposal(p)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const apply = () => {
    if (!proposal?.pack) return
    onApply(proposal.pack)
    setProposal(null)
    setText('')
    setOpen(false)
  }

  if (!open) {
    return (
      <Button size="sm" variant="outline" onClick={() => setOpen(true)}>
        <Sparkles aria-hidden /> Describe a change
      </Button>
    )
  }

  return (
    <section className="space-y-2 rounded-xl border border-border bg-card/60 px-4 py-3" aria-label="Describe a change" data-testid="studio-assist">
      <div className="flex items-center gap-2">
        <Sparkles className="size-3.5 text-primary" aria-hidden />
        <span className="text-xs font-medium text-foreground">Describe a change</span>
        <div className="flex-1" />
        <Button size="sm" variant="ghost" aria-label="Close" onClick={() => { setOpen(false); setProposal(null); setError(null) }}><X aria-hidden /></Button>
      </div>
      <p className="text-[11px] text-muted-foreground">
        The model proposes roles, work, rules and approvals; they are checked like any process and shown below before anything changes. {EXAMPLES}
      </p>
      <Textarea
        aria-label="Change to make"
        rows={2}
        value={text}
        disabled={busy}
        maxLength={4000}
        onChange={e => { setText(e.target.value); setError(null) }}
      />
      <div className="flex items-center gap-2">
        <Button size="sm" onClick={() => { void propose() }} disabled={busy || text.trim() === ''}>
          {busy && <Loader2 className="animate-spin" aria-hidden />}
          Propose
        </Button>
        {busy && <span className="text-xs text-muted-foreground">Thinking…</span>}
      </div>
      {error && <p role="alert" data-testid="studio-assist-error" className="text-xs text-destructive">{error}</p>}
      {proposal?.pack && (
        <div className="space-y-2 rounded-lg border border-dashed border-[color:var(--border-soft)] px-3 py-2" data-testid="studio-proposal">
          {proposal.summary && <p className="text-xs font-medium text-foreground">{proposal.summary}</p>}
          <ul className="list-disc space-y-0.5 pl-5 text-xs text-muted-foreground">
            {(proposal.changes ?? []).map((c, i) => <li key={i}>{c}</li>)}
          </ul>
          <p className="text-[11px] text-muted-foreground">The flow after this change:</p>
          <div data-testid="studio-proposal-flow"><PackFlow draft={proposal.pack} /></div>
          <div className="flex items-center gap-2">
            <Button size="sm" onClick={apply}><Check aria-hidden /> Apply to draft</Button>
            <Button size="sm" variant="ghost" onClick={() => setProposal(null)}>Discard</Button>
            <span className="text-[11px] text-muted-foreground">Applying changes only the draft; review the tabs and Save.</span>
          </div>
        </div>
      )}
    </section>
  )
}
