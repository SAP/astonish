import type { CodePackDoc, CodePackGate, CodePackKind, CodePackRisk, CodePackRole, CodePackRule, CodePackRuleType } from '@/api/code'

/** A Process Studio draft: the full pack being edited. */
export type PackDraft = CodePackDoc

/** How a kind's result is approved (maps to the pack's gates). */
export type GateMode = 'auto' | 'approval' | 'risk'

export const GATE_MODES: { id: GateMode; label: string; description: string }[] = [
  { id: 'auto', label: 'Automatic', description: 'The work continues as soon as the result is done.' },
  { id: 'approval', label: 'Approval', description: 'A person approves the result before the blocked work starts.' },
  { id: 'risk', label: 'Risk-based', description: 'Approval is needed only when the reported risk reaches the threshold.' },
]

export const RULE_TYPES: Record<CodePackRuleType, string> = {
  requires: 'Requires',
  owner: 'Owner only',
  blocked_parent: 'Wait for clarifications',
  exclusive: 'One at a time',
  loop_limit: 'Review loop limit',
  interrupt_limit: 'Interrupt limit',
  deliver_requires: 'Delivery requires',
}

export const RISK_LEVELS: CodePackRisk[] = ['low', 'medium', 'high']

/** Class of a labelled form field in the Studio tabs. */
export const FIELD = 'block space-y-1 text-xs text-muted-foreground'

export const ID_RE = /^[a-z0-9][a-z0-9_-]{0,39}$/
export const KIND_ID_RE = /^[A-Za-z0-9][A-Za-z0-9_-]*$/
export const PREFIX_RE = /^[A-Z]{2,6}$/

export function cloneDraft(d: PackDraft): PackDraft {
  return JSON.parse(JSON.stringify(d)) as PackDraft
}

/** Replaces d's content with next in place, keeping d's id, version and library metadata. */
export function replaceDraft(d: PackDraft, next: PackDraft): PackDraft {
  const keep = { id: d.id, version: d.version, library: d.library }
  const rec = d as unknown as Record<string, unknown>
  for (const k of Object.keys(rec)) delete rec[k]
  Object.assign(d, cloneDraft(next), keep)
  if (!keep.library) delete d.library
  return d
}

/** Kinds that appear in the flow (clarifications are answered in place). */
export function flowKinds(d: PackDraft): CodePackKind[] {
  return d.kinds.filter(k => !k.clarification)
}

/** The flow of a pack: columns of kinds, and the conditions some kinds run under. */
export interface PackFlowLayout {
  columns: string[][]
  /** Kinds needed only under conditions: kind → the condition ids. */
  conditional: Map<string, string[]>
}

/**
 * Derives the flow from the pack: a kind comes after the kinds its
 * `requires` rules need and after the kinds whose gates block it; review
 * kinds come after work kinds. A kind that other work needs only under a
 * condition (a rule's `whenFlag`) is reported as conditional. Cycles go in
 * a last column.
 */
export function flowOf(d: PackDraft): PackFlowLayout {
  const kinds = flowKinds(d)
  const ids = new Set(kinds.map(k => k.id))
  const deps = new Map<string, Set<string>>(kinds.map(k => [k.id, new Set<string>()]))
  const add = (k: string, need: string) => {
    if (k !== need && ids.has(k) && ids.has(need)) deps.get(k)!.add(need)
  }
  const neededPlain = new Set<string>()
  const neededUnder = new Map<string, Set<string>>()
  for (const r of d.rules) {
    if (r.type !== 'requires' || !r.kind) continue
    for (const n of r.needs ?? []) {
      add(r.kind, n)
      if (!r.whenFlag) neededPlain.add(n)
      else {
        if (!neededUnder.has(n)) neededUnder.set(n, new Set())
        neededUnder.get(n)!.add(r.whenFlag)
      }
    }
  }
  for (const g of d.gates ?? []) {
    for (const b of g.blocks ?? []) add(b, g.kind)
  }
  const work = kinds.filter(k => k.work).map(k => k.id)
  for (const k of kinds) {
    if (k.review) work.forEach(w => add(k.id, w))
  }
  const layer = new Map<string, number>()
  const visiting = new Set<string>()
  const cyclic = new Set<string>()
  const depth = (k: string): number => {
    if (layer.has(k)) return layer.get(k)!
    if (visiting.has(k)) { cyclic.add(k); return 0 }
    visiting.add(k)
    let n = 0
    for (const dep of deps.get(k) ?? []) n = Math.max(n, depth(dep) + 1)
    visiting.delete(k)
    layer.set(k, n)
    return n
  }
  kinds.forEach(k => depth(k.id))
  const columns: string[][] = []
  for (const k of kinds) {
    if (cyclic.has(k.id)) continue
    const n = layer.get(k.id) ?? 0
    while (columns.length <= n) columns.push([])
    columns[n].push(k.id)
  }
  const compact = columns.filter(c => c.length > 0)
  if (cyclic.size > 0) compact.push(kinds.filter(k => cyclic.has(k.id)).map(k => k.id))
  const conditional = new Map<string, string[]>()
  for (const [k, flags] of neededUnder) {
    if (!neededPlain.has(k)) conditional.set(k, [...flags])
  }
  return { columns: compact, conditional }
}

