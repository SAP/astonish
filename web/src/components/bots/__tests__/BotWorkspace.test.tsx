import * as filesApi from '@/api/botFiles'
vi.mock('@/api/botFiles', async original => ({ ...await original<typeof filesApi>(), listBotFiles: vi.fn().mockResolvedValue({ entries: [] }), listBotArtifacts: vi.fn().mockResolvedValue({ artifacts: [] }) }))
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import BotWorkspace, { BotQualityDetails, BotWorkDetails, BotRunWorkDetails } from '../BotWorkspace'
import BotCreateDialog from '../BotCreateDialog'
import BotSidebar from '../BotSidebar'
import { BotGoals, BotSchedule } from '../BotPanels'
import { BotDecisionInbox } from '../BotControls'
import { botPath } from '../botRoute'
import { parseHash } from '@/hooks/useHashRouter'
import * as skillsApi from '@/api/botSkills'
vi.mock('@/api/botSkills', async original => ({ ...await original<typeof skillsApi>(), listBotSkills: vi.fn() }))
import * as reviewsApi from '@/api/botReviews'
const continuationStates = vi.hoisted(() => ({ value: [] as import('@/api/botRunState').BotRunState[] }))
vi.mock('@/api/botReviews', async original => ({ ...await original<typeof reviewsApi>(), listControlProposals: vi.fn(), sendBotMessage: vi.fn(), approveAndContinue: vi.fn(), continueInteractive: vi.fn() }))
import * as api from '@/api/bots'
import * as goalsApi from '@/api/botGoals'
vi.mock('@/api/botGoals', async original => ({ ...await original<typeof goalsApi>(), createGoal: vi.fn() }))
import * as memoryApi from '@/api/botMemory'
import * as policyApi from '@/api/botConfiguration'
vi.mock('@/api/botConfiguration', async original => ({ ...await original<typeof policyApi>(), configureBot: vi.fn(), getBotConfigurationVersion: vi.fn() }))
import { cancelBotRun } from '@/api/botRunControls'
vi.mock('@/api/botRunControls', async original => ({ ...await original<typeof import('@/api/botRunControls')>(), cancelBotRun: vi.fn() }))

it('opens only files for a read-only team viewer without eager details requests', async () => {
  vi.mocked(api.getBot).mockResolvedValue({ ...bot, scope: 'team', status: 'stopped' })
  render(<BotWorkspace route={{ botId: bot.id, scope: 'team', runId: 'saved' }} theme="light" userId="viewer" />)
  const title = await screen.findByRole('button', { name: 'Watcher details' })
  expect(title).toHaveAttribute('aria-expanded', 'false')
  // Identity details load lazily: nothing is fetched until the panel opens.
  expect(api.getBotVersion).not.toHaveBeenCalled()
  expect(api.listBotGoals).not.toHaveBeenCalled()
  fireEvent.click(title)
  expect(screen.getByRole('tab', { name: 'Identity' })).toHaveAttribute('aria-selected', 'true')
  expect(screen.queryByRole('button', { name: 'Edit' })).not.toBeInTheDocument()
  fireEvent.click(screen.getByRole('tab', { name: 'Library' }))
  await waitFor(() => expect(screen.getByRole('complementary', { name: 'Bot details' })).toHaveTextContent('No files yet'))
  expect(screen.queryByText('Database-backed Configuration')).not.toBeInTheDocument()
  expect(screen.getByRole('textbox', { name: 'Shared composer' })).toBeDisabled()
  expect(api.listBotRuns).not.toHaveBeenCalled()
})
it('shows agent work, partial obligations and feedback without certifying success', () => {
  const work: api.BotWorkProjection = { schema_version: 1, protocol: api.BotWorkProtocol.Agent, bot_id: 'b', run_id: 'r', work_revision: 2, phase: 'finished', disposition: 'partial', items: [], remaining: [{ id: 'o', source_run_id: 'r', summary: 'Compare missing source', reason: 'Source unavailable', continuation: 'owner_request' }], checks: [{ id: 'c', call_id: 'call', kind: 'model_feedback', status: 'returned', judgment: 'needs_work', summary: 'Narrow the conclusion', draft_digest: 'digest', observed_at: 'now' }] }
  const view = render(<BotWorkDetails work={work} />)
  expect(screen.getByText('Partial answer')).toBeTruthy()
  expect(screen.getByText(/Requires a new owner request; no automatic continuation/)).toBeTruthy()
  expect(screen.getByText('Feedback received: Narrow the conclusion')).toBeTruthy()
  view.rerender(<BotWorkDetails work={{ ...work, schema_version: 99 }} />)
  expect(screen.getByText('Work details unavailable')).toBeTruthy()
  expect(screen.queryByText(/Compare missing source/)).toBeNull()
  view.rerender(<BotWorkDetails work={{ ...work, disposition: 'answered', remaining: [], checks: [] }} unavailable />)
  expect(screen.getByText('Last known work · Answer provided')).toBeTruthy()
  expect(screen.queryByText('Remaining work')).toBeNull()
  view.rerender(<BotWorkDetails loading />)
  expect(screen.getByText('Loading work details…')).toBeTruthy()
  view.rerender(<BotWorkDetails />)
  expect(screen.getByText('No work result yet')).toBeTruthy()
})

it('only presents scoped work and committed learning, and keeps legacy assessment separate', () => {
  const work: api.BotWorkProjection = { schema_version: 1, protocol: api.BotWorkProtocol.Agent, bot_id: 'b', run_id: 'r', work_revision: 1, phase: 'blocked' }
  const run = { id: 'r', bot_id: 'b', work, report: { skill: { schema_version: 1, bot_id: 'b', run_id: 'r', skill_id: 'skill', kind: 'updated', used_revision: 1, committed_revision: 2 } } } as api.BotRun
  const view = render(<BotRunWorkDetails run={run} />)
  expect(screen.getByText('Blocked')).toBeInTheDocument()
  expect(screen.getByText('Learning: updated · used revision 1 · committed revision 2')).toBeInTheDocument()
  view.rerender(<BotRunWorkDetails run={{ ...run, work: { ...work, run_id: 'other' }, report: { ...run.report, skill: { ...run.report.skill!, run_id: 'other' } } }} />)
  expect(screen.getByText('Work details unavailable')).toBeInTheDocument()
  expect(screen.queryByText(/Learning:/)).not.toBeInTheDocument()
  view.rerender(<BotRunWorkDetails run={{ ...run, work: undefined, report: { ...run.report, quality: { schema_version: 1, work_revision: 1, requirements_digest: 'digest', repairs: 0, outcome: 'blocked' } } }} />)
  expect(screen.getByText(/Quality assessment:/)).toBeInTheDocument()
  expect(screen.queryByText('No work result yet')).not.toBeInTheDocument()
})

