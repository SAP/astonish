import { useState } from 'react'
import { Plus, Trash2 } from 'lucide-react'

import type { CodePackKind, CodePackRisk } from '@/api/code'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { cn } from '@/lib/utils'
import {
  FIELD, GATE_MODES, KIND_ID_RE, PACK_PRESETS, PREFIX_RE, RISK_LEVELS,
  addRolePreset, flowKinds, gateModeOf, gatesOf, removeKind, setGateMode, type GateMode,
} from './packDraft'
import type { PackTabProps } from './PackTeamTab'

const SELECT = 'h-8 w-full rounded-md border border-input bg-background px-2 text-sm text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring/50 disabled:opacity-50'

/** Work & approvals tab: the kinds of work, who owns them and how their results are approved. */
export default function PackWorkTab({ draft, onChange, readOnly }: PackTabProps) {
  const [newKind, setNewKind] = useState('')
  const kindTaken = draft.kinds.some(k => k.id === newKind || k.prefix === newKind)
  const canAdd = KIND_ID_RE.test(newKind) && PREFIX_RE.test(newKind) && !kindTaken

  const update = (id: string, patch: Partial<CodePackKind>) => onChange(d => {
    const i = d.kinds.findIndex(k => k.id === id)
    if (i >= 0) d.kinds[i] = { ...d.kinds[i], ...patch }
  })

  return (
    <div className="space-y-3">
      {draft.kinds.map(k => (
        <section key={k.id} className="space-y-2 rounded-xl border border-border px-4 py-3" aria-label={`Work ${k.label}`} data-testid={`studio-kind-${k.id}`}>
          <div className="flex items-center gap-2">
            <code className="rounded bg-muted px-1.5 py-0.5 font-mono text-[11px] text-muted-foreground">{k.id}</code>
            <span className="text-sm font-medium text-foreground">{k.label}</span>
            <div className="flex-1" />
            {!readOnly && (
              <Button size="sm" variant="ghost" aria-label={`Remove work ${k.label}`} onClick={() => onChange(d => { removeKind(d, k.id) })}>
                <Trash2 aria-hidden />
              </Button>
            )}
          </div>
          {k.clarification ? (
            <p className="text-xs text-muted-foreground">Clarification (answered by the role asked). Answers are never gated.</p>
          ) : (
            <>
              <div className="grid gap-2 sm:grid-cols-3">
                <label className={FIELD}>
                  <span>Label</span>
                  <Input aria-label="Work label" value={k.label} disabled={readOnly} onChange={e => update(k.id, { label: e.target.value })} />
                </label>
                <label className={FIELD}>
                  <span>Owner</span>
                  <select aria-label="Work owner" className={SELECT} value={k.owner ?? ''} disabled={readOnly} onChange={e => update(k.id, { owner: e.target.value || undefined })}>
                    <option value="">Any role</option>
                    {draft.roles.map(r => <option key={r.id} value={r.id}>{r.name}</option>)}
                  </select>
                </label>
                <label className={FIELD}>
                  <span>Document it produces</span>
                  <Input aria-label="Work document" value={k.produces ?? ''} placeholder="none" disabled={readOnly} onChange={e => update(k.id, { produces: e.target.value || undefined })} />
                </label>
              </div>
              <div className="flex flex-wrap gap-4 text-xs text-muted-foreground">
                <label className="inline-flex items-center gap-1.5">
                  <input type="checkbox" checked={!!k.work} disabled={readOnly} onChange={e => update(k.id, { work: e.target.checked || undefined })} /> Changes code
                </label>
                <label className="inline-flex items-center gap-1.5">
                  <input type="checkbox" checked={!!k.review} disabled={readOnly} onChange={e => update(k.id, { review: e.target.checked || undefined })} /> Reviews changes
                </label>
              </div>
              <Approval draft={draft} kind={k} onChange={onChange} readOnly={readOnly} />
            </>
          )}
        </section>
      ))}
      {!readOnly && (
        <div className="flex flex-wrap items-end gap-2 rounded-xl border border-dashed border-border px-4 py-3">
          <label className={FIELD}>
            <span>Add work from preset</span>
            <select
              aria-label="Add work from preset"
              className={cn(SELECT, 'w-52')}
              value=""
              onChange={e => {
                const preset = PACK_PRESETS.find(p => p.id === e.target.value)
                if (preset) onChange(d => { addRolePreset(d, preset) })
              }}
            >
              <option value="">Choose…</option>
              {PACK_PRESETS.map(p => <option key={p.id} value={p.id} disabled={draft.kinds.some(k => k.id === p.kind.id)}>{p.label}</option>)}
            </select>
          </label>
          <label className={FIELD}>
            <span>New kind (2-6 capital letters)</span>
            <Input aria-label="New kind id" value={newKind} placeholder="PERF" onChange={e => setNewKind(e.target.value.toUpperCase())} className="w-32" />
          </label>
          <Button size="sm" variant="outline" disabled={!canAdd} onClick={() => { onChange(d => { d.kinds.push({ id: newKind, label: newKind, prefix: newKind }) }); setNewKind('') }}>
            <Plus aria-hidden /> New kind
          </Button>
        </div>
      )}
    </div>
  )
}

