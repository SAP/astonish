import type { CodeProcessTrack } from '@/api/code'
import type { AttachmentPayload } from '@/api/studioChat'
import type { CodeModeId } from './codeModes'

/**
 * Hand-off of the first turn from the Code home to the session view.
 *
 * The home creates the session, stores the prompt here and navigates to
 * `#/code/s/<id>`; the session view takes it exactly once and sends it.
 */
export interface PendingTurn {
  sessionId: string
  text: string
  mode: CodeModeId
  autoApprove: boolean
  /** Images pasted on the start page (the desktop app). */
  attachments?: AttachmentPayload[]
  /** Model chosen on the home for the new session (persisted as that mode's pin). */
  provider?: string
  model?: string
}

const pending = new Map<string, PendingTurn>()

export function setPendingTurn(turn: PendingTurn): void {
  pending.set(turn.sessionId, turn)
}

/** Returns the pending turn for the session (if any) and clears it. */
export function takePendingTurn(sessionId: string): PendingTurn | undefined {
  const turn = pending.get(sessionId)
  pending.delete(sessionId)
  return turn
}

/** Non-consuming check, e.g. to show "sending your first message…". */
export function hasPendingTurn(sessionId: string): boolean {
  return pending.has(sessionId)
}

/**
 * Composer prefill for a new session (e.g. the desktop's "Continue in Cloud"
 * handoff summary). The session view takes it exactly once and places it in
 * the composer; it is NEVER sent automatically — the user edits and sends it,
 * or clears it. The web app never sets a draft.
 */
const pendingDrafts = new Map<string, string>()

export function setPendingDraft(sessionId: string, text: string): void {
  pendingDrafts.set(sessionId, text)
}

/** Returns the pending draft for the session (if any) and clears it. */
export function takePendingDraft(sessionId: string): string | undefined {
  const text = pendingDrafts.get(sessionId)
  pendingDrafts.delete(sessionId)
  return text
}

export function hasPendingDraft(sessionId: string): boolean {
  return pendingDrafts.has(sessionId)
}

/**
 * Hand-off of a Factory run: the home creates the session, stores the
 * request here, and the session view starts the run once the session is
 * running.
 */
export interface PendingProcess {
  sessionId: string
  request: string
  track?: CodeProcessTrack
  /** Process pack chosen on the home ('' / absent = the project's default). */
  packId?: string
  /** Model chosen on the home for the Factory run. */
  provider?: string
  model?: string
}

const pendingProcesses = new Map<string, PendingProcess>()

export function setPendingProcess(p: PendingProcess): void {
  pendingProcesses.set(p.sessionId, p)
}

/** Returns the pending process run for the session (if any) and clears it. */
export function takePendingProcess(sessionId: string): PendingProcess | undefined {
  const p = pendingProcesses.get(sessionId)
  pendingProcesses.delete(sessionId)
  return p
}

export function hasPendingProcess(sessionId: string): boolean {
  return pendingProcesses.has(sessionId)
}
