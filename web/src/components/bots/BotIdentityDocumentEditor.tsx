import { useEffect, useState } from 'react'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { BotAPIError, type Bot } from '@/api/bots'
import { getBotDocuments, saveBotDocument, type BotDocument } from '@/api/botMemory'

export const EditorStage = { Editing: 'editing', Saving: 'saving', Conflict: 'conflict', Error: 'error' } as const
export type EditorStage = typeof EditorStage[keyof typeof EditorStage]

export interface BotIdentityDocumentEditorProps {
  bot: Bot; document: BotDocument; label: string; revision: number; open: boolean
  onClose: () => void; onSaved: () => void
}

/** Separate reviewed editor: saves only through PUT /documents/{name} with explicit confirmation. */
export default function BotIdentityDocumentEditor({ bot, document, label, revision, open, onClose, onSaved }: BotIdentityDocumentEditorProps) {
  const [content, setContent] = useState(document.content)
  const [base, setBase] = useState({ revision, content: document.content })
  const [reason, setReason] = useState('')
  const [stage, setStage] = useState<EditorStage>(EditorStage.Editing)
  const [error, setError] = useState('')
  useEffect(() => {
    if (!open) return
    setContent(document.content); setBase({ revision, content: document.content }); setReason(''); setStage(EditorStage.Editing); setError('')
  }, [open, document.name])
  const saving = stage === EditorStage.Saving
  const save = async () => {
    if (saving || !reason.trim() || content === base.content) return
    setStage(EditorStage.Saving); setError('')
    try {
      await saveBotDocument(bot, document.name, { expected_revision: base.revision, content, reason: reason.trim(), confirmed: true })
      onSaved(); onClose()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
      setStage(e instanceof BotAPIError && e.status === 409 ? EditorStage.Conflict : EditorStage.Error)
    }
  }
  const reloadLatest = async () => {
    setError('')
    try {
      const latest = await getBotDocuments(bot)
      const remote = latest.documents.find(d => d.name === document.name)
      if (!remote) { setError('Document is no longer available.'); return }
      setBase({ revision: latest.revision, content: remote.content }); setStage(EditorStage.Editing)
    } catch (e) { setError(e instanceof Error ? e.message : String(e)) }
  }
  return <Dialog open={open} onOpenChange={next => { if (!next && !saving) onClose() }}>
    <DialogContent className="sm:max-w-2xl" onKeyDown={e => { if (e.key === 'Escape') e.stopPropagation() }}>
      <DialogHeader>
        <DialogTitle>Edit {label}</DialogTitle>
        <DialogDescription>{document.name} · Changes are saved as a reviewed edit and are loaded into every conversation. File text never grants permissions.</DialogDescription>
      </DialogHeader>
      <Textarea aria-label={`Content ${document.name}`} value={content} rows={18} disabled={saving} onChange={e => setContent(e.target.value)} className="max-h-[55vh] font-mono text-xs" />
      <Input aria-label="Reason for change" placeholder="Reason for change (required)" value={reason} disabled={saving} onChange={e => setReason(e.target.value)} />
      {stage === EditorStage.Conflict && <div role="status" className="space-y-2 rounded-md border border-border p-3 text-sm">
        <p>This document changed since you opened it. Your text is kept; reload the latest version to save on top of it.</p>
        <Button variant="outline" size="sm" onClick={() => void reloadLatest()}>Reload latest</Button>
      </div>}
      {error && stage !== EditorStage.Conflict && <p role="alert" className="text-sm text-destructive">{error}</p>}
      <DialogFooter>
        <Button variant="outline" disabled={saving} onClick={onClose}>Cancel</Button>
        <Button disabled={saving || stage === EditorStage.Conflict || !reason.trim() || content === base.content} onClick={() => void save()}>{saving ? 'Saving…' : 'Save'}</Button>
      </DialogFooter>
    </DialogContent>
  </Dialog>
}
