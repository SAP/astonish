import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import BotSidebar from '../BotSidebar'
import BotWorkspace, { BotRunWorkDetails } from '../BotWorkspace'
import * as snapshots from '@/api/botSnapshot'
import * as bots from '@/api/bots'
import type { BotSnapshot } from '@/api/botSnapshot'
vi.mock('@/api/botSnapshot', () => ({ getBotSnapshot: vi.fn(), readBotActivityPage: vi.fn(), writeBotReadCursor: vi.fn() }))
vi.mock('@/api/botFiles', async original => ({ ...await original<typeof import('@/api/botFiles')>(), listBotArtifacts: vi.fn(async () => ({ artifacts: [] })) }))
vi.mock('@/api/auth', () => ({ getMe: async () => ({ user: { id: 'owner' } }) }))
vi.mock('@/api/botIntake', () => ({ currentIntakeNamespace: async () => 'fixture', readIntakePointer: () => null }))
vi.mock('../BotCreateDialog', () => ({ default: () => null }))
vi.mock('../BotPanels', () => ({ BotGoals: () => null, BotMemoryCharterPanel: () => null, BotSchedule: () => null, BotTemplatePublication: () => null }))
vi.mock('../BotControls', () => ({ BotDecisionInbox: () => null, BotLifecycleControls: () => null, BotPolicySummary: () => null }))
vi.mock('../../StudioChat', () => ({ default: () => <div>Shared transcript</div> }))
vi.mock('../BotIdentityPanel', () => ({ default: () => null }))
vi.mock('@/api/bots', async original => ({ ...await original<typeof bots>(), listBots: vi.fn(), getBotVersion: vi.fn(), listBotRuns: vi.fn(), listBotGoals: vi.fn() }))
const bot: bots.Bot = { id: 'fixture', scope: 'personal', owner_id: 'owner', name: 'Watcher', status: 'active', version: 1, revision: 1, home_session_id: '', home: null, created_at: '', updated_at: '' }
const makeSnapshot = (read: number): BotSnapshot => ({ bot, read_cursor: { bot_id: bot.id, viewer_id: 'owner', sequence: read }, latest_sequence: 121, unread_count: 121-read, pending_approvals: [], latest_outcome: { id: 'latest', status: 'succeeded', report: { summary: 'Finished background check' } } as bots.BotRun })
beforeEach(() => {
  vi.clearAllMocks()
  vi.mocked(bots.listBots).mockResolvedValue({ bots: [bot] })
  vi.mocked(bots.listBotRuns).mockResolvedValue({ runs: [] })
  vi.mocked(bots.listBotGoals).mockResolvedValue({ goals: [] })
  vi.mocked(bots.getBotVersion).mockResolvedValue(undefined as unknown as bots.BotVersion)
  vi.mocked(snapshots.getBotSnapshot).mockResolvedValue(makeSnapshot(0))
  vi.mocked(snapshots.readBotActivityPage).mockImplementation(async (_id, _scope, _team, after) => ({ activity: Array.from({ length: Math.min(50, 121-after) }, (_, i) => ({ sequence: after+i+1, kind: 'report', created_at: '', payload: {} })) }))
  vi.mocked(snapshots.writeBotReadCursor).mockImplementation(async () => { vi.mocked(snapshots.getBotSnapshot).mockResolvedValue(makeSnapshot(121)) })
})
it.each(['checked', 'limitations', 'absent', 'unknown'] as const)('keeps latest and listed legacy %s assessment identical', async mode => {
  const quality: bots.BotQualityReport = { schema_version: mode === 'unknown' ? 99 : 1, work_revision: 2, requirements_digest: 'digest', outcome: bots.BotQualityOutcome.Accepted, repairs: 1, criteria: [{ criterion_id: 'receipt', verdict: bots.BotCriterionVerdict.Satisfied, method: bots.BotAssessmentMethod.Model, evidence_refs: ['candidate:digest'], explanation: 'Checked receipt' }], limitations: mode === 'limitations' ? ['Missing source'] : [] }
  const run = { id: 'latest', bot_id: bot.id, status: 'succeeded', trigger: 'manual', report: { summary: 'Receipt result', employee_message: { origin: bots.BotEmployeeMessageOrigin.Assessed }, quality: mode === 'absent' ? undefined : quality }, usage: { tool_calls: 0 } } as bots.BotRun
  vi.mocked(snapshots.getBotSnapshot).mockResolvedValue({ ...makeSnapshot(0), latest_outcome: { ...run, work: { schema_version: 1, protocol: bots.BotWorkProtocol.LegacyAssessment, bot_id: bot.id, run_id: run.id, work_revision: 2, phase: 'blocked' } } })
  vi.mocked(bots.listBotRuns).mockResolvedValue({ runs: [run] })
  render(<BotWorkspace route={{ botId: bot.id, scope: bot.scope }} theme="dark" userId="owner" />)
  await screen.findByRole('button', { name: 'Watcher details' })
  render(<><BotRunWorkDetails run={run} /><BotRunWorkDetails run={{ ...run, work: { schema_version: 1, protocol: bots.BotWorkProtocol.LegacyAssessment, bot_id: bot.id, run_id: run.id, work_revision: 2, phase: 'blocked' } }} /></>)
  const want = mode === 'checked' ? /Requirements checked/ : mode === 'limitations' ? /Requirements remain unmet or unverified/ : mode === 'absent' ? /Not assessed/ : /Assessment unavailable/
  await waitFor(() => expect(screen.getAllByText(want)).toHaveLength(2))
  expect(screen.queryByText('No work result yet')).not.toBeInTheDocument()
})

it.each([false, true])('keeps sidebar navigation and snapshot ownership separate (collapsed=%s)', async collapsed => {
  const { rerender } = render(<BotSidebar collapsed={collapsed} />)
  if (!collapsed) expect(await screen.findByRole('link', { name: 'Watcher' })).toHaveAttribute('title', 'Watcher')
  expect(snapshots.getBotSnapshot).not.toHaveBeenCalled()
  expect(snapshots.writeBotReadCursor).not.toHaveBeenCalled()
  rerender(<><BotSidebar collapsed={collapsed} /><BotWorkspace route={{ botId: bot.id, scope: bot.scope }} theme="dark" userId="owner" /></>)
  fireEvent.click(await screen.findByRole('button', { name: 'Watcher details' }))
  fireEvent.click(screen.getByRole('tab', { name: 'Library' }))
  await waitFor(() => expect(screen.getByRole('complementary', { name: 'Bot details' })).toHaveTextContent('No files yet'))
  expect(bots.getBotVersion).not.toHaveBeenCalled()
  expect(bots.listBotRuns).not.toHaveBeenCalled()
  expect(bots.listBotGoals).not.toHaveBeenCalled()
  expect(snapshots.writeBotReadCursor).not.toHaveBeenCalled()
  expect(screen.queryByText('Runs & activity')).not.toBeInTheDocument()
})