/** The plain description of a condition (a flag), else its id. */
export function conditionText(d: PackDraft, id: string): string {
  return d.flags?.find(f => f.id === id)?.description || id
}

/** Rules that apply only under the condition (a condition in use cannot be removed). */
export function rulesUsingCondition(d: PackDraft, id: string): number {
  return d.rules.filter(r => r.whenFlag === id).length
}

export function gatesOf(d: PackDraft, kind: string): CodePackGate[] {
  return (d.gates ?? []).filter(g => g.kind === kind)
}

export function gateModeOf(d: PackDraft, kind: string): GateMode {
  const g = gatesOf(d, kind)[0]
  if (!g) return 'auto'
  return g.riskAtLeast ? 'risk' : 'approval'
}

/** The kinds a new gate on kind blocks by default: every kind that comes after it. */
function defaultBlocks(d: PackDraft, kind: string): string[] {
  const { columns } = flowOf(d)
  const at = columns.findIndex(c => c.includes(kind))
  if (at < 0) return []
  return columns.slice(at + 1).flat()
}

function gateID(d: PackDraft, kind: string): string {
  const base = kind.toLowerCase().replace(/[^a-z0-9_-]/g, '-').replace(/^[^a-z0-9]+/, '') || 'gate'
  const taken = new Set((d.gates ?? []).filter(g => g.kind !== kind).map(g => g.id))
  let id = base
  for (let i = 2; taken.has(id); i++) id = `${base}-${i}`
  return id
}

/** Sets how kind is approved; the draft is changed in place and returned. */
export function setGateMode(d: PackDraft, kind: string, mode: GateMode, opts: { approver?: string; riskAtLeast?: CodePackRisk; blocks?: string[] } = {}): PackDraft {
  const others = (d.gates ?? []).filter(g => g.kind !== kind)
  if (mode === 'auto') {
    d.gates = others
    return d
  }
  const cur = gatesOf(d, kind)[0]
  const g: CodePackGate = cur ? { ...cur } : { id: gateID(d, kind), kind, blocks: defaultBlocks(d, kind) }
  if (opts.approver !== undefined) g.approver = opts.approver || undefined
  if (opts.blocks !== undefined) g.blocks = opts.blocks
  if (mode === 'risk') g.riskAtLeast = opts.riskAtLeast ?? g.riskAtLeast ?? 'medium'
  else delete g.riskAtLeast
  if (!g.approver) delete g.approver
  d.gates = [...others, g]
  return d
}

/** A ready-made addition: a role, its kind and the rules that place it in the flow. */
export interface PackPreset {
  id: string
  label: string
  role: CodePackRole
  kind: CodePackKind
  rules: CodePackRule[]
}

export const PACK_PRESETS: PackPreset[] = [
  {
    id: 'security',
    label: 'Security reviewer',
    role: {
      id: 'security',
      name: 'Security Reviewer',
      description: 'Reviews the change for security issues.',
      instructions: 'You are the Security Reviewer. Review the changed code for injection, authorization bypass, secret handling and data exposure. Write security-review.md with each finding (description, file:line, how to reproduce) and report verdict "approved" or "changes_requested" with one finding per problem. Never change the code yourself.',
      ownsDocs: ['security-review.md'],
    },
    kind: { id: 'SEC', label: 'Security review', prefix: 'SEC', owner: 'security', review: true, produces: 'security-review.md' },
    rules: [],
  },
  {
    id: 'docs',
    label: 'Docs writer',
    role: {
      id: 'docs',
      name: 'Docs Writer',
      description: 'Writes user-facing documentation for the change.',
      instructions: 'You are the Docs Writer. Read the requirements and write docs.md: what changed for users, how to use it and any migration steps. Keep it short and concrete.',
      ownsDocs: ['docs.md'],
    },
    kind: { id: 'DOC', label: 'Documentation', prefix: 'DOC', owner: 'docs', produces: 'docs.md' },
    rules: [{ type: 'requires', kind: 'DOC', needs: ['REQ'], satisfiedByPrior: true, reason: 'Documentation follows the requirements.' }],
  },
]

