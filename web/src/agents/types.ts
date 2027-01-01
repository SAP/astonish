// Neutral view model of an agent-team run (Code Cloud Factory runs, Bots).
//
// It mirrors the JSON shape of the process view the server returns for a run
// (`run.pack`, `run.items`, `run.roles`, `run.handoffs`), so an adapter only
// has to narrow its own API type to it. The kit never imports a product API:
// Code maps through `web/src/code/agentView.ts`.

export const AgentRunStatus = {
  Running: 'running',
  WaitingUser: 'waiting_user',
  Paused: 'paused',
  Interrupted: 'interrupted',
  Failed: 'failed',
  Delivered: 'delivered',
  Cancelled: 'cancelled',
} as const
// eslint-disable-next-line no-redeclare -- const + type pair (same pattern as api/code.ts)
export type AgentRunStatus = typeof AgentRunStatus[keyof typeof AgentRunStatus]

export const AgentItemStatus = {
  Open: 'open',
  Assigned: 'assigned',
  Active: 'active',
  /** The item waits on an answer from the user (Bots). */
  WaitingUser: 'waiting_user',
  Blocked: 'blocked',
  Done: 'done',
  Cancelled: 'cancelled',
} as const
// eslint-disable-next-line no-redeclare -- const + type pair (same pattern as api/code.ts)
export type AgentItemStatus = typeof AgentItemStatus[keyof typeof AgentItemStatus]

/** Board groups, in display order. */
export const AgentItemGroup = {
  InProgress: 'in_progress',
  WaitingOnYou: 'waiting_on_you',
  Blocked: 'blocked',
  Open: 'open',
  Done: 'done',
  Cancelled: 'cancelled',
} as const
// eslint-disable-next-line no-redeclare -- const + type pair (same pattern as api/code.ts)
export type AgentItemGroup = typeof AgentItemGroup[keyof typeof AgentItemGroup]

export const AGENT_ITEM_GROUPS: { group: AgentItemGroup; label: string; statuses: AgentItemStatus[] }[] = [
  { group: AgentItemGroup.InProgress, label: 'In progress', statuses: [AgentItemStatus.Active, AgentItemStatus.Assigned] },
  { group: AgentItemGroup.WaitingOnYou, label: 'Waiting on you', statuses: [AgentItemStatus.WaitingUser] },
  { group: AgentItemGroup.Blocked, label: 'Blocked', statuses: [AgentItemStatus.Blocked] },
  { group: AgentItemGroup.Open, label: 'Open', statuses: [AgentItemStatus.Open] },
  { group: AgentItemGroup.Done, label: 'Done', statuses: [AgentItemStatus.Done] },
  { group: AgentItemGroup.Cancelled, label: 'Cancelled', statuses: [AgentItemStatus.Cancelled] },
]

export interface AgentUsage {
  inputTokens: number
  outputTokens: number
  seconds: number
}

export interface AgentFileRef {
  path: string
  /** null when the workspace is not running (unknown). */
  exists: boolean | null
}

export interface AgentPackRole {
  id: string
  name: string
  description?: string
  /** The agent's brief: what it does and how (Markdown). */
  instructions?: string
  /** The agent's chosen model ('' / absent = Default). */
  provider?: string
  model?: string
}

export interface AgentPackKind {
  id: string
  label: string
  prefix: string
  owner?: string
  work?: boolean
  review?: boolean
  clarification?: boolean
}

export interface AgentPackView {
  id: string
  name: string
  version: string
  digest: string
  roles: AgentPackRole[]
  kinds: AgentPackKind[]
  rules: string
}

/** Typed kinds of work handled outside a team. */
export const AgentExternalKind = { Bot: 'bot', Code: 'code' } as const
// eslint-disable-next-line no-redeclare -- const + type pair
export type AgentExternalKind = (typeof AgentExternalKind)[keyof typeof AgentExternalKind]

