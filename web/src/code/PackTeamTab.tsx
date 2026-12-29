import { useState } from 'react'
import { Plus, Trash2 } from 'lucide-react'

import type { CodePackRole } from '@/api/code'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { FIELD, ID_RE, kindsOwnedBy, removeRole, splitList, type PackDraft } from './packDraft'

export interface PackTabProps {
  draft: PackDraft
  /** Applies a change to a copy of the draft. */
  onChange: (fn: (d: PackDraft) => void) => void
  readOnly: boolean
}

/** Team tab: the roles (agents) of the process. */
export default function PackTeamTab({ draft, onChange, readOnly }: PackTabProps) {
  const [newID, setNewID] = useState('')
  const [newName, setNewName] = useState('')
  const [hint, setHint] = useState<string | null>(null)
  const idTaken = draft.roles.some(r => r.id === newID)
  const canAdd = ID_RE.test(newID) && !idTaken && newName.trim() !== ''

  const update = (i: number, patch: Partial<CodePackRole>) => onChange(d => { d.roles[i] = { ...d.roles[i], ...patch } })
  const remove = (id: string) => {
    const owned = kindsOwnedBy(draft, id)
    if (owned.length > 0) {
      setHint(`${draft.roles.find(r => r.id === id)?.name ?? id} owns ${owned.map(k => k.label).join(', ')}. Give that work to another role first.`)
      return
    }
    setHint(null)
    onChange(d => { removeRole(d, id) })
  }
  const add = () => {
    onChange(d => { d.roles.push({ id: newID, name: newName.trim(), instructions: `You are the ${newName.trim()}.` }) })
    setNewID('')
    setNewName('')
  }

  return (
    <div className="space-y-3">
      {hint && <p role="alert" className="text-xs text-destructive">{hint}</p>}
      {draft.roles.map((r, i) => (
        <section key={r.id} className="space-y-2 rounded-xl border border-border px-4 py-3" aria-label={`Role ${r.name}`} data-testid={`studio-role-${r.id}`}>
          <div className="flex items-center gap-2">
            <code className="rounded bg-muted px-1.5 py-0.5 font-mono text-[11px] text-muted-foreground">{r.id}</code>
            <div className="flex-1" />
            {!readOnly && (
              <Button size="sm" variant="ghost" aria-label={`Remove role ${r.name}`} onClick={() => remove(r.id)}>
                <Trash2 aria-hidden />
              </Button>
            )}
          </div>
          <div className="grid gap-2 sm:grid-cols-2">
            <label className={FIELD}>
              <span>Name</span>
              <Input aria-label="Role name" value={r.name} disabled={readOnly} onChange={e => update(i, { name: e.target.value })} />
            </label>
            <label className={FIELD}>
              <span>Model (optional)</span>
              <Input aria-label="Role model" value={r.model ?? ''} placeholder="Team default" disabled={readOnly} onChange={e => update(i, { model: e.target.value || undefined })} />
            </label>
          </div>
          <label className={FIELD}>
            <span>Description</span>
            <Input aria-label="Role description" value={r.description ?? ''} disabled={readOnly} onChange={e => update(i, { description: e.target.value || undefined })} />
          </label>
          <label className={FIELD}>
            <span>Instructions</span>
            <Textarea aria-label="Role instructions" value={r.instructions} disabled={readOnly} rows={6} className="font-mono text-xs" onChange={e => update(i, { instructions: e.target.value })} />
          </label>
          <div className="grid gap-2 sm:grid-cols-2">
            <label className={FIELD}>
              <span>Tool groups (comma-separated; empty = default)</span>
              <Input aria-label="Role tool groups" value={(r.toolGroups ?? []).join(', ')} disabled={readOnly} onChange={e => { const v = splitList(e.target.value); update(i, { toolGroups: v.length ? v : undefined }) }} />
            </label>
            <label className={FIELD}>
              <span>Documents it owns (comma-separated)</span>
              <Input aria-label="Role documents" value={(r.ownsDocs ?? []).join(', ')} disabled={readOnly} onChange={e => { const v = splitList(e.target.value); update(i, { ownsDocs: v.length ? v : undefined }) }} />
            </label>
          </div>
        </section>
      ))}
      {!readOnly && (
        <div className="flex flex-wrap items-end gap-2 rounded-xl border border-dashed border-border px-4 py-3">
          <label className={FIELD}>
            <span>New role id</span>
            <Input aria-label="New role id" value={newID} placeholder="security" onChange={e => setNewID(e.target.value)} className="w-40" />
          </label>
          <label className={FIELD}>
            <span>Name</span>
            <Input aria-label="New role name" value={newName} placeholder="Security Reviewer" onChange={e => setNewName(e.target.value)} className="w-56" />
          </label>
          <Button size="sm" variant="outline" onClick={add} disabled={!canAdd}>
            <Plus aria-hidden /> Add role
          </Button>
          {idTaken && <span className="text-xs text-destructive">That id is taken.</span>}
        </div>
      )}
    </div>
  )
}
