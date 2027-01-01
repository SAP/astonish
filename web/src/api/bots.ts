/**
 * Bots API client.
 *
 * A Bot is a Lead (the agent leading an agent-team run) living in a
 * retained sandbox session, plus a team pack of specialists that grows from
 * the conversation. Chat with the Lead uses ordinary Studio chat turns
 * with app `astonish_bot` and the Bot's `sessionId`.
 */
import { saveWorkspaceBlob, type CodeBrowserStatus, type CodeFileEntry, type CodeFileListing, type CodeProcessRun, type CodeSession } from './code'
import { teamFetch } from './teamContext'

/** Studio chat app name of every Bot turn and history read. */
export const BOT_APP = 'astonish_bot'

const BOTS_API = '/api/studio/bots'

export const BotScope = { Personal: 'personal', Team: 'team' } as const
// eslint-disable-next-line no-redeclare -- const + type pair (same pattern as api/code.ts)
export type BotScope = typeof BotScope[keyof typeof BotScope]

export type BotStatus = 'active' | 'paused' | 'deleted'

export interface BotTeamSummary {
  status: string
  open: number
  waiting: number
  working: number
  reason?: string
}

export interface BotView {
  id: string
  ownerId: string
  name: string
  description: string
  sessionId: string
  packId: string
  status: BotStatus
  avatar: string
  pinned: boolean
  createdAt: string
  updatedAt: string
  scope: BotScope
  session?: CodeSession
  team?: BotTeamSummary
  roles?: string[]
}

export interface BotProposalRole {
  id: string
  name: string
  description?: string
  instructions?: string
  toolGroups?: string[]
}

export interface BotProposal {
  id: string
  role: BotProposalRole
  status: 'pending' | 'approved' | 'rejected'
  at: string
}

export interface BotTeamEvent {
  at: string
  kind: string
  ref?: string
  status?: string
  text?: string
}

export interface BotLeadModel {
  /** The Lead's chosen model ('' = Default). */
  provider: string
  model: string
  /** What the Lead's model resolves to. */
  effectiveProvider: string
  effectiveModel: string
}

export interface BotTeamView {
  run: CodeProcessRun | null
  history: unknown[]
  proposals: BotProposal[]
  events: BotTeamEvent[]
  lead: BotLeadModel
}

export interface BotRoutineRun {
  runAt: string
  status: string
  reason?: string
}

export interface BotRoutine {
  id: string
  jobId: string
  name: string
  instruction: string
  whenText: string
  cron: string
  tz: string
  paused: boolean
  nextRun?: string
  lastRun?: string
  lastStatus?: string
  history: BotRoutineRun[]
  /** Results always go to the Bot's conversation; notify also sends them to linked channels. */
  notify: boolean
  /** Channel types to notify (empty: every linked channel). */
  notifyChannels: string[]
}

export interface CreateBotRequest {
  name: string
  message: string
  scope?: BotScope
}

export interface CreateBotResponse {
  bot: BotView
  session: string
}

export interface UpdateBotRequest {
  name?: string
  description?: string
  avatar?: string
  pinned?: boolean
}

/** Error from a Bots API call, carrying the HTTP status. */
export class BotApiError extends Error {
  status: number
  constructor(message: string, status: number) {
    super(message)
    this.name = 'BotApiError'
    this.status = status
  }
}

async function errorFrom(response: Response): Promise<Error> {
  let message = ''
  try {
    const text = await response.text()
    try {
      const parsed = JSON.parse(text) as { error?: unknown }
      message = typeof parsed.error === 'string' ? parsed.error : text
    } catch {
      message = text
    }
  } catch {
    // Body unreadable — fall back to the status text.
  }
  return new BotApiError(message || response.statusText || `HTTP ${response.status}`, response.status)
}

async function json<T>(response: Response): Promise<T> {
  if (!response.ok) throw await errorFrom(response)
  return response.json() as Promise<T>
}

const post = { method: 'POST' }
const jsonBody = (method: string, body: unknown): RequestInit => ({
  method,
  headers: { 'Content-Type': 'application/json' },
  body: JSON.stringify(body),
})

function botPath(id: string, suffix = ''): string {
  return `${BOTS_API}/${encodeURIComponent(id)}${suffix}`
}