it.each(['checked', 'limitations', 'absent', 'unknown'] as const)('selects legacy %s assessment with and without a legacy work projection', mode => {
  const q: api.BotQualityReport = { schema_version: mode === 'unknown' ? 99 : 1, work_revision: 2, requirements_digest: 'digest', outcome: api.BotQualityOutcome.Accepted, repairs: 1, criteria: [{ criterion_id: 'receipt', verdict: api.BotCriterionVerdict.Satisfied, method: api.BotAssessmentMethod.Model, evidence_refs: ['candidate:digest'], explanation: 'Checked receipt' }], limitations: mode === 'limitations' ? ['Missing source'] : [] }
  const run = { id: 'r', bot_id: 'b', report: { employee_message: { origin: 'assessed' }, quality: mode === 'absent' ? undefined : q } } as unknown as api.BotRun
  const want = mode === 'checked' ? /Requirements checked/ : mode === 'limitations' ? /Requirements remain unmet or unverified/ : mode === 'absent' ? /Not assessed/ : /Assessment unavailable/
  const view = render(<BotRunWorkDetails run={run} />)
  expect(screen.getByText(want)).toBeInTheDocument()
  view.rerender(<BotRunWorkDetails run={{ ...run, work: { schema_version: 1, protocol: '', bot_id: 'b', run_id: 'r', work_revision: 2, phase: 'blocked' } }} />)
  expect(screen.getByText(want)).toBeInTheDocument()
  expect(screen.queryByText('No work result yet')).not.toBeInTheDocument()
})

it('recognizes only the typed unverified-result fallback as a legacy assessment', () => {
  const run = { id: 'r', bot_id: 'b', report: { employee_message: { origin: api.BotEmployeeMessageOrigin.Fallback, reason: api.BotEmployeeMessageReason.ResultNotVerified } } } as api.BotRun
  const view = render(<BotRunWorkDetails run={run} />)
  expect(screen.getByText(/Not assessed/)).toBeInTheDocument()
  view.rerender(<BotRunWorkDetails run={{ ...run, report: { ...run.report, employee_message: { origin: api.BotEmployeeMessageOrigin.Fallback, reason: 'transport_unavailable' } } }} />)
  expect(screen.getByText('No work result yet')).toBeInTheDocument()
})

it('does not let quality mask agent work or untrusted work projections', () => {
  const work: api.BotWorkProjection = { schema_version: 1, protocol: api.BotWorkProtocol.Agent, bot_id: 'b', run_id: 'r', work_revision: 1, phase: 'blocked' }
  const run = { id: 'r', bot_id: 'b', work, report: { quality: { schema_version: 1, outcome: 'accepted' } } } as api.BotRun
  const view = render(<BotRunWorkDetails run={run} />)
  expect(screen.getByText('Blocked')).toBeInTheDocument()
  for (const invalid of [{ ...work, protocol: 'future' }, { ...work, schema_version: 99 }, { ...work, run_id: 'other', protocol: '' }]) {
    view.rerender(<BotRunWorkDetails run={{ ...run, work: invalid }} />)
    expect(screen.getByText('Work details unavailable')).toBeInTheDocument()
    expect(screen.queryByText(/Quality assessment:/)).not.toBeInTheDocument()
  }
  view.rerender(<BotRunWorkDetails run={{ ...run, work: undefined, report: {} as api.BotReport }} />)
  expect(screen.getByText('No work result yet')).toBeInTheDocument()
})

const reconciledBot = vi.hoisted(() => ({ current: null as api.Bot | null }))
// Panel tests retain resource fixtures; the real shared snapshot hook has its own suite.
vi.mock('../useBotSnapshot', async original => {
  const { useWorkspaceResource } = await import('../workspaceResource')
  const { useState, useEffect } = await import('react')
  return { ...await original<typeof import('../useBotSnapshot')>(), useBotSnapshot: (id: string, scope: api.BotScope, viewer?: string) => {
    const [revision, setRevision] = useState(0)
    useEffect(() => { const refresh = () => setRevision(v => v+1); window.addEventListener('astonish:bots-updated', refresh); return () => window.removeEventListener('astonish:bots-updated', refresh) }, [])
    const root = useWorkspaceResource(async signal => {
      const bot = await api.getBot(id, scope, signal)
      const approvals = await api.listBotApprovals(id, scope, signal)
      return { bot, read_cursor: { bot_id: id, viewer_id: viewer || '', sequence: 0 }, latest_sequence: 0, unread_count: 0, pending_approvals: approvals.approvals, run_states: continuationStates.value }
    }, `${viewer}/${scope}/${id}`, revision)
    return { ...root, activity: [], markRead: async () => {}, syncOperations: async () => reconciledBot.current || root.data!.bot }
  } }
})

vi.mock('@/api/botMemory', () => ({ getBotDocuments: vi.fn(), getBotMemoryHealth: vi.fn(), saveBotDocument: vi.fn() }))

