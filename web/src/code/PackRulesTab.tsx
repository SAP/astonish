import { Plus, Trash2 } from 'lucide-react'

import type { CodePackRule } from '@/api/code'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import PackConditions from './PackConditions'
import { FIELD, RULE_TYPES, flowKinds, ruleSentence } from './packDraft'
import type { PackTabProps } from './PackTeamTab'

const SELECT = 'h-8 rounded-md border border-input bg-background px-2 text-sm text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring/50 disabled:opacity-50'

export interface PackRulesTabProps extends PackTabProps {
  /** Opens the YAML tab (for rules this form does not edit). */
  onEditYaml: () => void
}

/** Rules tab: what must happen before work starts, loop limits and what delivery requires. */
export default function PackRulesTab({ draft, onChange, readOnly, onEditYaml }: PackRulesTabProps) {
  const kinds = flowKinds(draft)
  const update = (i: number, patch: Partial<CodePackRule>) => onChange(d => { d.rules[i] = { ...d.rules[i], ...patch } })
  const kindChecks = (i: number, field: 'needs' | 'allDone' | 'atLeastOne') => {
    const set = new Set(draft.rules[i][field] ?? [])
    return (
      <div className="flex flex-wrap gap-3 text-xs text-foreground">
        {kinds.map(k => (
          <label key={k.id} className="inline-flex items-center gap-1.5">
            <input
              type="checkbox"
              aria-label={`${field} ${k.label}`}
              checked={set.has(k.id)}
              disabled={readOnly}
              onChange={e => update(i, { [field]: kinds.map(x => x.id).filter(id => (id === k.id ? e.target.checked : set.has(id))) })}
            />
            {k.label}
          </label>
        ))}
      </div>
    )
  }
  const kindSelect = (i: number, any?: boolean) => (
    <select aria-label="Rule kind" className={SELECT} value={draft.rules[i].kind ?? ''} disabled={readOnly} onChange={e => update(i, { kind: e.target.value || undefined })}>
      {any && <option value="">Any work</option>}
      {kinds.map(k => <option key={k.id} value={k.id}>{k.label}</option>)}
    </select>
  )

  return (
    <div className="space-y-3">
      <PackConditions draft={draft} onChange={onChange} readOnly={readOnly} />
      <label className={FIELD}>
        <span>Default review loop limit</span>
        <Input type="number" min={1} max={20} aria-label="Max loops" className="w-24" value={draft.maxLoops ?? ''} placeholder="3" disabled={readOnly}
          onChange={e => onChange(d => { const n = Number(e.target.value); d.maxLoops = n > 0 ? n : undefined })} />
      </label>
      {draft.rules.map((r, i) => (
        <section key={i} className="space-y-2 rounded-xl border border-border px-4 py-3" aria-label={`Rule ${i + 1}`} data-testid={`studio-rule-${i}`}>
          <div className="flex items-center gap-2">
            <span className="text-xs font-medium text-foreground">{RULE_TYPES[r.type] ?? r.type}</span>
            <span className="min-w-0 flex-1 truncate text-xs text-muted-foreground">{ruleSentence(r, draft)}</span>
            {!readOnly && (
              <Button size="sm" variant="ghost" aria-label={`Remove rule ${i + 1}`} onClick={() => onChange(d => { d.rules.splice(i, 1) })}>
                <Trash2 aria-hidden />
              </Button>
            )}
          </div>
          {r.type === 'requires' && (
            <div className="space-y-2">
              <div className="flex flex-wrap items-end gap-3">
                <label className={FIELD}><span>Work</span>{kindSelect(i)}</label>
                <label className={FIELD}>
                  <span>Only when</span>
                  <select aria-label="Rule condition" className={SELECT} value={r.whenFlag ?? ''} disabled={readOnly} onChange={e => update(i, { whenFlag: e.target.value || undefined })}>
                    <option value="">Always</option>
                    {(draft.flags ?? []).map(f => <option key={f.id} value={f.id}>{f.description || f.id}</option>)}
                  </select>
                </label>
                <label className="inline-flex items-center gap-1.5 pb-1.5 text-xs text-muted-foreground">
                  <input type="checkbox" checked={!!r.satisfiedByPrior} disabled={readOnly} onChange={e => update(i, { satisfiedByPrior: e.target.checked || undefined })} />
                  An earlier delivery counts
                </label>
              </div>
              <div className="space-y-1"><span className="text-xs text-muted-foreground">Waits for</span>{kindChecks(i, 'needs')}</div>
              <label className={FIELD}>
                <span>Reason (shown when the rule refuses)</span>
                <Input aria-label="Rule reason" value={r.reason ?? ''} disabled={readOnly} onChange={e => update(i, { reason: e.target.value || undefined })} />
              </label>
            </div>
          )}
          {(r.type === 'loop_limit' || r.type === 'interrupt_limit') && (
            <div className="flex flex-wrap items-end gap-3">
              <label className={FIELD}><span>Work</span>{kindSelect(i, r.type === 'interrupt_limit')}</label>
              <label className={FIELD}>
                <span>At most</span>
                <Input type="number" min={1} max={20} aria-label="Rule max" className="w-24" value={r.max ?? ''} placeholder={r.type === 'loop_limit' ? String(draft.maxLoops || 3) : '2'} disabled={readOnly}
                  onChange={e => { const n = Number(e.target.value); update(i, { max: n > 0 ? n : undefined }) }} />
              </label>
            </div>
          )}
          {r.type === 'deliver_requires' && (
            <div className="space-y-2">
              <div className="space-y-1"><span className="text-xs text-muted-foreground">At least one done</span>{kindChecks(i, 'atLeastOne')}</div>
              <div className="space-y-1"><span className="text-xs text-muted-foreground">All done or cancelled</span>{kindChecks(i, 'allDone')}</div>
              <div className="flex flex-wrap gap-4 text-xs text-muted-foreground">
                <label className="inline-flex items-center gap-1.5"><input type="checkbox" checked={!!r.noBlocked} disabled={readOnly} onChange={e => update(i, { noBlocked: e.target.checked || undefined })} /> Nothing blocked</label>
                <label className="inline-flex items-center gap-1.5"><input type="checkbox" checked={!!r.reviewAfterWork} disabled={readOnly} onChange={e => update(i, { reviewAfterWork: e.target.checked || undefined })} /> Approved review after the last change</label>
              </div>
            </div>
          )}
          {(r.type === 'owner' || r.type === 'blocked_parent' || r.type === 'exclusive') && (
            <button type="button" className="text-xs text-primary hover:underline" onClick={onEditYaml}>Edit in YAML</button>
          )}
        </section>
      ))}
      {!readOnly && kinds.length > 0 && (
        <Button size="sm" variant="outline" onClick={() => onChange(d => { d.rules.push({ type: 'requires', kind: kinds[kinds.length - 1].id, needs: [kinds[0].id] }) })}>
          <Plus aria-hidden /> Add a “requires” rule
        </Button>
      )}
    </div>
  )
}