function normalizeTeam(view: Partial<BotTeamView> | null | undefined): BotTeamView {
  const run = view?.run
  return {
    run: run ? {
      ...run,
      pack: { ...run.pack, roles: run.pack?.roles ?? [], kinds: run.pack?.kinds ?? [], rules: run.pack?.rules ?? '' },
      items: (run.items ?? []).map(it => ({ ...it, docs: it.docs ?? [] })),
      roles: run.roles ?? {},
      handoffs: run.handoffs ?? [],
      refusals: run.refusals ?? [],
      works: run.works ?? [],
      workCleanups: run.workCleanups ?? [],
    } : null,
    history: Array.isArray(view?.history) ? view.history : [],
    proposals: Array.isArray(view?.proposals) ? view.proposals : [],
    events: Array.isArray(view?.events) ? view.events : [],
    lead: {
      provider: view?.lead?.provider ?? '',
      model: view?.lead?.model ?? '',
      effectiveProvider: view?.lead?.effectiveProvider ?? '',
      effectiveModel: view?.lead?.effectiveModel ?? '',
    },
  }
}

function normalizeRoutine(r: BotRoutine): BotRoutine {
  return { ...r, history: Array.isArray(r.history) ? r.history : [], notify: !!r.notify, notifyChannels: Array.isArray(r.notifyChannels) ? r.notifyChannels : [] }
}

export async function listBots(): Promise<BotView[]> {
  const bots = await json<BotView[] | null>(await teamFetch(BOTS_API))
  return Array.isArray(bots) ? bots : []
}

export async function createBot(req: CreateBotRequest): Promise<CreateBotResponse> {
  return json<CreateBotResponse>(await teamFetch(BOTS_API, jsonBody('POST', req)))
}

export async function getBot(id: string): Promise<BotView> {
  return json<BotView>(await teamFetch(botPath(id)))
}

export async function updateBot(id: string, patch: UpdateBotRequest): Promise<BotView> {
  return json<BotView>(await teamFetch(botPath(id), jsonBody('PATCH', patch)))
}

export async function deleteBot(id: string): Promise<void> {
  const response = await teamFetch(botPath(id), { method: 'DELETE' })
  if (!response.ok) throw await errorFrom(response)
}

export async function pauseBot(id: string): Promise<BotView> {
  return json<BotView>(await teamFetch(botPath(id, '/pause'), post))
}

export async function resumeBot(id: string): Promise<BotView> {
  return json<BotView>(await teamFetch(botPath(id, '/resume'), post))
}

/**
 * Deletes one work of a Bot for good: its tasks, the agents' conversations for
 * it and its outputs/<work>/ folder. Refused (409) while an agent works on it.
 */
export async function deleteBotWork(id: string, work: string): Promise<BotTeamView> {
  return normalizeTeam(await json<BotTeamView>(await teamFetch(botPath(id, `/works/${encodeURIComponent(work)}`), { method: 'DELETE' })))
}

/** Stops waiting for a deleted work's file removal (the work id is released). */
export async function dismissBotWorkCleanup(id: string, work: string): Promise<BotTeamView> {
  return normalizeTeam(await json<BotTeamView>(await teamFetch(botPath(id, `/works/${encodeURIComponent(work)}/cleanup`), { method: 'DELETE' })))
}

export async function getBotTeam(id: string): Promise<BotTeamView> {
  return normalizeTeam(await json<BotTeamView>(await teamFetch(botPath(id, '/team'))))
}

async function teamAction(id: string, action: 'pause' | 'continue' | 'cancel'): Promise<BotTeamView> {
  return normalizeTeam(await json<BotTeamView>(await teamFetch(botPath(id, `/team/${action}`), post)))
}

export const pauseBotTeam = (id: string) => teamAction(id, 'pause')
export const continueBotTeam = (id: string) => teamAction(id, 'continue')
export const cancelBotTeam = (id: string) => teamAction(id, 'cancel')

/** Sets the Lead's model ('' / '' = Default); applies from its next turn. */
export async function setBotLeadModel(id: string, provider: string, model: string): Promise<BotTeamView> {
  return normalizeTeam(await json<BotTeamView>(await teamFetch(botPath(id, '/team/lead/model'), jsonBody('PUT', { provider, model }))))
}

/** Sets an agent's model ('' / '' = Default); applies from its next turn. */
export async function setBotRoleModel(id: string, roleId: string, provider: string, model: string): Promise<BotTeamView> {
  return normalizeTeam(await json<BotTeamView>(await teamFetch(botPath(id, `/team/roles/${encodeURIComponent(roleId)}/model`), jsonBody('PUT', { provider, model }))))
}

export async function decideBotProposal(id: string, pid: string, decision: 'approve' | 'reject'): Promise<BotTeamView> {
  const path = botPath(id, `/team/proposals/${encodeURIComponent(pid)}/${decision}`)
  return normalizeTeam(await json<BotTeamView>(await teamFetch(path, post)))
}