vi.mock('@/api/bots', async original => ({ ...await original<typeof api>(),
  setupBotHome: vi.fn(), getBot: vi.fn(), getBotVersion: vi.fn(), listBotRuns: vi.fn(), listBotGoals: vi.fn(),
  listBotMemories: vi.fn(), listBotActivity: vi.fn(), listBotApprovals: vi.fn(), getBotRun: vi.fn(),
  createBot: vi.fn(), listBots: vi.fn(), botLifecycle: vi.fn(), requestBotRun: vi.fn(), requestBotConversation: vi.fn(), requestBotTestRun: vi.fn(),
  saveBotGoal: vi.fn(), saveBotTrigger: vi.fn(), decideBotApproval: vi.fn(),
}))
vi.mock('../BotHomeModel', () => ({ default: ({ sessionId }: { sessionId: string }) => <p>Home model: {sessionId}</p> }))
// Real StudioChat reuse/transport is covered separately and by the built-SPA test.
const chatProps = vi.hoisted(() => ({ current: null as null | { readOnly: boolean; toolFree?: boolean; pendingApprovalIds?: string[]; questionApprovalIds?: string[]; questionApprovalAnchors?: { reviewId: string; questionId: string }[]; renderReview: (kind: 'proposal' | 'approval', id: string) => import('react').ReactNode; onSend: (text: string, attachments?: import('@/api/studioChat').AttachmentPayload[]) => Promise<void> } }))
vi.mock('../../StudioChat', () => ({ default: ({ botThread }: { botThread: NonNullable<typeof chatProps.current> }) => { chatProps.current = botThread; return <textarea aria-label="Shared composer" disabled={botThread.readOnly} /> } }))
const bot: api.Bot = { id: 'bot', owner_id: 'owner', scope: 'personal', name: 'Watcher', status: 'active', revision: 1, version: 1, home_session_id: 'home', home: { id: '24c09d23-63e1-42d8-8baa-5f540fabc645', bot_id: 'bot', scope: 'personal', backend: 'docker', storage_key: 'retained-volume', revision: 1 }, created_at: '', updated_at: '' }
const version: api.BotVersion = { bot_id: 'bot', version: 1, charter: 'Observe', persona: { language: '', timezone: 'UTC', soul: '', identity: '', user: '' }, autonomy: { level: 'supervised', can_contact_people: false, can_publish: false, max_spend_per_run_minor: 0, max_spend_per_month_minor: 0 }, budget: { max_runtime_seconds: 60 }, delivery: { notify: 'important', preferences: '', bindings: [] }, triggers: [] }
beforeEach(() => {
  vi.clearAllMocks()
  reconciledBot.current = null
  vi.mocked(skillsApi.listBotSkills).mockResolvedValue({ skills: [] })
  continuationStates.value = []
  vi.mocked(reviewsApi.listControlProposals).mockResolvedValue({ proposals: [] })
  vi.mocked(reviewsApi.sendBotMessage).mockResolvedValue({ run: { id: 'conversation' } as api.BotRun, home_session_id: 'home', user_event_id: 'u', history_cursor: 1 })
  vi.mocked(policyApi.getBotConfigurationVersion).mockResolvedValue({ ...version, autonomy: { ...version.autonomy, level: 'supervised', allowed_tools: [], denied_tools: [], allowed_paths: [], allowed_hosts: [] }, delivery: { ...version.delivery, notify: 'on_change' } })
  vi.mocked(memoryApi.getBotDocuments).mockResolvedValue({ bot_id: bot.id, revision: 1, version: 1, documents: [{ name: 'IDENTITY.md', content: 'Observe', source_version: 'sha-1' }] })
  vi.mocked(memoryApi.getBotMemoryHealth).mockResolvedValue({ bot_id: bot.id, scope: 'personal', review_only: true, apply_supported: false, snapshot: { records: [], fingerprints: {}, fingerprint: 'hash', truncated: false, evaluated_at: 'today' }, health: { recommendation_count: 0, recommendations: [], evaluated_at: 'today' } })
  vi.mocked(api.getBot).mockResolvedValue(bot)
  vi.mocked(api.getBotVersion).mockResolvedValue(version)
  vi.mocked(api.listBotRuns).mockResolvedValue({ runs: [] })
  vi.mocked(api.listBotGoals).mockResolvedValue({ goals: [] })
  vi.mocked(api.listBotMemories).mockResolvedValue({ memories: [] })
  vi.mocked(api.listBotActivity).mockResolvedValue({ activity: [] })
  vi.mocked(api.listBotApprovals).mockResolvedValue({ approvals: [] })
  vi.mocked(api.listBots).mockResolvedValue({ bots: [bot] })
  // Tests that page the registry install their own implementation; never leak it.
  vi.mocked(filesApi.listBotArtifacts).mockReset().mockResolvedValue({ artifacts: [] })
})
it.each(['personal', 'team'] as const)('keeps consumed %s questions in the display list, not the pending-action list', async scope => {
  vi.mocked(api.getBot).mockResolvedValue({ ...bot, scope })
  vi.mocked(api.listBotApprovals).mockResolvedValue({ approvals: [...Array.from({ length: 200 }, (_, i) => ({ id: `old-${i}`, run_id: 'r', version: 1, action_digest: 'digest', action: {}, status: 'denied' as const, expires_at: '2099-01-01' })), { id: 'answered', run_id: 'r', version: 1, action_digest: 'digest', action: {}, status: 'consumed', expires_at: '2099-01-01', interaction: { kind: 'chat_question', question_id: 'q', payload: { kind: 'text', prompt: 'Which markets?' } }, response: { question_id: 'q', answer: 'U.S. markets' } }] })
  for (const mode of ['initial', 'reload']) {
    const view = render(<BotWorkspace route={{ botId: bot.id, scope }} theme="dark" userId="owner" />)
    await waitFor(() => expect(chatProps.current?.questionApprovalIds, mode).toEqual(['answered']))
    expect(chatProps.current?.questionApprovalAnchors).toEqual([{ reviewId: 'answered', questionId: 'q' }])
    expect(chatProps.current?.pendingApprovalIds).toEqual([])
    const review = render(<>{chatProps.current!.renderReview('approval', 'answered')}</>)
    expect(await screen.findByRole('article', { name: 'Answered question' })).toHaveTextContent('Your answer: U.S. markets')
    expect(screen.getByRole('article', { name: 'Answered question' })).toHaveTextContent('Which markets?')
    review.unmount()
    view.unmount()
  }
})

