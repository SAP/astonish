import { teamFetch } from './teamContext'
import { BotAPIError, botURL, type Bot } from './bots'

export interface KnowledgeIdentity { path: string; digest: string; extraction_id: string; revision: number }
export type KnowledgeAction = 'pin' | 'unpin' | 'mark_obsolete' | 'review_conflict'
export interface KnowledgeOwnerReview { actor_id: string; reason: string; action: KnowledgeAction; policy_revision: number }
export interface KnowledgeEntry { identity: KnowledgeIdentity; protection?: string[]; successful_uses: number; last_used_sequence: number; owner_review?: KnowledgeOwnerReview; reviewed_policy?: { review: KnowledgeOwnerReview; obsolete_derived_note?: boolean; conflict_reviewed?: boolean } }
export interface KnowledgeRetirement { identity: KnowledgeIdentity; reason: string; journal_id: string; source_sequence: number; policy_revision: number }
export interface KnowledgeCursor { limit: number; after_sequence: number; after_id: string }
export const KnowledgeAvailabilityStatus = { Available: 'available', Empty: 'empty', Degraded: 'degraded', Unsupported: 'unsupported' } as const
export interface KnowledgeAvailability { status: typeof KnowledgeAvailabilityStatus[keyof typeof KnowledgeAvailabilityStatus]; evaluated_at: string; category?: 'unsupported' | 'storage_unavailable' | 'inconsistent' | 'capacity' }
export interface KnowledgeRetentionPage {
  availability?: KnowledgeAvailability
  metadata: { version: number; revision: number; policy: { version: number; name: string; max_entries: number; max_bytes: number }; entries: KnowledgeEntry[] | null }
  retired: KnowledgeRetirement[]; needs_review: boolean; next?: KnowledgeCursor
}
export interface KnowledgeUpdate { identity: KnowledgeIdentity; expected_policy_revision: number; action: KnowledgeAction; reason: string; confirmed: boolean }
export interface KnowledgeRestore { journal_id: string; identity: KnowledgeIdentity; expected_head: KnowledgeIdentity | null; expected_policy_revision: number; reason: string; confirmed: boolean }
export const listBotKnowledgeRetention = (bot: Pick<Bot, 'id' | 'scope'>, cursor?: KnowledgeCursor, signal?: AbortSignal) => request<KnowledgeRetentionPage>(bot, '/knowledge-retention', 'GET', undefined, signal, cursor ? { limit: String(cursor.limit), after_sequence: String(cursor.after_sequence), after_id: cursor.after_id } : { limit: '25' })
export const updateBotKnowledgeRetention = (bot: Bot, update: KnowledgeUpdate, signal?: AbortSignal) => request<void>(bot, '/knowledge-retention', 'PUT', update, signal)
export const restoreBotKnowledgeRetirement = (bot: Bot, restore: KnowledgeRestore, signal?: AbortSignal) => request<{ extraction_id: string; state: string; needs_review: boolean }>(bot, '/knowledge-retention/restore', 'POST', restore, signal)

export interface BotDocument { name: string; content: string; source_version?: string; read_only?: boolean; write_unsupported_reason?: string; record_mappings?: MemoryReviewSource[] }
export interface BotDocuments { bot_id: string; version: number; revision: number; documents: BotDocument[]; bootstrap_prompt?: string }
export interface MemoryRecord { id?: string; snippet: string; path: string; session_id?: string; category?: string; created_by?: string; created_at?: string; attribution?: Record<string, unknown> }
export interface MemoryReviewSource { id: string; session_id: string; expected_fingerprint: string }
export interface BotMemoryHealth {
  bot_id: string; scope: string; review_only: boolean; apply_supported: boolean
  snapshot: { records: MemoryRecord[]; fingerprints: Record<string, string>; fingerprint: string; truncated: boolean; evaluated_at: string }
  health: { evaluated_at: string; recommendation_count: number; recommendations: { id: string; title: string; description: string; severity: string; memory_ids: string[]; card?: unknown }[] }
}
/** Plain compare-and-swap save of a Bot-owned file; empty expected_source_version creates a missing file. */
export interface DocumentEdit { expected_source_version: string; content: string }
export interface DocumentSaveResult { bot_id: string; document: string; source_version: string }
export interface CorrectionRequest { id: string; expected_revision: number; superseded_source: string; replacement: string; goal_ids: string[]; evidence: { summary: string; source: string; observed_at: string } }
export interface MemoryReview { id: string; expected_revision: number; kind: 'document' | 'consolidate'; document?: string; reason: string; confirmed: boolean; edits: { session_id: string; sources: MemoryReviewSource[]; content: string; category: string }[] }
export interface MemoryReviewReceipt { id: string; bot_id: string; revision: number; actor_id: string; request_fingerprint: string; replacement_ids: string[]; sources: MemoryRecord[]; reason: string }
async function request<T>(bot: Pick<Bot, 'id' | 'scope'>, path: string, method = 'GET', body?: unknown, signal?: AbortSignal, query: Record<string, string> = {}): Promise<T> {
  const response = await teamFetch(botURL(`/${encodeURIComponent(bot.id)}${path}`, bot.scope, query), { method, signal, ...(body === undefined ? {} : { headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) }) })
  const text = await response.text()
  if (!response.ok) throw new BotAPIError(response.status, text.trim() || `Bot memory request failed (${response.status})`)
  return text ? JSON.parse(text) as T : undefined as T
}
export const getBotDocuments = (bot: Pick<Bot, 'id' | 'scope'>, signal?: AbortSignal) => request<BotDocuments>(bot, '/documents', 'GET', undefined, signal)
export const saveBotDocument = (bot: Bot, name: string, edit: DocumentEdit) => request<DocumentSaveResult>(bot, `/documents/${name.split('/').map(encodeURIComponent).join('/')}`, 'PUT', edit)
export const getBotMemoryHealth = (bot: Pick<Bot, 'id' | 'scope'>, signal?: AbortSignal) => request<BotMemoryHealth>(bot, '/memory-health', 'GET', undefined, signal)
export const submitBotCorrection = (bot: Bot, correction: CorrectionRequest) => request<{ id: string; intent: string }>(bot, '/corrections', 'POST', correction)
export const reconcileBotCorrection = (bot: Bot, id: string) => request<{ id: string; memory_applied: boolean }>(bot, `/corrections/${encodeURIComponent(id)}/reconcile`, 'POST')
export const applyBotMemoryReview = (bot: Bot, review: MemoryReview) => request<MemoryReviewReceipt>(bot, review.kind === 'consolidate' ? '/memory-health/consolidate' : `/documents/${(review.document || '').split('/').map(encodeURIComponent).join('/')}/ingest`, 'POST', review)
