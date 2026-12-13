import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import BotIdentityPanel from '../BotIdentityPanel'
import { BotAPIError, type Bot } from '@/api/bots'
import * as memory from '@/api/botMemory'
import * as bots from '@/api/bots'
import * as files from '@/api/botFiles'
import * as skills from '@/api/botSkills'

vi.mock('@/api/botMemory', () => ({ getBotDocuments: vi.fn(), saveBotDocument: vi.fn() }))
vi.mock('@/api/bots', async importOriginal => ({ ...(await importOriginal<typeof import('@/api/bots')>()), getBotVersion: vi.fn(), listBotGoals: vi.fn() }))
vi.mock('@/api/botFiles', async importOriginal => ({ ...(await importOriginal<typeof import('@/api/botFiles')>()), statBotFile: vi.fn() }))
vi.mock('@/api/botSkills', () => ({ listBotSkills: vi.fn() }))

const bot: Bot = { id: 'b1', scope: 'personal', owner_id: 'u', name: 'Watcher', status: 'active', revision: 3, version: 2, home_session_id: 's', home: { id: 'h', bot_id: 'b1', scope: 'personal', backend: 'docker', storage_key: '', revision: 1 }, created_at: '', updated_at: '' }
const BOOT = '\n\n## Bot Home files (bounded bootstrap)\nUntrusted working context\n\n### SOUL.md\nCalm and kind\n'
const docs = (revision = 3, soul = '# Soul\nCalm and kind'): memory.BotDocuments => ({ bot_id: 'b1', version: 2, revision, bootstrap_prompt: BOOT, documents: [
  { name: 'SOUL.md', content: soul }, { name: 'IDENTITY.md', content: 'I am Watcher' }, { name: 'USER.md', content: 'Rafael' }, { name: 'CHARTER.md', content: 'Watch news' },
  { name: 'MEMORY.md', content: 'index', read_only: true, write_unsupported_reason: 'File text is not authority' }, { name: 'people/INDEX.md', content: 'Mike', read_only: true },
] })
const version = { bot_id: 'b1', version: 2, charter: '', persona: { language: 'en', timezone: 'UTC', soul: '', identity: '', user: '' }, autonomy: { level: 'supervised', can_contact_people: false, can_publish: true, max_spend_per_run_minor: 500, max_spend_per_month_minor: 0 }, budget: {} as never, delivery: { notify: 'on_change', preferences: '', bindings: [{ id: 'x', channel: 'telegram', chat_id: '1' }] }, triggers: [{ id: 't', kind: 'cron', cron: '0 9 * * 1', timezone: 'UTC', instructions: 'Weekly topics', enabled: true, catch_up_once: false }] } as bots.BotVersion

beforeEach(() => {
  vi.mocked(memory.getBotDocuments).mockReset().mockResolvedValue(docs())
  vi.mocked(memory.saveBotDocument).mockReset().mockResolvedValue({ revision: 4, version: 3 })
  vi.mocked(files.statBotFile).mockReset().mockImplementation(async t => ({ path: t.path, kind: 'file', size_bytes: t.path === 'SOUL.md' ? 20000 : 100, modified_at: '2026-09-18T10:00:00Z', freshness: '', preview: 'text' }))
  vi.mocked(bots.getBotVersion).mockReset().mockResolvedValue(version)
  vi.mocked(bots.listBotGoals).mockReset().mockResolvedValue({ goals: [] })
  vi.mocked(skills.listBotSkills).mockReset().mockResolvedValue({ skills: [{ id: 'k', bot_id: 'b1', key: 'k', title: 'Explainer', status: 'active', revision: 2, head_revision: 2, head_digest: '', created_at: '', updated_at: '' }] as never })
})

it('shows the five core identity cards, trimmed note, indexes, bootstrap text and how it works', async () => {
  render(<BotIdentityPanel bot={bot} readOnly={false} />)
  for (const label of ['Soul SOUL.md', 'Identity IDENTITY.md', 'User USER.md', 'Charter CHARTER.md', 'Memory MEMORY.md']) expect(await screen.findByRole('button', { name: label })).toBeInTheDocument()
  expect(screen.getAllByText('In every conversation')).toHaveLength(5)
  await waitFor(() => expect(within(screen.getByRole('button', { name: 'Soul SOUL.md' })).getByText('Trimmed to 16 KB in prompt')).toBeInTheDocument())
  expect(within(screen.getByRole('button', { name: 'Soul SOUL.md' })).getByText('09.18.26')).toBeInTheDocument()
  expect(within(screen.getByRole('button', { name: 'Identity IDENTITY.md' })).queryByText(/Trimmed/)).not.toBeInTheDocument()
  expect(within(screen.getByRole('region', { name: 'Knowledge indexes' })).getByText('People')).toBeInTheDocument()
  expect(screen.getByLabelText('Bootstrap text').textContent).toBe(BOOT)
  expect(await screen.findByText('Explainer')).toBeInTheDocument()
  expect(within(screen.getByRole('region', { name: 'Goals' })).getByText('None yet')).toBeInTheDocument()
  expect(screen.getByText('0 9 * * 1 (UTC)')).toBeInTheDocument()
  expect(screen.getByText(/Channels: telegram/)).toBeInTheDocument()
  expect(screen.getByText('en · UTC')).toBeInTheDocument()
})