export async function listBotRoutines(id: string): Promise<BotRoutine[]> {
  const list = await json<BotRoutine[] | null>(await teamFetch(botPath(id, '/routines')))
  return Array.isArray(list) ? list.map(normalizeRoutine) : []
}

async function routineAction(id: string, rid: string, action: 'test' | 'pause' | 'resume'): Promise<BotRoutine> {
  const path = botPath(id, `/routines/${encodeURIComponent(rid)}/${action}`)
  return normalizeRoutine(await json<BotRoutine>(await teamFetch(path, post)))
}

export const testBotRoutine = (id: string, rid: string) => routineAction(id, rid, 'test')
export const pauseBotRoutine = (id: string, rid: string) => routineAction(id, rid, 'pause')
export const resumeBotRoutine = (id: string, rid: string) => routineAction(id, rid, 'resume')

/** Deletes a routine for good: it no longer runs. */
export async function deleteBotRoutine(id: string, rid: string): Promise<void> {
  const response = await teamFetch(botPath(id, `/routines/${encodeURIComponent(rid)}`), { method: 'DELETE' })
  if (!response.ok) throw await errorFrom(response)
}

/** Sets whether a routine's result is also sent to the owner's linked channels. */
export async function setBotRoutineNotify(id: string, rid: string, notify: boolean, channels: string[] = []): Promise<BotRoutine> {
  const path = botPath(id, `/routines/${encodeURIComponent(rid)}/notify`)
  return normalizeRoutine(await json<BotRoutine>(await teamFetch(path, jsonBody('PUT', { notify, channels }))))
}

/** Lists one directory of the Bot workspace ('' = root). */
export async function listBotFiles(id: string, path = ''): Promise<CodeFileListing> {
  const query = new URLSearchParams({ path }).toString()
  const data = await json<CodeFileListing>(await teamFetch(`${botPath(id, '/files')}?${query}`))
  return { path: data?.path ?? path, entries: Array.isArray(data?.entries) ? data.entries as CodeFileEntry[] : [] }
}

/** Reads a Bot workspace file as text. */
export async function readBotFile(id: string, path: string): Promise<string> {
  return (await readBotFileContent(id, path)).content
}

/** Reads a Bot workspace file as text; `truncated` when only its start was sent. */
export async function readBotFileContent(id: string, path: string): Promise<{ content: string; truncated: boolean }> {
  const query = new URLSearchParams({ path }).toString()
  const response = await teamFetch(`${botPath(id, '/files/content')}?${query}`)
  if (!response.ok) throw await errorFrom(response)
  return { content: await response.text(), truncated: response.headers.get('X-Astonish-Truncated') === '1' }
}

/** Downloads a Bot workspace file (any type) and saves it in the browser. */
export async function downloadBotFile(id: string, path: string): Promise<void> {
  const query = new URLSearchParams({ path }).toString()
  const response = await teamFetch(`${botPath(id, '/files/download')}?${query}`)
  if (!response.ok) throw await errorFrom(response)
  await saveWorkspaceBlob(await response.blob(), path)
}

export type BotDotState = 'working' | 'waiting' | 'interrupted' | 'idle' | 'paused' | 'starting'

/** The roster status dot of a Bot. */
export function botDotState(bot: Pick<BotView, 'status' | 'session' | 'team'>): BotDotState {
  if (bot.status === 'paused') return 'paused'
  if (bot.session?.status === 'starting') return 'starting'
  const t = bot.team
  if (t?.status === 'interrupted' || t?.status === 'failed') return 'interrupted'
  if (t && (t.waiting > 0 || t.status === 'waiting_user')) return 'waiting'
  if (t && (t.working > 0 || t.status === 'running')) return 'working'
  return 'idle'
}

/** "1 working · 2 open · 1 waiting for you" (empty when there is nothing to say). */
export function botTeamLine(team?: BotTeamSummary): string {
  if (!team) return ''
  const parts: string[] = []
  if (team.working > 0) parts.push(`${team.working} working`)
  if (team.open > 0) parts.push(`${team.open} open`)
  if (team.waiting > 0) parts.push(`${team.waiting} waiting for you`)
  if (team.status === 'interrupted') parts.push('interrupted')
  return parts.join(' · ')
}

/** One file saved in the Bot's computer (uploads folder). */
export interface BotUploadResult {
  name: string
  /** Absolute path inside the Bot's container. */
  path: string
  /** Path relative to the workspace (as the Files tab shows it). */
  relPath: string
  size: number
  extractedTo?: string
  extractedRelPath?: string
  extractedFiles?: number
  extractError?: string
  /** Bot skills installed from the zip (skills/<name>): only new names. */
  skills?: string[]
  /** Skills in the zip the Bot already has: not installed (an upload never replaces a Bot skill). */
  pendingSkills?: Array<{ name: string; path: string; relPath: string }>
}

