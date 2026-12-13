import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import BotRunNow from '../BotRunNow'
import { BotMemoryCharterPanel } from '../BotPanels'
import * as memoryApi from '@/api/botMemory'
import * as api from '@/api/bots'
vi.mock('@/api/bots', async original => ({ ...await original<typeof api>(), requestBotRun: vi.fn() }))
vi.mock('@/api/botMemory', () => ({ getBotDocuments: vi.fn(), getBotMemoryHealth: vi.fn(), saveBotDocument: vi.fn() }))
const bot = { id: 'b', scope: 'team', owner_id: 'o', name: 'Bot', revision: 1, version: 1, status: 'active' } as api.Bot
beforeEach(() => vi.clearAllMocks())
it('preserves manual instructions and idempotency on failed admission retry', async () => {
  vi.mocked(api.requestBotRun).mockRejectedValueOnce(new Error('Temporary failure')).mockResolvedValueOnce({ id: 'run' } as api.BotRun)
  const onRun = vi.fn()
  render(<BotRunNow bot={bot} disabled={false} onRun={onRun} />)
  fireEvent.change(screen.getByLabelText('Run instructions'), { target: { value: 'Check evidence' } })
  fireEvent.click(screen.getByRole('button', { name: 'Run now' }))
  await screen.findByText('Temporary failure')
  expect(screen.getByLabelText('Run instructions')).toHaveValue('Check evidence')
  fireEvent.click(screen.getByRole('button', { name: 'Run now' }))
  await waitFor(() => expect(onRun).toHaveBeenCalled())
  expect(vi.mocked(api.requestBotRun).mock.calls[0]).toEqual(vi.mocked(api.requestBotRun).mock.calls[1])
})
it('preserves IDENTITY.md CAS conflict edits through version refetch and saves on the reloaded digest', async () => {
  vi.mocked(memoryApi.saveBotDocument).mockRejectedValueOnce(new api.BotAPIError(409, 'Identity changed; reload latest'))
  vi.mocked(memoryApi.getBotDocuments).mockResolvedValue({ bot_id: bot.id, revision: 1, version: 1, documents: [{ name: 'IDENTITY.md', content: 'Original', source_version: 'sha-1' }] })
  vi.mocked(memoryApi.getBotMemoryHealth).mockRejectedValue(new Error('Health unavailable'))
  const view = render(<BotMemoryCharterPanel bot={bot} readOnly={false} />)
  const editor = await screen.findByLabelText('Content IDENTITY.md')
  expect(screen.queryByLabelText('Reason IDENTITY.md')).not.toBeInTheDocument()
  fireEvent.change(editor, { target: { value: 'Local changes' } })
  fireEvent.click(screen.getByRole('button', { name: 'Save IDENTITY.md' }))
  await screen.findByText('Identity changed; reload latest')
  expect(memoryApi.saveBotDocument).toHaveBeenCalledWith(bot, 'IDENTITY.md', { expected_source_version: 'sha-1', content: 'Local changes' })
  view.rerender(<BotMemoryCharterPanel bot={{ ...bot, revision: 2, version: 2 }} readOnly={false} />)
  expect(screen.getByLabelText('Content IDENTITY.md')).toBe(editor)
  expect(editor).toHaveValue('Local changes')
  expect(screen.getByRole('button', { name: 'Save IDENTITY.md' })).toBeDisabled()
  vi.mocked(memoryApi.getBotDocuments).mockResolvedValue({ bot_id: bot.id, revision: 2, version: 2, documents: [{ name: 'IDENTITY.md', content: 'Server changed', source_version: 'sha-2' }] })
  fireEvent.click(screen.getByRole('button', { name: 'Reload and compare IDENTITY.md' }))
  await screen.findByText('Server changed')
  expect(editor).toHaveValue('Local changes')
  fireEvent.click(screen.getByRole('button', { name: 'Use latest version; keep my edits IDENTITY.md' }))
  vi.mocked(memoryApi.saveBotDocument).mockResolvedValueOnce({ bot_id: bot.id, document: 'IDENTITY.md', source_version: 'sha-3' })
  fireEvent.click(screen.getByRole('button', { name: 'Save IDENTITY.md' }))
  await waitFor(() => expect(memoryApi.saveBotDocument).toHaveBeenLastCalledWith(expect.objectContaining({ id: bot.id }), 'IDENTITY.md', { expected_source_version: 'sha-2', content: 'Local changes' }))
  expect(await screen.findByText(/^Saved\./)).toBeInTheDocument()
})