it.each((['personal', 'team'] as const).map(scope => ({ scope, surface: 'transcript' })))('submits a continuation_required question once in $scope / $surface', async ({ scope, surface }) => {
  const question: api.BotApproval = { id: 'clarification', run_id: 'same-run', version: 1, action_digest: 'exact', action: {}, status: 'pending', expires_at: '2099-01-01', interaction: { kind: 'chat_question', question_id: 'timezone', payload: { kind: 'text', prompt: 'Which timezone?' } } }
  vi.mocked(api.getBot).mockResolvedValue({ ...bot, scope })
  vi.mocked(api.listBotApprovals).mockResolvedValue({ approvals: [question] })
  continuationStates.value = [{ schema_version: 1, bot_id: bot.id, run_id: 'same-run', home_session_id: 'home', session_id: 'trace', presentation: 'home_interactive', status: 'waiting_approval', reason: 'continuation_required', state_sequence: 3 }]
  vi.mocked(reviewsApi.approveAndContinue).mockResolvedValue({ approval: { ...question, status: 'consumed', response: { question_id: 'timezone', answer: 'America/New_York' } }, run_id: 'same-run', continuation: 'queued' })
  render(<BotWorkspace route={{ botId: bot.id, scope }} theme="dark" userId="owner" />)
  await waitFor(() => expect(chatProps.current?.pendingApprovalIds).toEqual(['clarification']))
  render(<>{chatProps.current!.renderReview('approval', 'clarification')}</>)
  fireEvent.change(screen.getByRole('textbox', { name: 'Which timezone?' }), { target: { value: 'America/New_York' } })
  fireEvent.click(screen.getByRole('button', { name: 'Submit answer' }))
  expect(await screen.findByRole('article', { name: 'Answered question' })).toHaveTextContent('Your answer: America/New_York')
  expect(reviewsApi.approveAndContinue).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ scope }), question, 'America/New_York')
  expect(reviewsApi.continueInteractive).not.toHaveBeenCalled()
  expect(screen.queryByRole('button', { name: 'Continue interactive' })).not.toBeInTheDocument()
})

it.each(['empty', 'waiting_approval', 'queued', 'running', 'failed', 'partial', 'succeeded'] as const)('keeps database runtime %s projection scoped and read-only on reload', async state => {
  // The persisted format version is deliberately absent from public DTOs.
  // Work schema_version stays 1 even when its storage envelope is format 3.
  vi.mocked(api.getBot).mockResolvedValue({ ...bot, status: api.BotStatus.Active })
  const run = { id: 'saved', bot_id: bot.id, session_id: 'trace', status: state === 'partial' ? 'succeeded' : state, trigger: 'manual', report: {}, usage: {} } as api.BotRun
  if (state === 'partial' || state === 'succeeded') run.work = { schema_version: 1, protocol: api.BotWorkProtocol.Agent, bot_id: bot.id, run_id: run.id, work_revision: 3, phase: 'finished', disposition: state === 'partial' ? 'partial' : 'answered', remaining: state === 'partial' ? [{ id: 'missing-source', source_run_id: run.id, summary: 'Missing market source', reason: 'Source unavailable', continuation: 'owner_request' }] : [] }
  vi.mocked(api.listBotRuns).mockResolvedValue({ runs: state === 'empty' ? [] : [run] })
  if (state === 'waiting_approval') vi.mocked(api.listBotApprovals).mockResolvedValue({ approvals: [{ id: 'saved-question', run_id: run.id, version: 1, status: 'pending', action_digest: 'digest', action: {}, expires_at: '2099-01-01', interaction: { kind: 'chat_question', question_id: 'q', payload: { kind: 'text', prompt: 'Which markets?' } } }] })
  for (const mode of ['initial', 'reload']) {
    const view = render(<BotWorkspace route={{ botId: bot.id, scope: bot.scope }} theme="dark" userId="owner" />)
    await screen.findByLabelText('Shared composer')
    expect(chatProps.current?.pendingApprovalIds).toEqual(state === 'waiting_approval' ? ['saved-question'] : [])
    expect(screen.queryByRole('button', { name: 'Details' })).not.toBeInTheDocument()
    expect(api.listBotRuns).not.toHaveBeenCalled()
    if (state === 'partial' || state === 'succeeded') {
      const details = render(<BotRunWorkDetails run={run} />)
      expect(screen.getByText(state === 'partial' ? 'Partial answer' : 'Answer provided')).toBeInTheDocument()
      details.unmount()
    }
    expect(reviewsApi.sendBotMessage, mode).not.toHaveBeenCalled()
    expect(reviewsApi.continueInteractive, mode).not.toHaveBeenCalled()
    expect(api.requestBotRun, mode).not.toHaveBeenCalled()
    expect(cancelBotRun, mode).not.toHaveBeenCalled()
    view.unmount()
  }
})

function expectHiddenOrAbsent(element: HTMLElement | null) {
  // Closed Removed detail projections may leave content unmounted or mounted but hidden.
  if (element === null) expect(element).toBeNull()
  else expect(element).not.toBeVisible()
}

describe('hidden-or-absent assertion', () => {
  it('accepts absent content', () => {
    render(<span>Other content</span>)
    expectHiddenOrAbsent(screen.queryByText('Answer provided'))
  })
  it('accepts mounted CSS-hidden content', () => {
    render(<span style={{ display: 'none' }}>Answer provided</span>)
    const answer = screen.getByText('Answer provided')
    expect(answer).toBeInTheDocument()
    expectHiddenOrAbsent(answer)
  })
  it('rejects populated visible content', () => {
    render(<span>Answer provided</span>)
    const answer = screen.getByText('Answer provided')
    expect(answer).toBeVisible()
    expect(() => expectHiddenOrAbsent(answer)).toThrow()
  })
})