/** State of a Code Cloud request a Bot tracks (pkg/process ExternalCodeState). */
export const AgentCodeState = {
  Starting: 'starting', Working: 'working', NeedsApproval: 'needs_approval', Done: 'done', Delivered: 'delivered', Failed: 'failed',
} as const
// eslint-disable-next-line no-redeclare -- const + type pair
export type AgentCodeState = (typeof AgentCodeState)[keyof typeof AgentCodeState]

/** How a Code Cloud request runs: one coding agent, or the Factory process. */
export const AgentCodeMode = { Normal: 'normal', Factory: 'factory' } as const
// eslint-disable-next-line no-redeclare -- const + type pair
export type AgentCodeMode = (typeof AgentCodeMode)[keyof typeof AgentCodeMode]

/** Work handed outside the team: another Bot, or a Code Cloud run. */
export interface AgentExternalRef {
  type: AgentExternalKind
  botId?: string
  scope?: string
  name?: string
  sessionId?: string
  projectId?: string
  /** The delivered result (a pull request). */
  url?: string
  /** Code Cloud requests: how it runs, the Factory process, its state and latest status. */
  mode?: AgentCodeMode
  process?: string
  state?: AgentCodeState
  note?: string
  /** Factory gate ids already reported to the Bot. */
  gates?: string[]
}

export interface AgentItemView {
  id: string
  kind: string
  title: string
  detail?: string
  owner: string
  status: AgentItemStatus
  parent?: string
  docs: AgentFileRef[]
  loops: number
  answer?: string
  verdict?: string
  interrupts?: number
  external?: AgentExternalRef
  /** Bots: the work this item belongs to. */
  work?: string
}

/** Runtime state of one pack role. */
export interface AgentRoleView {
  sessionId?: string
  /** Bot only: session per work. */
  sessions?: Record<string, string>
  /** Bot only: the work the role last ran. */
  work?: string
  status: 'idle' | 'running' | 'failed'
  usage: AgentUsage
  turns: number
}

export interface AgentHandoffView {
  id: string
  role: string
  items: string[]
  /** Bots: the work this handoff belongs to. */
  work?: string
  status: 'pending' | 'running' | 'done' | 'failed'
  attempt: number
  report?: string
  summary?: string
  error?: string
  interrupted?: boolean
  recoveries?: number
  elapsedSeconds?: number
  progress?: { actions: string[]; changes?: string; updatedAt: string }
  redirects?: number
  redirect?: string
  stopRequested?: 'redirect' | 'stop'
  stopReason?: string
}

export interface AgentRefusal {
  rule: string
  reason: string
}

export interface AgentRunView {
  id: string
  pack: AgentPackView
  request: string
  status: AgentRunStatus
  waitingUser: boolean
  items: AgentItemView[]
  roles: Record<string, AgentRoleView>
  handoffs: AgentHandoffView[]
  lastRefusal?: AgentRefusal
  usage: AgentUsage
  error?: string
  startedAt: string
  updatedAt: string
  finishedAt?: string
  recoveredAt?: string
  recoveries?: number
  interruptReason?: string
  /** Bots: the run's works (active first, newest activity first). */
  works?: AgentWorkView[]
  /** Bots: deleted works whose files are not removed yet. */
  workCleanups?: AgentWorkCleanupView[]
  /** Bots: the folder agents save into (default outputs). */
  artifactsDir?: string
}

/** A deleted Bot work whose files are not removed yet. */
export interface AgentWorkCleanupView {
  work: string
  attempts?: number
  lastError?: string
  nextAt?: string
  blocked?: boolean
}

/** Derived status of a Bot work. */
export const AgentWorkStatus = { Active: 'active', Done: 'done' } as const
// eslint-disable-next-line no-redeclare -- const + type pair (same pattern as api/code.ts)
export type AgentWorkStatus = typeof AgentWorkStatus[keyof typeof AgentWorkStatus]

/** One work of a Bot: its own tasks, specialist conversations and folder. */
export interface AgentWorkView {
  id: string
  title: string
  status: AgentWorkStatus
  open: number
  done: number
  total: number
  roles: string[]
  createdAt: string
  updatedAt: string
}

