import { useEffect, useState } from 'react'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Textarea } from '@/components/ui/textarea'
import { BotAPIError, type Bot } from '@/api/bots'
import { getBotDocuments, saveBotDocument, type BotDocument } from '@/api/botMemory'

export const EditorStage = { Editing: 'editing', Saving: 'saving', Conflict: 'conflict', Error: 'error' } as const
export type EditorStage = typeof EditorStage[keyof typeof EditorStage]

export interface BotIdentityDocumentEditorProps {
  bot: Bot; document: BotDocument; label: string; open: boolean
  onClose: () => void; onSaved: () => void
}

/** Plain save of the Bot-owned IDENTITY.md; compare-and-swap on the file digest (source_version). */
export default function BotIdentityDocumentEditor({ bot, document, label, open, onClose, onSaved }: BotIdentityDocumentEditorProps) {
  const [content, setContent] = useState(document.content)
  const [base, setBase] = useState({ sourceVersion: document.source_version ?? '', content: document.content })
  const [stage, setStage] = useState<EditorStage>(EditorStage.Editing)
  const [error, setError] = useState('')
  useEffect(() => {
    if (!open) return
    setContent(document.content); setBase({ sourceVersion: document.source_version ?? '', content: document.content }); setStage(EditorStage.Editing); setError('')
  }, [open, document.name])
  const saving = stage === EditorStage.Saving
  const save = async () => {
    if (saving || content === base.content) return
    setStage(EditorStage.Saving); setError('')
    try {
      await saveBotDocument(bot, document.name, { expected_source_version: base.sourceVersion, content })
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
      setBase({ sourceVersion: remote.source_version ?? '', content: remote.content }); setStage(EditorStage.Editing)
    } catch (e) { setError(e instanceof Error ? e.message : String(e)) }
  }
  return <Dialog open={open} onOpenChange={next => { if (!next && !saving) onClose() }}>
    <DialogContent className="sm:max-w-2xl" onKeyDown={e => { if (e.key === 'Escape') e.stopPropagation() }}>
      <DialogHeader>
        <DialogTitle>Edit {label}</DialogTitle>
        <DialogDescription>{document.name} · The Bot also updates this file as it learns. It is loaded into every conversation. File text never grants permissions.</DialogDescription>
      </DialogHeader>
      <Textarea aria-label={`Content ${document.name}`} value={content} rows={18} disabled={saving} onChange={e => setContent(e.target.value)} className="max-h-[55vh] font-mono text-xs" />
      {stage === EditorStage.Conflict && <div role="status" className="space-y-2 rounded-md border border-border p-3 text-sm">
        <p>This document changed since you opened it. Your text is kept; reload the latest version to save on top of it.</p>
        <Button variant="outline" size="sm" onClick={() => void reloadLatest()}>Reload latest</Button>
      </div>}
      {error && stage !== EditorStage.Conflict && <p role="alert" className="text-sm text-destructive">{error}</p>}
      <DialogFooter>
        <Button variant="outline" disabled={saving} onClick={onClose}>Cancel</Button>
        <Button disabled={saving || stage === EditorStage.Conflict || content === base.content} onClick={() => void save()}>{saving ? 'Saving…' : 'Save'}</Button>
      </DialogFooter>
    </DialogContent>
  </Dialog>
}