describe('Bot quality assessment', () => {
  it('keeps legacy, unknown, blocked and unavailable assessment distinct from pass', () => {
    const q: api.BotQualityReport = { schema_version: 1, work_revision: 5, requirements_digest: 'sources', candidate_digest: 'output', outcome: api.BotQualityOutcome.Accepted, repairs: 1, criteria: [{ criterion_id: 'sources', verdict: api.BotCriterionVerdict.Satisfied, method: api.BotAssessmentMethod.Model, evidence_refs: ['observation:0'], explanation: 'Checked the original source' }] }
    const view = render(<BotQualityDetails />)
    expect(screen.getByText(/Not assessed/)).toBeInTheDocument()
    view.rerender(<BotQualityDetails quality={q} />)
    expect(screen.getByText(/Requirements checked/)).toBeInTheDocument()
    expect(screen.getByText('Model assessment')).toBeInTheDocument()
    expect(screen.getByText(/Evidence: observation:0/)).toBeInTheDocument()
    view.rerender(<BotQualityDetails quality={{ ...q, limitations: ['Missing current source'] }} />)
    expect(screen.getByText(/Requirements remain unmet or unverified/)).toBeInTheDocument()
    view.rerender(<BotQualityDetails quality={{ ...q, schema_version: 99 }} />)
    expect(screen.getByText(/Assessment unavailable/)).toBeInTheDocument()
    expect(screen.queryByText('Model assessment')).not.toBeInTheDocument()
    view.rerender(<BotQualityDetails quality={q} unavailable />)
    expect(screen.queryByText(/Requirements checked/)).not.toBeInTheDocument()
    expect(screen.queryByRole('button')).not.toBeInTheDocument()
  })
})

