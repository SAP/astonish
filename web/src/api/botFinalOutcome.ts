import { type BotFilePublication } from './botFiles'
import { RunStatus, type BotRunState } from './botRunState'
import { ProgressPhase, ProgressReason } from './botProgress'
import type { BotWorkProjection } from './bots'

export const BotFinalOutcomeEvent = 'bot_final_outcome_v1' as const
export interface BotFinalOutcome {
  schema_version: 1; publication_id: string; event_id: string; bot_id: string; home_id: string
  home_session_id: string; run_id: string; run_state: BotRunState; final_text: string; file_publication?: BotFilePublication
}
const record = (v: unknown): v is Record<string, any> => !!v && typeof v === 'object' && !Array.isArray(v)
const keys = (v: unknown, allowed: string) => record(v) && Object.keys(v).every(k => allowed.split(' ').includes(k))
const uuid = (v: unknown): v is string => typeof v === 'string' && /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(v) && v !== '00000000-0000-0000-0000-000000000000'
const bytes = (v: string) => new TextEncoder().encode(v).length
const text = (v: unknown): v is string => typeof v === 'string' && !!v.trim()
const integer = (v: unknown, min = 1) => Number.isSafeInteger(v) && Number(v) >= min
const time = (v: unknown) => typeof v === 'string' && Number.isFinite(Date.parse(v)) && !v.startsWith('0001-01-01')
const digest = (v: unknown) => typeof v === 'string' && /^[a-f0-9]{64}$/.test(v)
const refs = (v: unknown) => v == null || Array.isArray(v) && v.every(text) && new Set(v).size === v.length

function validFile(f: BotFilePublication): boolean {
  return f.schema_version === 1 && integer(f.report_sequence) && Array.isArray(f.artifacts) && f.artifacts.length > 0 && new Set(f.artifacts.map(a => a.id)).size === f.artifacts.length && f.artifacts.every(a => record(a) && uuid(a.id) && a.home_id === f.home_id && typeof a.relative_path === 'string' && !!a.relative_path && !a.relative_path.startsWith('/') && !/[\\\\\x00\r\n]/.test(a.relative_path) && !a.relative_path.split('/').some(p => !p || p === '.' || p === '..') && integer(a.size_bytes, 0) && typeof a.sha256 === 'string' && /^[a-f0-9]{64}$/i.test(a.sha256) && ['text', 'download'].includes(a.preview))
}

function validWork(w: BotWorkProjection, o: BotFinalOutcome): boolean {
  if (!keys(w, 'schema_version protocol bot_id run_id work_revision phase disposition candidate_digest items remaining checks') || w.schema_version !== 1 || w.protocol !== 'agent_led_v1' || w.bot_id !== o.bot_id || w.run_id !== o.run_id || !integer(w.work_revision) || !['working', 'finished', 'blocked', 'interrupted'].includes(w.phase) || !['', 'answered', 'complete', 'partial', 'blocked'].includes(w.disposition || '') || w.candidate_digest && !digest(w.candidate_digest)) return false
  if (w.phase === 'finished' && (!w.candidate_digest || !w.disposition || w.disposition === 'blocked')) return false
  const items = w.items || [], remaining = w.remaining || [], checks = w.checks || []
  if (![items, remaining, checks].every(Array.isArray) || items.length > 25 || remaining.length > 25 || checks.length > 100 || bytes(JSON.stringify({ schema_version: w.schema_version, items: w.items, remaining: w.remaining, checks: w.checks, disposition: w.disposition })) > 65536) return false
  if (items.some(i => !keys(i, 'id summary status reason evidence_refs') || !uuid(i.id) || !text(i.summary) || !refs(i.evidence_refs) || !['pending', 'in_progress', 'completed', 'cancelled', 'blocked'].includes(i.status) || i.status === 'blocked' && !text(i.reason) || w.disposition === 'complete' && !['completed', 'cancelled'].includes(i.status)) || new Set(items.map(i => i.id)).size !== items.length) return false
  if (remaining.some(r => !keys(r, 'id source_run_id work_item_id summary reason continuation continuation_id') || !uuid(r.id) || r.source_run_id !== o.run_id || !text(r.summary) || !text(r.reason) || r.work_item_id != null && !items.some(i => i.id === r.work_item_id) || (r.continuation === 'owner_request' ? r.continuation_id != null : !['existing_schedule', 'existing_approval'].includes(r.continuation) || !uuid(r.continuation_id))) || new Set(remaining.map(r => r.id)).size !== remaining.length || w.disposition === 'complete' && remaining.length > 0) return false
  return !checks.some(c => !keys(c, 'id call_id kind status judgment summary draft_digest evidence_refs observed_at') || !uuid(c.id) || !text(c.call_id) || !text(c.summary) || !time(c.observed_at) || !digest(c.draft_digest) || !refs(c.evidence_refs) || !['model_feedback', 'mechanical_observation'].includes(c.kind) || !['supported', 'needs_work', 'unverified'].includes(c.judgment) || !['returned', 'failed', 'interrupted'].includes(c.status) || c.status !== 'returned' && c.judgment !== 'unverified' || c.kind === 'mechanical_observation' && c.status === 'returned' && !c.evidence_refs?.length) && new Set(checks.map(c => c.id)).size === checks.length
}