/** Adds a preset (once); ids already in the pack are skipped. Changes d in place. */
export function addRolePreset(d: PackDraft, preset: PackPreset): PackDraft {
  if (!d.roles.some(r => r.id === preset.role.id)) d.roles = [...d.roles, { ...preset.role }]
  const kindIDs = new Set(d.kinds.map(k => k.id))
  const prefixes = new Set(d.kinds.map(k => k.prefix))
  if (!kindIDs.has(preset.kind.id) && !prefixes.has(preset.kind.prefix)) {
    d.kinds = [...d.kinds, { ...preset.kind }]
    kindIDs.add(preset.kind.id)
    const rules = preset.rules.filter(r => (r.needs ?? []).every(n => kindIDs.has(n)))
    d.rules = [...d.rules, ...rules.map(r => ({ ...r }))]
  }
  return d
}

/** Kinds owned by role (a role that owns kinds cannot be removed). */
export function kindsOwnedBy(d: PackDraft, role: string): CodePackKind[] {
  return d.kinds.filter(k => k.owner === role)
}

export function removeRole(d: PackDraft, role: string): PackDraft {
  d.roles = d.roles.filter(r => r.id !== role)
  return d
}

/** Removes kind and the rules and gates that name it. Changes d in place. */
export function removeKind(d: PackDraft, kind: string): PackDraft {
  d.kinds = d.kinds.filter(k => k.id !== kind)
  const strip = (xs?: string[]) => xs?.filter(x => x !== kind)
  d.rules = d.rules
    .filter(r => r.kind !== kind)
    .map(r => ({ ...r, needs: strip(r.needs), unlessKind: strip(r.unlessKind), allDone: strip(r.allDone), atLeastOne: strip(r.atLeastOne) }))
    .filter(r => r.type !== 'requires' || (r.needs?.length ?? 0) > 0)
  d.gates = (d.gates ?? []).filter(g => g.kind !== kind).map(g => ({ ...g, blocks: strip(g.blocks) }))
  if (d.findingsKind === kind) d.findingsKind = undefined
  if (d.blockedKind === kind) d.blockedKind = undefined
  return d
}

function kindName(d: PackDraft, id: string): string {
  return d.kinds.find(k => k.id === id)?.label ?? id
}

/** A rule as a plain sentence. */
export function ruleSentence(r: CodePackRule, d: PackDraft): string {
  const names = (xs?: string[], sep = ' and ') => (xs ?? []).map(x => kindName(d, x)).join(sep)
  switch (r.type) {
    case 'requires':
      return `${kindName(d, r.kind ?? '')} waits for ${names(r.needs)}${r.whenFlag ? ` only when: ${conditionText(d, r.whenFlag)}` : ''}${r.satisfiedByPrior ? ' (an earlier delivery counts)' : ''}.`
    case 'owner':
      return 'Work goes only to the role that owns its kind.'
    case 'blocked_parent':
      return 'Work waits while it has open clarifications.'
    case 'exclusive':
      return `Only one role with ${r.capability ?? 'the capability'} works at a time.`
    case 'loop_limit':
      return `${kindName(d, r.kind ?? '')} may be sent back by reviews at most ${r.max || d.maxLoops || 3} times.`
    case 'interrupt_limit':
      return `${r.kind ? kindName(d, r.kind) : 'Work'} may be interrupted at most ${r.max || 2} times.`
    case 'deliver_requires': {
      const parts: string[] = []
      if (r.atLeastOne?.length) parts.push(`at least one ${names(r.atLeastOne, ' or ')} is done`)
      if (r.allDone?.length) parts.push(`every ${names(r.allDone)} is done or cancelled`)
      if (r.noBlocked) parts.push('nothing is blocked')
      if (r.reviewAfterWork) parts.push('an approved review came after the last change')
      return `Delivery requires that ${parts.join(', ') || 'no handoff is running'}.`
    }
  }
  return r.type
}

export function splitList(text: string): string[] {
  return text.split(',').map(s => s.trim()).filter(Boolean)
}