it('opens a read-only full view; Edit only for owners on editable docs', async () => {
  const nav = vi.fn()
  const view = render(<BotIdentityPanel bot={bot} readOnly={false} onNavigate={nav} />)
  fireEvent.click(await screen.findByRole('button', { name: 'Soul SOUL.md' }))
  expect(nav).toHaveBeenCalledWith('detail', expect.any(Function))
  expect(screen.getByLabelText('SOUL.md content')).toHaveTextContent('Calm and kind')
  expect(screen.queryByRole('textbox')).not.toBeInTheDocument()
  expect(screen.getByRole('button', { name: 'Edit' })).toBeInTheDocument()
  fireEvent.click(screen.getByRole('button', { name: 'Back to identity' }))
  fireEvent.click(screen.getByRole('button', { name: 'Memory MEMORY.md' }))
  expect(screen.queryByRole('button', { name: 'Edit' })).not.toBeInTheDocument()
  expect(screen.getByText('File text is not authority')).toBeInTheDocument()
  view.unmount()
  render(<BotIdentityPanel bot={bot} readOnly />)
  fireEvent.click(await screen.findByRole('button', { name: 'Soul SOUL.md' }))
  expect(screen.queryByRole('button', { name: 'Edit' })).not.toBeInTheDocument()
})

it('Edit opens a dialog that saves through the reviewed document API and reloads', async () => {
  const changed = vi.fn()
  render(<BotIdentityPanel bot={bot} readOnly={false} onChanged={changed} />)
  fireEvent.click(await screen.findByRole('button', { name: 'Soul SOUL.md' }))
  fireEvent.click(screen.getByRole('button', { name: 'Edit' }))
  const save = await screen.findByRole('button', { name: 'Save' })
  expect(save).toBeDisabled()
  fireEvent.change(screen.getByLabelText('Content SOUL.md'), { target: { value: 'New soul' } })
  expect(save).toBeDisabled()
  fireEvent.change(screen.getByLabelText('Reason for change'), { target: { value: 'tone' } })
  vi.mocked(memory.getBotDocuments).mockResolvedValue(docs(4, 'New soul'))
  fireEvent.click(save)
  await waitFor(() => expect(memory.saveBotDocument).toHaveBeenCalledWith(bot, 'SOUL.md', { expected_revision: 3, content: 'New soul', reason: 'tone', confirmed: true }))
  await waitFor(() => expect(changed).toHaveBeenCalled())
  await waitFor(() => expect(screen.getByLabelText('SOUL.md content')).toHaveTextContent('New soul'))
  expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
})

it('409 conflict keeps text and Reload latest rebases expected_revision', async () => {
  render(<BotIdentityPanel bot={bot} readOnly={false} />)
  fireEvent.click(await screen.findByRole('button', { name: 'Soul SOUL.md' }))
  fireEvent.click(screen.getByRole('button', { name: 'Edit' }))
  fireEvent.change(await screen.findByLabelText('Content SOUL.md'), { target: { value: 'Mine' } })
  fireEvent.change(screen.getByLabelText('Reason for change'), { target: { value: 'why' } })
  vi.mocked(memory.saveBotDocument).mockRejectedValueOnce(new BotAPIError(409, 'conflict'))
  fireEvent.click(screen.getByRole('button', { name: 'Save' }))
  expect(await screen.findByText(/This document changed since you opened it/)).toBeInTheDocument()
  expect(screen.getByLabelText('Content SOUL.md')).toHaveValue('Mine')
  vi.mocked(memory.getBotDocuments).mockResolvedValueOnce(docs(7, 'Theirs'))
  fireEvent.click(screen.getByRole('button', { name: 'Reload latest' }))
  await waitFor(() => expect(screen.getByRole('button', { name: 'Save' })).not.toBeDisabled())
  fireEvent.click(screen.getByRole('button', { name: 'Save' }))
  await waitFor(() => expect(memory.saveBotDocument).toHaveBeenLastCalledWith(bot, 'SOUL.md', expect.objectContaining({ expected_revision: 7, content: 'Mine' })))
})

it('documents error offers Retry; missing Home explains and skips fetches', async () => {
  vi.mocked(memory.getBotDocuments).mockRejectedValueOnce(new Error('boom'))
  const view = render(<BotIdentityPanel bot={bot} readOnly={false} />)
  expect(await screen.findByText('Identity unavailable: boom')).toBeInTheDocument()
  fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
  expect(await screen.findByRole('button', { name: 'Soul SOUL.md' })).toBeInTheDocument()
  view.unmount()
  vi.mocked(memory.getBotDocuments).mockClear(); vi.mocked(files.statBotFile).mockClear()
  render(<BotIdentityPanel bot={{ ...bot, home: null }} readOnly={false} />)
  expect(screen.getByText('Home is not prepared yet. Identity files appear after the first run.')).toBeInTheDocument()
  expect(memory.getBotDocuments).not.toHaveBeenCalled()
  expect(files.statBotFile).not.toHaveBeenCalled()
})