function Approval({ draft, kind, onChange, readOnly }: PackTabProps & { kind: CodePackKind }) {
  const mode = gateModeOf(draft, kind.id)
  const gate = gatesOf(draft, kind.id)[0]
  const set = (m: GateMode, opts: Parameters<typeof setGateMode>[3] = {}) => onChange(d => { setGateMode(d, kind.id, m, opts) })
  const others = flowKinds(draft).filter(k => k.id !== kind.id)
  const blocks = new Set(gate?.blocks ?? [])
  return (
    <div className="space-y-2 rounded-lg bg-muted/40 px-3 py-2">
      <div role="radiogroup" aria-label={`Approval for ${kind.label}`} className="inline-flex rounded-lg bg-muted p-0.5">
        {GATE_MODES.map(m => (
          <button
            key={m.id}
            type="button"
            role="radio"
            aria-checked={mode === m.id}
            title={m.description}
            disabled={readOnly}
            onClick={() => set(m.id)}
            className={cn('h-7 rounded-md px-2.5 text-xs font-medium disabled:opacity-60', mode === m.id ? 'bg-background text-foreground shadow-sm' : 'text-muted-foreground hover:text-foreground')}
          >
            {m.label}
          </button>
        ))}
      </div>
      <p className="text-[11px] text-muted-foreground">{GATE_MODES.find(m => m.id === mode)?.description}</p>
      {gate && (
        <div className="space-y-2">
          <div className="grid gap-2 sm:grid-cols-3">
            <label className={FIELD}>
              <span>Approver</span>
              <Input aria-label="Approver" value={gate.approver ?? ''} placeholder="requester" disabled={readOnly} onChange={e => set(mode, { approver: e.target.value })} />
            </label>
            {mode === 'risk' && (
              <label className={FIELD}>
                <span>When risk is at least</span>
                <select aria-label="Risk threshold" className={SELECT} value={gate.riskAtLeast ?? 'medium'} disabled={readOnly} onChange={e => set('risk', { riskAtLeast: e.target.value as CodePackRisk })}>
                  {RISK_LEVELS.map(r => <option key={r} value={r}>{r}</option>)}
                </select>
              </label>
            )}
          </div>
          <fieldset className="space-y-1">
            <legend className="text-xs text-muted-foreground">Waits for the approval</legend>
            <div className="flex flex-wrap gap-3 text-xs">
              {others.map(o => (
                <label key={o.id} className="inline-flex items-center gap-1.5 text-foreground">
                  <input
                    type="checkbox"
                    checked={blocks.has(o.id)}
                    disabled={readOnly}
                    onChange={e => set(mode, { blocks: others.map(x => x.id).filter(id => (id === o.id ? e.target.checked : blocks.has(id))) })}
                  />
                  {o.label}
                </label>
              ))}
            </div>
          </fieldset>
        </div>
      )}
    </div>
  )
}