/** A work with its items; work is null for the General group (no work). */
export interface AgentWorkGroup {
  work: AgentWorkView | null
  items: AgentItemView[]
}

/**
 * The run's items grouped by work, in run.works order. Items without a work
 * (or with one the list does not know) go to a trailing General group, present
 * only when it has items.
 */
export function groupWorks(run: Pick<AgentRunView, 'items' | 'works'>): AgentWorkGroup[] {
  const works = run.works ?? []
  const known = new Set(works.map(w => w.id))
  const out: AgentWorkGroup[] = works.map(w => ({ work: w, items: run.items.filter(it => it.work === w.id) }))
  const general = run.items.filter(it => !it.work || !known.has(it.work))
  if (general.length > 0) out.push({ work: null, items: general })
  return out
}

/** A work-item interrupt the lead requested on an open handoff. */
export interface AgentItemInterrupt {
  kind: 'redirected' | 'stopping'
  reason?: string
}

/** Display name of a role (the raw id when the pack does not know it). */
export function roleName(pack: AgentPackView | undefined, id: string): string {
  return pack?.roles.find(r => r.id === id)?.name || id
}

/** Label of an item kind (the raw id when the pack does not know it). */
export function kindLabel(pack: AgentPackView | undefined, id: string): string {
  return pack?.kinds.find(k => k.id === id)?.label || id
}

export interface AgentItemGroupView {
  group: AgentItemGroup
  label: string
  items: AgentItemView[]
}

/** The run's items grouped for the board, in display order; empty groups are omitted. */
export function groupItems(run: Pick<AgentRunView, 'items'>): AgentItemGroupView[] {
  return AGENT_ITEM_GROUPS
    .map(g => ({ group: g.group, label: g.label, items: run.items.filter(it => g.statuses.includes(it.status)) }))
    .filter(g => g.items.length > 0)
}

/** Items whose open handoff a server restart cut off → the attempt it is on. */
export function restartedAttempts(run: Pick<AgentRunView, 'handoffs'>): Record<string, number> {
  const out: Record<string, number> = {}
  for (const h of run.handoffs) {
    if ((h.status !== 'pending' && h.status !== 'running') || !h.recoveries) continue
    const attempt = h.status === 'pending' ? h.attempt + 1 : h.attempt
    for (const id of h.items) out[id] = attempt
  }
  return out
}

/** Items whose open handoff the lead redirected or is stopping. */
export function interruptStates(run: Pick<AgentRunView, 'handoffs'>): Record<string, AgentItemInterrupt> {
  const out: Record<string, AgentItemInterrupt> = {}
  for (const h of run.handoffs) {
    if (h.status === 'running' && h.stopRequested) {
      for (const id of h.items) out[id] = { kind: 'stopping', reason: h.stopReason }
    } else if (h.status === 'pending' && h.redirect) {
      for (const id of h.items) out[id] = { kind: 'redirected', reason: h.redirect }
    }
  }
  return out
}

/** Open handoffs a server restart cut off. */
export function restartedHandoffs(run: Pick<AgentRunView, 'handoffs'>): number {
  return run.handoffs.filter(h => (h.status === 'pending' || h.status === 'running') && h.recoveries).length
}

/** One tab of AgentTabs. */
export interface AgentTabRole {
  id: string
  name: string
  /** Unset while the role has no session yet (the tab is disabled). */
  sessionId?: string
  running?: boolean
  description?: string
}

/** The run's pack roles as tabs, in pack order. */
export function tabRolesFromRun(run: Pick<AgentRunView, 'pack' | 'roles'>): AgentTabRole[] {
  return run.pack.roles.map(r => {
    const st = run.roles[r.id]
    return {
      id: r.id,
      name: r.name || r.id,
      // A Bot role opens its current work's session; others their single session.
      sessionId: (st?.work && st.sessions?.[st.work]) || st?.sessionId,
      running: st?.status === 'running',
      description: r.description,
    }
  })
}
