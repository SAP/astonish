import { teamFetch, getActiveTeam } from './teamContext'
import { botURL, BotAPIError, type BotScope } from './bots'
import type { FileAccessAdapter } from '@/components/chat/chatTypes'

export const BotFileKind = { File: 'file', Directory: 'directory' } as const
export const BotFilePreview = { Text: 'text', Download: 'download' } as const
export interface BotFileEntry { path: string; kind: 'file' | 'directory'; size_bytes: number; modified_at?: string; freshness: string; preview: 'text' | 'download' }
export interface BotFilePage { entries: BotFileEntry[]; next?: string }
export const BotFileTargetKind = { Working: 'working', Report: 'report', Registry: 'registry' } as const
interface BotTargetBase { botId: string; scope: BotScope; path: string }
/** Omitted kind retains the pre-registry working/report contract. */
export type BotFileTarget = BotTargetBase & (
  | { kind: 'registry'; artifactId: string; runId?: never; reportSequence?: never }
  | { kind: 'report'; artifactId: string; runId: string; reportSequence: number }
  | { kind: 'working'; artifactId?: never; runId?: never; reportSequence?: never }
  | { kind?: undefined; artifactId?: string; runId?: string; reportSequence?: number }
)
export const BotArtifactEvent = { Ready: 'bot_artifact_ready_v1' } as const
export const BotArtifactReview = { Pending: 'pending', Assessed: 'assessed', Failed: 'failed', Unverified: 'unverified' } as const
export type BotArtifactReviewState = typeof BotArtifactReview[keyof typeof BotArtifactReview]
export interface BotArtifact { id: string; home_id: string; relative_path: string; sha256: string; size_bytes?: number; media_type: string; title: string; purpose?: string; memory_summary?: string }
export interface BotArtifactRecord extends BotArtifact { schema_version: 1; bot_id: string; run_id: string; home_session_id: string; producer: string; call_id: string; output_index: number; ready_at: string; sequence: number; supersedes_id?: string; review_state: BotArtifactReviewState; review_revision: number; review_summary?: string; reviewed_at?: string }
export interface BotArtifactPage { artifacts: BotArtifactRecord[]; next?: string }
export interface BotArtifactReady { schema_version: 1; bot_id: string; run_id: string; home_id: string; home_session_id: string; artifact_id: string; event_id: string; sequence: number; ready_at: string; artifact: BotArtifact; review_state: BotArtifactReviewState }
const record = (v: unknown): v is Record<string, unknown> => !!v && typeof v === 'object' && !Array.isArray(v)
const nonempty = (v: unknown): v is string => typeof v === 'string' && !!v.trim()
const positive = (v: unknown) => Number.isSafeInteger(v) && Number(v) > 0
const review = (v: unknown) => Object.values(BotArtifactReview).includes(v as BotArtifactReviewState)
export function isBotArtifact(value: unknown): value is BotArtifact {
  if (!record(value) || 'content_ref' in value) return false
  const p = value.relative_path
  return nonempty(value.id) && nonempty(value.home_id) && typeof p === 'string' && !!p && !hasInvalidPublicationPathCharacter(p) && !p.startsWith('/') && p.split('/').every(part => !!part && part !== '.' && part !== '..') && typeof value.sha256 === 'string' && /^[a-f0-9]{64}$/.test(value.sha256) && (value.size_bytes === undefined || Number.isSafeInteger(value.size_bytes) && Number(value.size_bytes) >= 0) && nonempty(value.media_type) && typeof value.title === 'string'
}
export function isBotArtifactReady(value: unknown): value is BotArtifactReady {
  if (!record(value) || !isBotArtifact(value.artifact)) return false
  return value.schema_version === 1 && nonempty(value.bot_id) && nonempty(value.run_id) && nonempty(value.home_session_id) && value.home_id === value.artifact.home_id && value.artifact_id === value.artifact.id && value.event_id === `bot-artifact-ready:${value.artifact.id}` && positive(value.sequence) && typeof value.ready_at === 'string' && Number.isFinite(Date.parse(value.ready_at)) && review(value.review_state)
}
export function isBotArtifactRecord(value: unknown): value is BotArtifactRecord {
  return isBotArtifact(value) && record(value) && value.schema_version === 1 && nonempty(value.bot_id) && nonempty(value.run_id) && nonempty(value.home_session_id) && nonempty(value.producer) && nonempty(value.call_id) && Number.isSafeInteger(value.output_index) && Number(value.output_index) >= 0 && positive(value.sequence) && positive(value.review_revision) && typeof value.ready_at === 'string' && Number.isFinite(Date.parse(value.ready_at)) && review(value.review_state)
}
export async function listBotArtifacts(botId: string, scope: BotScope, signal?: AbortSignal, cursor?: string): Promise<BotArtifactPage> {
  const url = new URL(botURL(`/${encodeURIComponent(botId)}/artifacts`, scope), window.location.origin)
  url.searchParams.set('limit', '100')
  if (cursor) url.searchParams.set('cursor', cursor)
  const raw: unknown = await json(url.pathname + url.search, signal)
  // An empty registry may arrive as null/missing artifacts; treat it as no files.
  const page: unknown = record(raw) && (raw.artifacts === null || raw.artifacts === undefined) ? { ...raw, artifacts: [] } : raw
  if (!record(page) || !Array.isArray(page.artifacts) || !page.artifacts.every(isBotArtifactRecord) || page.artifacts.some(a => a.bot_id !== botId) || (page.next !== undefined && typeof page.next !== 'string')) throw new Error('Invalid artifact registry page')
  return page as unknown as BotArtifactPage
}
export interface BotPublishedArtifact { id: string; home_id: string; relative_path: string; sha256: string; size_bytes: number; media_type: string; title: string; preview: 'text' | 'download' }
export interface BotFilePublication { schema_version: 1; bot_id: string; run_id: string; home_session_id: string; home_id: string; report_sequence: number; event_id: string; summary: string; artifacts: BotPublishedArtifact[] }
function hasInvalidPublicationPathCharacter(path: string): boolean {
  for (let i = 0; i < path.length; i++) {
    const code = path.charCodeAt(i)
    if (code === 0 || code === 10 || code === 13 || code === 92) return true
  }
  return false
}
export function isBotFilePublication(value: unknown): value is BotFilePublication {
  if (!value || typeof value !== 'object') return false
  const p = value as BotFilePublication
  return p.schema_version === 1 && !!p.bot_id && !!p.run_id && !!p.home_id && !!p.home_session_id && !!p.event_id && Number.isSafeInteger(p.report_sequence) && p.report_sequence > 0 && typeof p.summary === 'string' && Array.isArray(p.artifacts) && p.artifacts.length > 0 && new Set(p.artifacts.map(a => a?.id)).size === p.artifacts.length && p.artifacts.every(a => !!a && typeof a === 'object' && !!a.id && a.home_id === p.home_id && typeof a.relative_path === 'string' && !!a.relative_path && !hasInvalidPublicationPathCharacter(a.relative_path) && !a.relative_path.startsWith('/') && !a.relative_path.split('/').includes('..') && Number.isSafeInteger(a.size_bytes) && a.size_bytes >= 0 && /^[a-f0-9]{64}$/.test(a.sha256) && (a.preview === BotFilePreview.Text || a.preview === BotFilePreview.Download))
}
function fileURL(target: BotFileTarget, action = '') {
  const kind = target.kind ?? (target.artifactId ? BotFileTargetKind.Report : BotFileTargetKind.Working)
  const base = kind === BotFileTargetKind.Registry ? `/${encodeURIComponent(target.botId)}/artifacts/${encodeURIComponent(target.artifactId!)}` : kind === BotFileTargetKind.Report ? `/${encodeURIComponent(target.botId)}/runs/${encodeURIComponent(target.runId!)}/reports/${target.reportSequence}/artifacts/${encodeURIComponent(target.artifactId!)}` : `/${encodeURIComponent(target.botId)}/files`
  const url = new URL(botURL(base + action, target.scope), window.location.origin)
  if (!target.artifactId) url.searchParams.set('path', target.path)
  return url.pathname + url.search
}
async function json<T>(url: string, signal?: AbortSignal, method = 'GET'): Promise<T> {
  const res = await teamFetch(url, { signal, method })
  if (!res.ok) throw new BotAPIError(res.status, await res.text())
  return res.json()
}
export function listBotFiles(target: BotFileTarget, signal?: AbortSignal, cursor?: string, showHidden = false): Promise<BotFilePage> {
  const url = new URL(fileURL(target), window.location.origin)
  if (showHidden) url.searchParams.set('show_hidden', 'true')
  if (cursor) url.searchParams.set('cursor', cursor)
  return json(url.pathname + url.search, signal)
}
export const statBotFile = (target: BotFileTarget, signal?: AbortSignal) => json<BotFileEntry>(fileURL(target, '/stat'), signal)
export const previewBotFile = (target: BotFileTarget, signal?: AbortSignal) => json<{ entry: BotFileEntry; content: string; truncated: boolean }>(fileURL(target, '/preview'), signal)
// Only the short authorization ticket is fetched. The browser streams the actual
// attachment using its HttpOnly cookie; no binary response is buffered in JS.
export async function downloadBotFile(target: BotFileTarget, signal?: AbortSignal): Promise<void> {
  if (signal?.aborted) return
  const team = getActiveTeam()
  const ticket = await json<{ url: string }>(fileURL(target, '/download-ticket'), signal, 'POST')
  if (signal?.aborted || team !== getActiveTeam()) return
  const url = new URL(ticket.url, window.location.origin)
  const expected = new URL(fileURL(target, '/download'), window.location.origin)
  if (url.origin !== expected.origin || url.pathname !== expected.pathname || url.searchParams.get('scope') !== expected.searchParams.get('scope') || url.searchParams.get('path') !== expected.searchParams.get('path')) throw new Error('Invalid download destination')
  const link = document.createElement('a')
  link.href = url.href; link.download = target.path.split('/').pop() || 'file'; link.rel = 'noopener'
  document.body.appendChild(link); link.click(); link.remove()
}
export function botFileAccess(target: BotFileTarget, preview: BotFileEntry['preview'], freshness: string): FileAccessAdapter {
  return { identity: `${getActiveTeam()}/${target.scope}/${target.botId}/${target.runId || ''}/${target.reportSequence || ''}/${target.artifactId || target.path}`, freshness, preview: preview === BotFilePreview.Text, readPreview: signal => previewBotFile(target, signal), readBlob: signal => previewBotArtifactBlob(target, signal), download: signal => downloadBotFile(target, signal) }
}
export function invalidatesBotFiles(error: unknown) { return error instanceof BotAPIError && [401, 403, 404, 410].includes(error.status) }

export async function previewBotArtifactBlob(target: BotFileTarget, signal?: AbortSignal): Promise<Blob> {
  const team = getActiveTeam()
  const response = await teamFetch(fileURL(target, '/preview'), { signal, method: 'GET' })
  if (!response.ok) throw new BotAPIError(response.status, await response.text())
  const blob = await response.blob()
  if (signal?.aborted || team !== getActiveTeam()) throw new DOMException('Scope changed', 'AbortError')
  if (!['image/png', 'image/jpeg'].includes(blob.type) || blob.size > 16 * 1024 * 1024) throw new Error('Download required')
  return blob
}