describe('Bot workspace', () => {
  it.each(['light', 'dark'])('unmounts content on permanent deletion without claiming cleanup completed (%s)', async theme => {
    render(<BotWorkspace route={{ botId: bot.id, scope: bot.scope }} theme={theme} userId="owner" />)
    await screen.findByLabelText('Shared composer')
    vi.mocked(api.getBot).mockResolvedValue({ ...bot, status: api.BotStatus.Deleted, permanent_delete: true })
    act(() => window.dispatchEvent(new Event('astonish:bots-updated')))
    expect(await screen.findByRole('status')).toHaveTextContent('backend cleanup is pending')
    expect(screen.queryByLabelText('Shared composer')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Details' })).not.toBeInTheDocument()
  })
  it.each((['personal', 'team'] as const).flatMap(scope =>
    (['active', 'paused', 'stopped', 'deleted'] as const).flatMap(status =>
      ['owner', 'other'].map(userId => ({ scope, status, userId })))))('keeps Files separate from control panels in $scope / $status / $userId Files', async ({ scope, status, userId }) => {
    vi.mocked(api.getBot).mockResolvedValue({ ...bot, scope, status })
    render(<BotWorkspace route={{ botId: bot.id, scope }} theme="dark" userId={userId} />)
    await screen.findByRole('button', { name: 'Watcher details' })
    // Flush snapshot and review-resource effects before interacting with the mounted title.
    await act(async () => {})
    expect(api.getBotVersion).not.toHaveBeenCalled()
    expect(api.listBotGoals).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Watcher details' }))
    fireEvent.click(screen.getByRole('tab', { name: 'Library' }))
    const panel = screen.getByRole('complementary', { name: 'Bot details' })
    expect(panel).not.toHaveTextContent(/Memory & charter|Review inbox|Activity/)
    await waitFor(() => expect(panel).toHaveTextContent(status === 'deleted' ? 'Files unavailable' : 'No files yet'))
    fireEvent.click(screen.getByRole('button', { name: 'Close details' }))
    expect(screen.getByLabelText('Shared composer')).toBeInTheDocument()
    expect(api.listBotRuns).not.toHaveBeenCalled()
    expect(api.requestBotRun).not.toHaveBeenCalled()
    expect(cancelBotRun).not.toHaveBeenCalled()
    expect(api.botLifecycle).not.toHaveBeenCalled()
    expect(reviewsApi.sendBotMessage).not.toHaveBeenCalled()
  })
  it('never fetches the removed Skills inspector in loading, failed or empty workspace states', async () => {
    vi.mocked(api.getBot).mockImplementationOnce(() => new Promise(() => {}))
    const view = render(<BotWorkspace route={{ botId: bot.id, scope: bot.scope }} theme="dark" userId="owner" />)
    expect(screen.getByText('Loading Bot…')).toBeInTheDocument()
    vi.mocked(api.getBot).mockRejectedValueOnce(new Error('Workspace unavailable'))
    fireEvent.click(screen.getByRole('button', { name: 'Retry workspace' }))
    await screen.findByRole('alert')
    vi.mocked(api.getBot).mockResolvedValue(bot)
    fireEvent.click(screen.getByRole('button', { name: 'Retry workspace' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Watcher details' }))
    fireEvent.click(screen.getByRole('tab', { name: 'Library' }))
    expect(await screen.findByText(/No files yet/)).toBeInTheDocument()
    expect(screen.queryByText('Skills & history')).not.toBeInTheDocument()
    // Schedule & triggers retains its independent limit=100 selection read.
    // The Identity tab reads skills without a page; any other read keeps limit=100.
    expect(vi.mocked(skillsApi.listBotSkills).mock.calls.every(([, , options]) => options === undefined || options?.limit === 100)).toBe(true)
    view.unmount()
  })
  it.each(['personal', 'team'] as const)('keeps paused %s owner conversation on home with stable retries', async scope => {
    vi.mocked(api.getBot).mockResolvedValue({ ...bot, scope, status: 'paused' })
    vi.mocked(reviewsApi.sendBotMessage).mockRejectedValueOnce(new Error('Unknown'))
    window.location.hash = botPath('bot', scope)
    render(<BotWorkspace route={{ botId: 'bot', scope }} theme="dark" userId="owner" />)
    expect(await screen.findByLabelText('Shared composer')).toBeEnabled()
    expect(chatProps.current?.toolFree).toBe(true)
    await act(async () => { await expect(chatProps.current!.onSend('Hello')).rejects.toThrow('Unknown') })
    await act(async () => { await chatProps.current!.onSend('Hello') })
    expect(vi.mocked(reviewsApi.sendBotMessage).mock.calls[0]).toEqual(vi.mocked(reviewsApi.sendBotMessage).mock.calls[1])
    expect(window.location.hash).toBe(`#${botPath('bot', scope)}`)
    fireEvent.click(await screen.findByRole('button', { name: 'Watcher details' }))
    expect(screen.queryByRole('button', { name: 'Run now' })).not.toBeInTheDocument()
    expect(api.requestBotRun).not.toHaveBeenCalled()
    expect(api.botLifecycle).not.toHaveBeenCalled()
  })
  it.each(['member', undefined])('does not grant paused team conversation to %s', async userId => {
    vi.mocked(api.getBot).mockResolvedValue({ ...bot, scope: 'team', status: 'paused' })
    render(<BotWorkspace route={{ botId: 'bot', scope: 'team' }} theme="dark" userId={userId} />)
    expect(await screen.findByLabelText('Shared composer')).toBeDisabled()
    await expect(chatProps.current!.onSend('Hello')).rejects.toThrow('read-only')
    expect(api.requestBotConversation).not.toHaveBeenCalled()
  })
  it.each((['personal', 'team'] as const).flatMap(scope =>
    ([api.BotStatus.Active, api.BotStatus.Paused, api.BotStatus.Stopped, api.BotStatus.Deleted] as const).flatMap(status =>
      ['owner', 'other', undefined].map(userId => ({ scope, status, userId })))))('derives attachment and conversation permissions independently for $scope / $status / $userId', async ({ scope, status, userId }) => {
    vi.mocked(api.getBot).mockResolvedValue({ ...bot, scope, status })
    render(<BotWorkspace route={{ botId: 'bot', scope }} theme="dark" userId={userId} />)
    const composer = await screen.findByLabelText('Shared composer')
    const unavailable = status === api.BotStatus.Stopped || status === api.BotStatus.Deleted || !userId ||
      ((status === api.BotStatus.Paused || scope === 'personal') && userId !== 'owner')
    expect(composer).toHaveProperty('disabled', unavailable)
    expect(chatProps.current?.toolFree).toBe(status === api.BotStatus.Paused)
    const attachments = [{ filename: 'notes.txt', mimeType: 'text/plain', data: 'bm90ZXM=' }]
    if (unavailable || status === api.BotStatus.Paused) {
      await expect(chatProps.current!.onSend('Discuss setup', attachments)).rejects.toThrow(unavailable ? 'read-only' : 'Attachments are unavailable')
      expect(reviewsApi.sendBotMessage).not.toHaveBeenCalled()
    } else {
      await act(async () => { await chatProps.current!.onSend('Work', attachments) })
      expect(reviewsApi.sendBotMessage).toHaveBeenCalledWith(expect.objectContaining({ scope, status }), 'Work', expect.any(String), attachments)
    }
  })
  it('rejects attachments when authoritative reconciliation changes active to paused without disabling owner control text', async () => {
    vi.mocked(api.getBot).mockResolvedValue({ ...bot, status: api.BotStatus.Active })
    render(<BotWorkspace route={{ botId: 'bot', scope: 'personal' }} theme="dark" userId="owner" />)
    await screen.findByLabelText('Shared composer')
    reconciledBot.current = { ...bot, status: api.BotStatus.Paused }
    await act(async () => { await expect(chatProps.current!.onSend('Work', [{ filename: 'notes.txt', mimeType: 'text/plain', data: 'bm90ZXM=' }])).rejects.toThrow('Attachments are unavailable') })
    expect(reviewsApi.sendBotMessage).not.toHaveBeenCalled()
    await act(async () => { await chatProps.current!.onSend('Discuss setup') })
    expect(reviewsApi.sendBotMessage).toHaveBeenCalledWith(expect.objectContaining({ status: api.BotStatus.Paused }), 'Discuss setup', expect.any(String), undefined)
  })
  it('keeps ordinary active send on runs', async () => {
    window.location.hash = botPath('bot', 'personal')
    vi.mocked(api.getBot).mockResolvedValue({ ...bot, status: 'active' })
    render(<BotWorkspace route={{ botId: 'bot', scope: 'personal' }} theme="dark" userId="owner" />)
    await screen.findByLabelText('Shared composer')
    await act(async () => { await chatProps.current!.onSend('Work') })
    expect(reviewsApi.sendBotMessage).toHaveBeenCalledWith(expect.objectContaining({ status: 'active' }), 'Work', expect.any(String), undefined)
    expect(api.requestBotConversation).not.toHaveBeenCalled()
    expect(api.requestBotRun).not.toHaveBeenCalled()
    expect(window.location.hash).toBe(`#${botPath('bot', 'personal')}`)
  })
  it('keeps ordered persisted decisions available in the conversation', async () => {
    const approval = { run_id: 'r', version: 1, action_digest: 'digest', action: {}, status: 'pending' as const }
    vi.mocked(api.listBotApprovals).mockResolvedValue({ approvals: [
      { ...approval, id: 'later', expires_at: '2099-02-01', interaction: { kind: 'chat_question', question_id: 'q2', payload: { kind: 'yesno', prompt: 'Later decision' } } },
      { ...approval, id: 'first', expires_at: '2099-01-01', interaction: { kind: 'chat_question', question_id: 'q1', payload: { kind: 'yesno', prompt: 'First decision' } } },
    ] })
    render(<BotWorkspace route={{ botId: 'bot', scope: 'personal' }} theme="dark" userId="owner" />)
    await waitFor(() => expect(chatProps.current?.pendingApprovalIds).toEqual(['first', 'later']))
    const review = render(<>{chatProps.current!.renderReview('approval', 'first')}{chatProps.current!.renderReview('approval', 'later')}</>)
    const inbox = review.container
    expect(inbox.textContent!.indexOf('First decision')).toBeLessThan(inbox.textContent!.indexOf('Later decision'))
    expect(screen.queryByLabelText('Decision summary')).not.toBeInTheDocument()
  })
  it('hides old Bot and its open file pane immediately on route/scope switch', async () => {
    const view = render(<BotWorkspace route={{ botId: 'bot', scope: 'personal' }} theme="dark" userId="owner" />)
    await screen.findByRole('button', { name: 'Watcher details' })
    expect(screen.queryByRole('tablist')).not.toBeInTheDocument()
    const composer = screen.getByLabelText('Shared composer')
    fireEvent.change(composer, { target: { value: 'Unsent message' } })
    fireEvent.click(screen.getByRole('button', { name: 'Watcher details' }))
    vi.mocked(api.getBot).mockImplementation(() => new Promise(() => {}))
    view.rerender(<BotWorkspace route={{ botId: 'other', scope: 'team' }} theme="dark" userId="owner" />)
    expect(screen.queryByRole('heading', { name: 'Watcher' })).not.toBeInTheDocument()
    expect(screen.queryByLabelText('Shared composer')).not.toBeInTheDocument()
    expect(screen.queryByRole('complementary', { name: 'Bot details' })).not.toBeInTheDocument()
  })
  it('lets team members converse while the server authorizes admission', async () => {
    vi.mocked(api.getBot).mockResolvedValue({ ...bot, scope: 'team', status: 'active' })
    render(<BotWorkspace route={{ botId: 'bot', scope: 'team' }} theme="dark" userId="member" />)
    expect(await screen.findByLabelText('Shared composer')).not.toBeDisabled()
  })
  it('keeps personal sidebar inventory on team route navigation without selecting the wrong Bot', async () => {
    const { rerender } = render(<BotSidebar activeId="bot" activeScope="personal" />)
    await screen.findByRole('link', { name: /Watcher/ })
    rerender(<BotSidebar activeId="bot" activeScope="team" />)
    expect(screen.getByRole('link', { name: /Watcher/ })).toHaveAttribute('href', '#/chat/bots/personal/bot')
    expect(screen.getByRole('link', { name: /Watcher/ })).not.toHaveAttribute('aria-current')
    expect(vi.mocked(api.listBots).mock.calls.every(([scope]) => scope === 'personal')).toBe(true)
  })
  it('round trips explicit Bot/run routes without treating them as Chat sessions', () => {
    expect(parseHash(`#${botPath('a b', 'team', 'run')}`)).toEqual({ view: 'chat', params: { botId: 'a b', botScope: 'team', runId: 'run' } })
  })
  it.each(['paused', 'stopped', 'deleted'] as const)('enforces %s composer availability', async status => {
    vi.mocked(api.getBot).mockResolvedValue({ ...bot, status })
    render(<BotWorkspace route={{ botId: 'bot', scope: 'personal' }} theme="light" userId="owner" />)
    const composer = await screen.findByLabelText('Shared composer')
    if (status === 'paused') { expect(composer).toBeEnabled(); expect(chatProps.current?.toolFree).toBe(true) }
    else expect(composer).toBeDisabled()
  })
  it('does not grant nonowner controls', async () => {
    render(<BotWorkspace route={{ botId: 'bot', scope: 'personal' }} theme="light" userId="other" />)
    expect(await screen.findByLabelText('Shared composer')).toBeDisabled()
    expect(screen.queryByRole('button', { name: 'Review resume' })).not.toBeInTheDocument()
  })
  it('saves only after content review, without lifecycle changes', async () => {
    vi.mocked(api.createBot).mockResolvedValue(bot)
    render(<BotCreateDialog open onClose={vi.fn()} />)
    fireEvent.change(screen.getByLabelText('Bot name'), { target: { value: 'Watcher' } })
    fireEvent.change(screen.getByLabelText('Bot charter'), { target: { value: 'Observe' } })
    fireEvent.click(screen.getByRole('button', { name: 'Review Bot' }))
    expect(screen.getByRole('button', { name: 'Create reviewed Bot' })).toBeDisabled()
    fireEvent.click(screen.getByRole('checkbox'))
    fireEvent.click(screen.getByRole('button', { name: 'Create reviewed Bot' }))
    await waitFor(() => expect(api.createBot).toHaveBeenCalledWith({ name: 'Watcher', definition: { charter: 'Observe' }, idempotency_key: expect.any(String) }))
    expect(api.botLifecycle).not.toHaveBeenCalled()
  })
  it('shows Bot list failure and retries without requiring Chat success', async () => {
    vi.mocked(api.listBots).mockRejectedValueOnce(new Error('Bots unavailable'))
    render(<BotSidebar />)
    fireEvent.click(await screen.findByRole('button', { name: 'Retry Bots' }))
    expect(await screen.findByRole('link', { name: /Watcher/ })).toHaveAttribute('href', '#/chat/bots/personal/bot')
  })
  it('creates a disabled cron schedule only with a reason', async () => {
    render(<BotSchedule bot={bot} version={version} readOnly={false} onChange={vi.fn()} />)
    fireEvent.click(screen.getByLabelText('Use legacy instructions (no skill import)'))
    for (const [label, value] of [['Cron expression', '0 9 * * *'], ['Schedule instructions', 'Observe'], ['Trigger change reason', 'Reviewed']]) fireEvent.change(screen.getByLabelText(label), { target: { value } })
    fireEvent.click(screen.getByRole('button', { name: 'Save disabled schedule' }))
    await waitFor(() => expect(api.saveBotTrigger).toHaveBeenCalledWith(bot, expect.objectContaining({ enabled: false, kind: 'cron', timezone: 'UTC' }), 'Reviewed'))
  })
  it('requires goal completion criteria and keeps permission decisions digest bound', async () => {
    const { unmount } = render(<BotGoals bot={bot} goals={[]} readOnly={false} onChange={vi.fn()} />)
    expect(screen.getByRole('button', { name: 'Save goal' })).toBeDisabled()
    fireEvent.change(screen.getByLabelText('Goal title'), { target: { value: 'Verify source' } })
    fireEvent.change(screen.getByLabelText('Completion criteria'), { target: { value: 'Official evidence' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save goal' }))
    await waitFor(() => expect(goalsApi.createGoal).toHaveBeenCalled())
    unmount()
    const approval: api.BotApproval = { id: 'approval', run_id: 'run', version: 1, action_digest: 'exact', action: { tool: 'email' }, status: 'pending', expires_at: '2099-01-01' }
    render(<BotDecisionInbox bot={bot} approvals={[approval]} readOnly={false} onChange={vi.fn()} />)
    fireEvent.click(screen.getByRole('button', { name: 'Deny' }))
    await waitFor(() => expect(api.decideBotApproval).toHaveBeenCalledWith(bot, approval, 'denied', undefined))
  })
})

it('retains checkpoint continuation acceptance across higher enclosing sequences', async () => {
  const paused: import('@/api/botRunState').BotRunState = { schema_version: 1, bot_id: 'bot', run_id: 'saved', session_id: 'trace', home_session_id: 'home', presentation: '', status: 'interrupted', state_sequence: 9, progress: { schema_version: 1, bot_id: 'bot', run_id: 'saved', session_id: 'trace', revision: 4, phase: 'suspended', reason: 'paused', active_duration_nanos: 21600000000000 } }
  continuationStates.value = [paused]
  vi.mocked(reviewsApi.continueInteractive).mockResolvedValue({} as api.BotRun)
  render(<BotWorkspace route={{ botId: 'bot', scope: 'personal' }} theme="light" userId="owner" />)
  fireEvent.click(await screen.findByRole('button', { name: 'Continue saved progress' }))
  expect(await screen.findByRole('button', { name: 'Continuation requested' })).toBeDisabled()
  continuationStates.value = [{ ...paused, state_sequence: 10 }]
  act(() => window.dispatchEvent(new Event('astonish:bots-updated')))
  await waitFor(() => expect(reviewsApi.continueInteractive).toHaveBeenCalledOnce())
  expect(screen.getByRole('button', { name: 'Continuation requested' })).toBeDisabled()
  expect(reviewsApi.continueInteractive).toHaveBeenCalledWith(bot, 'saved', expect.any(String), { kind: 'progress_v1', checkpoint_revision: 4 })
  expect(reviewsApi.sendBotMessage).not.toHaveBeenCalled()
})

it('offers standalone continuation from interrupted snapshot without fabricating an answer or resending', async () => {
  continuationStates.value = [{schema_version:1,bot_id:'bot',run_id:'interrupted',session_id:'trace',home_session_id:'home',presentation:'home_interactive',status:'interrupted',state_sequence:9,reason:'continuation_required'}]
  vi.mocked(reviewsApi.continueInteractive).mockResolvedValue({} as api.BotRun)
  render(<BotWorkspace route={{botId:'bot',scope:'personal'}} theme="dark" userId="owner" />)
  fireEvent.click(await screen.findByRole('button',{name:'Continue interactive'}))
  await waitFor(() => expect(reviewsApi.continueInteractive).toHaveBeenCalledWith(bot,'interrupted',expect.any(String)))
  expect(reviewsApi.sendBotMessage).not.toHaveBeenCalled()
})

it('never loads mutable Home files through the generated-artifact shell', async () => {
  render(<BotWorkspace route={{ botId: bot.id, scope: bot.scope }} theme="light" userId="owner" />)
  fireEvent.click(await screen.findByRole('button', { name: 'Watcher details' }))
  expect(filesApi.listBotFiles).not.toHaveBeenCalled()
  expect(screen.queryByText('Database-backed Configuration')).not.toBeInTheDocument()
})

it('pages registry artifacts across runs, refreshes review, and does not fetch on close', async () => {
 const a = { schema_version: 1 as const, id: 'one', home_id: bot.home!.id, relative_path: 'generated/one/capture.png', sha256: 'a'.repeat(64), size_bytes: 10, media_type: 'application/octet-stream', title: 'Capture', bot_id: bot.id, run_id: 'one-run', home_session_id: bot.home_session_id, producer: 'browser', call_id: 'call', output_index: 0, sequence: 1, ready_at: '2026-12-01T00:00:00Z', review_state: 'pending' as const, review_revision: 1 }
 const second = { ...a, id: 'two', run_id: 'two-run', relative_path: 'generated/two/capture.png' }
 let resolveFirst!: (page: Awaited<ReturnType<typeof filesApi.listBotArtifacts>>) => void
 // Background refreshes may restart page one before the initial request settles.
 // Pages are selected by cursor, not by how many requests happened to run.
 vi.mocked(filesApi.listBotArtifacts).mockImplementation((_id, _scope, _signal, cursor) => Promise.resolve(cursor === 'page-two' ? { artifacts: [second] } : { artifacts: [a], next: 'page-two' }))
 vi.mocked(filesApi.listBotArtifacts).mockImplementationOnce(() => new Promise(done => { resolveFirst = done }))
 render(<BotWorkspace route={{ botId: bot.id, scope: 'personal' }} theme="dark" userId="owner" />)
 fireEvent.click(await screen.findByRole('button', { name: 'Watcher details' }))
 fireEvent.click(screen.getByRole('tab', { name: 'Library' }))
 act(() => window.dispatchEvent(new CustomEvent('astonish:bot-files-refresh', { detail: { botId: bot.id } })))
 expect(vi.mocked(filesApi.listBotArtifacts).mock.calls[0][2]?.aborted).toBe(true)
 await act(async () => resolveFirst({ artifacts: [a], next: 'page-two' }))
 fireEvent.click(await screen.findByRole('button', { name: 'Show more' }, { timeout: 5000 }))
 await waitFor(() => expect(screen.getByTitle('generated/two/capture.png · 10 B')).toBeInTheDocument(), { timeout: 5000 })
 expect(filesApi.listBotArtifacts).toHaveBeenLastCalledWith(bot.id, bot.scope, expect.any(AbortSignal), 'page-two')
 const count = vi.mocked(filesApi.listBotArtifacts).mock.calls.length
 fireEvent.click(screen.getByRole('button', { name: 'Close details' }))
 expect(filesApi.listBotArtifacts).toHaveBeenCalledTimes(count)
 expect(filesApi.listBotFiles).not.toHaveBeenCalled()
})
