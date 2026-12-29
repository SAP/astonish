import { useState } from 'react'
import { Plus, Trash2 } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { FIELD, rulesUsingCondition } from './packDraft'
import type { PackTabProps } from './PackTeamTab'

const ID_FROM = (text: string) => text.toLowerCase().replace(/[^a-z0-9]+/g, '_').replace(/^_+|_+$/g, '').slice(0, 40)

/**
 * Conditions (the pack's flags): properties of a request the model checks
 * when a run starts, e.g. "The request changes the UI". A rule can apply
 * only when a condition holds.
 */
export default function PackConditions({ draft, onChange, readOnly }: PackTabProps) {
  const [text, setText] = useState('')
  const flags = draft.flags ?? []
  const newID = ID_FROM(text)
  const canAdd = newID !== '' && !/^[0-9]/.test(newID) && !flags.some(f => f.id === newID)

  return (
    <section className="space-y-2 rounded-xl border border-border px-4 py-3" aria-label="Conditions" data-testid="studio-conditions">
      <h3 className="text-xs font-medium text-foreground">Conditions</h3>
      <p className="text-[11px] text-muted-foreground">
        When a run starts, the model checks the request against these descriptions. A rule can apply only when a condition holds (for example, wait for the UX design only when the request changes the UI).
      </p>
      {flags.length === 0 && <p className="text-xs text-muted-foreground">No conditions: every rule always applies.</p>}
      {flags.map((f, i) => {
        const used = rulesUsingCondition(draft, f.id)
        return (
          <div key={f.id} className="flex items-center gap-2">
            <Input
              aria-label={`Condition ${f.id}`}
              value={f.description}
              disabled={readOnly}
              onChange={e => onChange(d => { d.flags![i] = { ...d.flags![i], description: e.target.value } })}
            />
            <span className="shrink-0 text-[11px] text-muted-foreground">{used} rule{used === 1 ? '' : 's'}</span>
            {!readOnly && (
              <Button
                size="sm"
                variant="ghost"
                aria-label={`Remove condition ${f.id}`}
                title={used > 0 ? 'Used by rules; change those rules first' : 'Remove'}
                disabled={used > 0}
                onClick={() => onChange(d => { d.flags = (d.flags ?? []).filter(x => x.id !== f.id) })}
              >
                <Trash2 aria-hidden />
              </Button>
            )}
          </div>
        )
      })}
      {!readOnly && (
        <div className="flex items-end gap-2">
          <label className={`${FIELD} flex-1`}>
            <span>New condition</span>
            <Input aria-label="New condition" value={text} placeholder="The request changes the database schema" onChange={e => setText(e.target.value)} />
          </label>
          <Button size="sm" variant="outline" disabled={!canAdd} onClick={() => { onChange(d => { d.flags = [...(d.flags ?? []), { id: newID, description: text.trim() }] }); setText('') }}>
            <Plus aria-hidden /> Add
          </Button>
        </div>
      )}
    </section>
  )
}