// Synchronous UUID-v5, matching store.BotPublicationEventID (SHA1 namespace/run).
function publicationEventID(run: string, sequence: number): string {
  const input = [...run.replace(/-/g, '').match(/../g)!.map(b => parseInt(b, 16)), ...new TextEncoder().encode(`home-report:${run}:${sequence}`)]
  const bitLength = input.length * 8
  input.push(128)
  while (input.length % 64 !== 56) input.push(0)
  input.push(0, 0, 0, 0, ...[24, 16, 8, 0].map(s => bitLength >>> s & 255))
  const h = [0x67452301, 0xefcdab89, 0x98badcfe, 0x10325476, 0xc3d2e1f0]
  const rol = (n: number, b: number) => n << b | n >>> (32 - b)
  for (let offset = 0; offset < input.length; offset += 64) {
    const w = Array<number>(80)
    for (let i = 0; i < 16; i++) w[i] = input[offset+i*4]<<24 | input[offset+i*4+1]<<16 | input[offset+i*4+2]<<8 | input[offset+i*4+3]
    for (let i = 16; i < 80; i++) w[i] = rol(w[i-3]^w[i-8]^w[i-14]^w[i-16], 1)
    let [a,b,c,d,e] = h
    for (let i = 0; i < 80; i++) {
      const f = i < 20 ? (b & c) | (~b & d) : i < 40 ? b^c^d : i < 60 ? (b&c)|(b&d)|(c&d) : b^c^d
      const k = i < 20 ? 0x5a827999 : i < 40 ? 0x6ed9eba1 : i < 60 ? 0x8f1bbcdc : 0xca62c1d6
      const temp = (rol(a,5)+f+e+k+w[i])|0
      e=d; d=c; c=rol(b,30); b=a; a=temp
    }
    ;[a,b,c,d,e].forEach((n,i) => h[i]=(h[i]+n)|0)
  }
  const out = h.flatMap(n => [24,16,8,0].map(s => n>>>s & 255)).slice(0,16)
  out[6]=(out[6]&15)|80; out[8]=(out[8]&63)|128
  const hex=out.map(b=>b.toString(16).padStart(2,'0')).join('')
  return `${hex.slice(0,8)}-${hex.slice(8,12)}-${hex.slice(12,16)}-${hex.slice(16,20)}-${hex.slice(20)}`
}

// Shape validation only: commit proof and scoped provenance belong to transport.
export function isBotFinalOutcome(value: unknown): value is BotFinalOutcome {
  try { return validateBotFinalOutcome(value) } catch { return false }
}
function validateBotFinalOutcome(value: unknown): value is BotFinalOutcome {
  if (!keys(value, 'schema_version publication_id event_id bot_id home_id home_session_id run_id run_state final_text file_publication')) return false
  const o = value as BotFinalOutcome, s = o.run_state
  if (o.schema_version !== 1 || ![o.publication_id,o.bot_id,o.home_id,o.home_session_id,o.run_id].every(uuid) || !text(o.event_id) || bytes(o.event_id) > 256 || !text(o.final_text) || bytes(o.final_text) > 262144 || /[\uD800-\uDBFF](?![\uDC00-\uDFFF])|(?<![\uD800-\uDBFF])[\uDC00-\uDFFF]/u.test(o.final_text)) return false
  if (!keys(s, 'schema_version bot_id run_id session_id home_session_id presentation status state_sequence committed_at reason user_event_id terminal_reason progress work') || s.schema_version !== 1 || s.bot_id !== o.bot_id || s.run_id !== o.run_id || s.home_session_id !== o.home_session_id || !uuid(s.session_id) || !integer(s.state_sequence) || !time(s.committed_at) || !['', 'home_interactive'].includes(s.presentation) || ![RunStatus.Succeeded,RunStatus.Partial,RunStatus.Failed,RunStatus.Skipped,RunStatus.Cancelled].includes(s.status as any)) return false
  if ([s.reason, s.user_event_id, s.terminal_reason].some(v => v != null && typeof v !== 'string')) return false
  const p = s.progress
  if (p != null && ([p.reason, p.summary].some(v => v != null && typeof v !== 'string') || [p.active_since, p.next_eligible_at].some(v => v != null && (typeof v !== 'string' || !Number.isFinite(Date.parse(v)))))) return false
  if (p != null && (!keys(p, 'schema_version bot_id run_id session_id revision phase reason summary evaluated_at active_duration_nanos active_since next_eligible_at coalesced_occurrences') || p.schema_version !== 1 || p.bot_id !== s.bot_id || p.run_id !== s.run_id || p.session_id !== s.session_id || !integer(p.revision) || !Object.values(ProgressPhase).includes(p.phase) || p.reason && !Object.values(ProgressReason).includes(p.reason as any) || p.summary && (!text(p.summary) || bytes(p.summary) > 4096) || p.evaluated_at != null && !time(p.evaluated_at) || p.coalesced_occurrences != null && !integer(p.coalesced_occurrences,0) || !Number.isSafeInteger(p.active_duration_nanos))) return false
  if (s.work != null && !validWork(s.work, o)) return false
  const f = o.file_publication
  if (f != null && (!keys(f, 'schema_version bot_id run_id home_session_id home_id report_sequence event_id summary artifacts') || !validFile(f) || f.bot_id !== o.bot_id || f.run_id !== o.run_id || f.home_id !== o.home_id || f.home_session_id !== o.home_session_id || f.event_id !== o.event_id || f.event_id !== publicationEventID(o.run_id, f.report_sequence) || f.summary !== o.final_text || f.artifacts.some(a => !keys(a, 'id home_id relative_path sha256 size_bytes media_type title preview') || !uuid(a.id) || a.relative_path.split('/').some(p => !p || p === '.') || typeof a.media_type !== 'string' || typeof a.title !== 'string'))) return false
  try { return bytes(JSON.stringify(o)) <= 1048576 } catch { return false }
}
