import { useEffect, useState } from 'react'
import { AlertCircle, Loader2 } from 'lucide-react'

import { createCodeSessionPR, fetchCodeGitLog, type CodeGitPR } from '@/api/code'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Textarea } from '@/components/ui/textarea'

export interface CreatePRDialogProps {
  sessionId: string
  branch: string
  defaultBase: string
  /** Uncommitted changes are committed with the title before the push. */
  dirty: number
  open: boolean
  onOpenChange: (open: boolean) => void
  onCreated: (pr: CodeGitPR) => void
  /** Called when GitHub needs a (new) sign-in. */
  onNeedsConnect: () => void
}

/**
 * Opens a pull request for the session's branch. The server pushes the
 * branch first and returns the already-open PR instead of a duplicate.
 */
export default function CreatePRDialog({ sessionId, branch, defaultBase, dirty, open, onOpenChange, onCreated, onNeedsConnect }: CreatePRDialogProps) {
  const [title, setTitle] = useState('')
  const [body, setBody] = useState('')
  const [base, setBase] = useState(defaultBase)
  const [draft, setDraft] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  // Prefill from the last commit each time the dialog opens.
  useEffect(() => {
    if (!open) return
    setError(null)
    setBase(defaultBase)
    let cancelled = false
    fetchCodeGitLog(sessionId, 1).then(log => {
      if (!cancelled && log[0]) setTitle(t => t || log[0].subject)
    }).catch(() => { /* title stays editable */ })
    return () => { cancelled = true }
  }, [open, sessionId, defaultBase])

  const submit = async () => {
    setBusy(true)
    setError(null)
    try {
      const pr = await createCodeSessionPR(sessionId, { title: title.trim(), body, base: base.trim() || undefined, draft })
      setTitle('')
      setBody('')
      setDraft(false)
      onCreated(pr)
    } catch (err) {
      const msg = (err as Error).message
      if (/connect github/i.test(msg)) onNeedsConnect()
      else setError(msg)
    } finally {
      setBusy(false)
    }
  }

  return (
    <Dialog open={open} onOpenChange={next => { if (!busy) onOpenChange(next) }}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>Create pull request</DialogTitle>
          <DialogDescription>
            From <span className="font-mono">{branch}</span>. The branch is pushed first
            {dirty > 0 ? `, and ${dirty} uncommitted change${dirty === 1 ? ' is' : 's are'} committed with the title` : ''}.
          </DialogDescription>
        </DialogHeader>
        <div className="space-y-3">
          <div className="space-y-1.5">
            <Label htmlFor="pr-title">Title</Label>
            <Input id="pr-title" value={title} maxLength={256} onChange={e => setTitle(e.target.value)} placeholder="Defaults to the last commit message" />
          </div>
          <div className="space-y-1.5">
            <Label htmlFor="pr-body">Description</Label>
            <Textarea id="pr-body" value={body} rows={6} onChange={e => setBody(e.target.value)} placeholder="What changed and why (markdown)" />
          </div>
          <div className="flex items-end gap-4">
            <div className="flex-1 space-y-1.5">
              <Label htmlFor="pr-base">Base branch</Label>
              <Input id="pr-base" value={base} onChange={e => setBase(e.target.value)} className="font-mono" />
            </div>
            <label className="flex items-center gap-2 pb-2 text-sm">
              <Checkbox checked={draft} onCheckedChange={v => setDraft(v === true)} aria-label="Draft" /> Draft
            </label>
          </div>
          {error && (
            <p className="flex items-start gap-1.5 text-sm text-destructive" role="alert">
              <AlertCircle className="mt-0.5 size-4 shrink-0" aria-hidden />{error}
            </p>
          )}
        </div>
        <DialogFooter>
          <Button variant="ghost" onClick={() => onOpenChange(false)} disabled={busy}>Cancel</Button>
          <Button onClick={() => { void submit() }} disabled={busy || !base.trim()}>
            {busy && <Loader2 className="size-4 animate-spin" aria-hidden />} Create pull request
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