/** Largest file the Bot upload accepts (matches the server cap). */
export const BOT_UPLOAD_MAX_BYTES = 100 * 1024 * 1024

/**
 * Uploads one file into the Bot's computer (`uploads/` in its workspace).
 * A .zip is also extracted into a folder next to it unless extract is false.
 */
/** The Bot computer's browser status (owner-checked; never starts it). */
export async function fetchBotBrowserStatus(id: string): Promise<CodeBrowserStatus> {
  return json<CodeBrowserStatus>(await teamFetch(botPath(id, '/browser')))
}

/** Starts (or reuses) the Bot computer's browser for the Computer view (Code Cloud's implementation). */
export async function startBotBrowser(id: string): Promise<CodeBrowserStatus> {
  return json<CodeBrowserStatus>(await teamFetch(botPath(id, '/browser'), post))
}

/** A live browser handoff (browser_request_human) of one of the Bot's agents. */
export interface BotHandoff {
  /** This registration: a replacement handoff in the same session has a new id. */
  id: string
  /** The session of the agent that opened it. */
  sessionId: string
  reason: string
  created: string
}

/** The Bot's live browser handoffs, newest first. */
export async function listBotHandoffs(id: string): Promise<BotHandoff[]> {
  return (await listBotHandoffsState(id)).handoffs
}

export interface BotHandoffsState {
  handoffs: BotHandoff[]
  /**
   * The server keeps handoffs per API process and several replicas serve
   * requests: a human step may not show here (or Done may not find it).
   */
  processLocal: boolean
}

export async function listBotHandoffsState(id: string, opts: { signal?: AbortSignal } = {}): Promise<BotHandoffsState> {
  const data = await json<{ handoffs?: BotHandoff[]; processLocal?: boolean }>(await teamFetch(botPath(id, '/handoffs'), { signal: opts.signal }))
  return { handoffs: Array.isArray(data?.handoffs) ? data.handoffs : [], processLocal: data?.processLocal === true }
}

/**
 * Ends exactly one handoff: the registration the card showed. Rejects when
 * the server does not acknowledge it, e.g. it was replaced (the list then
 * shows the current one).
 */
export async function finishBotHandoff(id: string, handoff: Pick<BotHandoff, 'id' | 'sessionId'>, opts: { signal?: AbortSignal } = {}): Promise<void> {
  const response = await teamFetch(`${botPath(id, '/handoffs/done')}?${new URLSearchParams({ session_id: handoff.sessionId, handoff_id: handoff.id }).toString()}`, { ...post, signal: opts.signal })
  if (!response.ok) throw await errorFrom(response)
}

export async function uploadBotFile(id: string, file: File, opts: { extract?: boolean; signal?: AbortSignal } = {}): Promise<BotUploadResult> {
  const query = new URLSearchParams({ name: file.name || 'pasted-file' })
  if (opts.extract === false) query.set('extract', '0')
  const response = await teamFetch(`${botPath(id, '/files/upload')}?${query.toString()}`, {
    method: 'POST',
    headers: { 'Content-Type': file.type || 'application/octet-stream' },
    body: file,
    signal: opts.signal,
  })
  return json<BotUploadResult>(response)
}

/**
 * The message sent to the Lead for attached files: the user's text plus
 * the paths of the files in the Bot's computer.
 */
export function botAttachmentMessage(text: string, uploads: BotUploadResult[]): string {
  const body = text.trim()
  if (uploads.length === 0) return body
  const lines = uploads.map(u => {
    let line = `- ${u.path}`
    if (u.extractedTo) line += ` (zip extracted to ${u.extractedTo}, ${u.extractedFiles ?? 0} files)`
    if (u.skills?.length) line += `; saved as the Bot's own skill${u.skills.length > 1 ? 's' : ''} (used instead of any platform skill with the same name): ${u.skills.join(', ')}`
    else if (u.extractError) line += ` (zip kept packed: ${u.extractError})`
    for (const p of u.pendingSkills ?? []) {
      line += `; contains a new version of your existing skill ${p.name} at ${p.path} — not installed (your skills/${p.name} is unchanged); replace it only if I ask you to`
    }
    return line
  })
  const head = uploads.length === 1 ? 'I attached a file. It is saved in your computer at:' : `I attached ${uploads.length} files. They are saved in your computer at:`
  return `${body || 'Please take a look at the attached files.'}\n\n${head}\n${lines.join('\n')}`
}
