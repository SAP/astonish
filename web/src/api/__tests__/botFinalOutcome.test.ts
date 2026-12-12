import { describe, it, expect } from 'vitest'
import { isBotFinalOutcome } from '../botFinalOutcome'
const bot = '11111111-1111-4111-8111-111111111111', home = '22222222-2222-4222-8222-222222222222', run = '33333333-3333-4333-8333-333333333333'
export function finalOutcomeFixture() {
  return { schema_version: 1, publication_id: bot, event_id: '970927e6-8743-508b-a2a1-6b5c6ac2bc22', bot_id: bot, home_id: home, home_session_id: home, run_id: run, final_text: 'Useful answer', run_state: { schema_version: 1, bot_id: bot, run_id: run, session_id: home, home_session_id: home, presentation: 'home_interactive', status: 'succeeded', state_sequence: 2, committed_at: '2026-12-01T00:00:00Z' } }
}
describe('BotFinalOutcome strict public DTO', () => {
  it('accepts a bound terminal result and optional canonical file publication', () => {
    const o = finalOutcomeFixture()
    expect(isBotFinalOutcome(o)).toBe(true)
    const file = { schema_version: 1, bot_id: bot, run_id: run, home_id: home, home_session_id: home, event_id: o.event_id, report_sequence: 1, summary: o.final_text, artifacts: [{ id: bot, home_id: home, relative_path: 'report.md', sha256: 'a'.repeat(64), size_bytes: 10, media_type: 'text/markdown', title: 'Report', preview: 'text' }] }
    expect(isBotFinalOutcome({ ...o, file_publication: file })).toBe(true)
    expect(isBotFinalOutcome({ ...o, file_publication: { ...file, event_id: 'wrong' } })).toBe(false)
    expect(isBotFinalOutcome({ ...o, file_publication: { ...file, report_sequence: 2 } })).toBe(false)
    expect(isBotFinalOutcome({ ...o, file_publication: { ...file, artifacts: [{ ...file.artifacts[0], relative_path: 'a/../report.md' }] } })).toBe(false)
  })
  it('rejects wrong identity, nonterminal status, invalid versions, oversize and private fields', () => {
    const o = finalOutcomeFixture()
    for (const mutation of [{ schema_version: 2 }, { publication_id: '' }, { bot_id: home }, { final_text: ' ' }, { final_text: 'x'.repeat(262145) }, { event_id: 'x'.repeat(257) }, { private_trace: {} }, { run_state: { ...o.run_state, status: 'running' } }, { run_state: { ...o.run_state, state_sequence: 0 } }, { run_state: { ...o.run_state, committed_at: '' } }, { run_state: { ...o.run_state, private_worker: {} } }, { run_state: { ...o.run_state, progress: { schema_version: 9 } } }]) expect(isBotFinalOutcome({ ...o, ...mutation })).toBe(false)
    for (const v of [null, [], true, {}, { ...o, run_state: null }, { ...o, run_state: { ...o.run_state, work: { items: [null] } } }]) expect(isBotFinalOutcome(v)).toBe(false)
  })
})
