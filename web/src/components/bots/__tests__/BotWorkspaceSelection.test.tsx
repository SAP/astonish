import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import BotWorkspace from '../BotWorkspace'
import type { Bot } from '@/api/bots'
import type { BotArtifactRecord } from '@/api/botFiles'
import type { BotSnapshot } from '@/api/botSnapshot'

// Keep the production Workspace, snapshot cache, library, preview and API clients.
// Only the unrelated chat/review presentation is replaced.
vi.mock('../../StudioChat', () => ({ default: () => <div>Shared transcript</div> }))
vi.mock('@/api/auth', () => ({ refreshToken: vi.fn(async () => { throw new Error('Expired') }) }))
// Identity reads are covered by BotIdentityPanel tests; this suite owns the Library.
vi.mock('../BotIdentityPanel', () => ({ default: () => null }))

const owner: Bot = { id: 'selection-bot', scope: 'personal', owner_id: 'owner', name: 'Watcher', status: 'active', revision: 1, version: 1, home_session_id: 'session', home: { id: 'home', bot_id: 'selection-bot', scope: 'personal', backend: 'docker', storage_key: 'volume', revision: 1 }, created_at: '', updated_at: '' }
const artifact = (sequence: number): BotArtifactRecord => ({ schema_version: 1, bot_id: owner.id, run_id: 'run', home_id: 'home', home_session_id: 'session', id: `artifact-${sequence}`, relative_path: `file-${sequence}.txt`, title: `File ${sequence}`, sha256: 'a'.repeat(64), size_bytes: 12, media_type: 'text/plain', producer: 'write_file', call_id: `call-${sequence}`, output_index: 0, ready_at: new Date(Date.UTC(2026, 11, 9, 0, 0, sequence)).toISOString(), sequence, review_state: 'pending', review_revision: 1 })
let registry: BotArtifactRecord[]
let snapshotStatus: number
let pageStatus: number
let badHome: boolean
let currentBot: Bot
let snapshotReads: number
let cursors: string[]
let pageGate: Promise<void> | undefined
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

beforeEach(() => {
  registry = [artifact(1)]
  snapshotStatus = pageStatus = 200; badHome = false; currentBot = owner; snapshotReads = 0; cursors = []; pageGate = undefined
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, window.location.origin)
    if (url.pathname.endsWith('/snapshot')) {
      snapshotReads++
      if (snapshotStatus !== 200) return new Response('Snapshot unavailable', { status: snapshotStatus })
      const snapshot: BotSnapshot = { bot: currentBot, latest_sequence: 0, unread_count: 0, read_cursor: { bot_id: owner.id, viewer_id: 'owner', sequence: 0 }, pending_approvals: [] }
      return json(snapshot)
    }
    if (url.pathname.endsWith('/artifacts')) {
      const cursor = url.searchParams.get('cursor') || ''
      cursors.push(cursor)
      if (pageGate) await pageGate
      if (cursor && pageStatus !== 200) return new Response('Later page unavailable', { status: pageStatus })
      const offset = Number(cursor || 0), rows = registry.slice(offset, offset + 100)
      return json({ artifacts: badHome ? rows.map(a => ({ ...a, home_id: 'wrong-home' })) : rows, ...(offset + 100 < registry.length ? { next: String(offset + 100) } : {}) })
    }
    if (url.pathname.endsWith('/preview')) return json({ content: `Bytes of ${url.pathname.split('/').at(-2)}`, truncated: false })
    if (url.pathname.endsWith('/approvals')) return json({ approvals: [] })
    if (url.pathname.endsWith('/proposals')) return json({ proposals: [] })
    throw new Error(`Unexpected request ${url}`)
  }))
})
afterEach(() => vi.unstubAllGlobals())
const refresh = () => act(() => { window.dispatchEvent(new Event('astonish:bots-updated')) })
async function open(sequence = 1) {
  render(<BotWorkspace route={{ botId: owner.id, scope: owner.scope }} theme="dark" userId="owner" />)
  fireEvent.click(await screen.findByRole('button', { name: 'Watcher details' }))
  fireEvent.click(screen.getByRole('tab', { name: 'Library' }))
  await screen.findByTitle('file-1.txt · 12 B')
  if (sequence > 100) {
    fireEvent.click(screen.getByRole('button', { name: 'Show more' }))
    await screen.findByTitle(`file-${sequence}.txt · 12 B`)
  }
  fireEvent.click(screen.getByTitle(`file-${sequence}.txt · 12 B`))
  await screen.findByText(`Bytes of artifact-${sequence}`)
}

it('snapshot-only 503 suspends selected preview and restores it with healthy files after recovery', async () => {
  await open()
  snapshotStatus = 503; refresh()
  await screen.findAllByText(/Updates unavailable/)
  expect(screen.queryByText('Files unavailable')).toBeNull()
  expect(screen.queryByText('Bytes of artifact-1')).toBeNull()
  snapshotStatus = 200; refresh()
  expect(await screen.findByText('Bytes of artifact-1')).toBeInTheDocument()
})

it('refreshes the loaded 101-artifact range atomically, retaining page-two selection and load-more continuation', async () => {
  registry = Array.from({ length: 101 }, (_, i) => artifact(i + 1))
  await open(101)
  registry.push(...Array.from({ length: 100 }, (_, i) => artifact(i + 102)))
  cursors = []
  let release!: () => void
  pageGate = new Promise<void>(done => { release = done })
  refresh()
  expect(screen.getByText('Loading files…')).toBeInTheDocument()
  expect(screen.queryByText('Bytes of artifact-101')).toBeNull()
  await act(async () => { pageGate = undefined; release() })
  expect(await screen.findByText('Bytes of artifact-101')).toBeInTheDocument()
  expect(cursors).toEqual(['', '100']) // No unbounded all-registry scan.
  fireEvent.click(screen.getByRole('button', { name: 'Back to files' }))
  const pane = screen.getByRole('complementary', { name: 'Bot details' })
  const rows = within(pane).getAllByTitle(/file-\d+\.txt/)
  expect(rows).toHaveLength(200)
  expect(new Set(rows.map(row => row.title)).size).toBe(200)
  expect(rows[0]).toHaveAttribute('title', 'file-200.txt · 12 B')
  expect(rows.at(-1)).toHaveAttribute('title', 'file-1.txt · 12 B')
  fireEvent.click(screen.getByRole('button', { name: 'Show more' }))
  await screen.findByTitle('file-201.txt · 12 B')
  expect(cursors).toEqual(['', '100', '200'])
  expect(within(pane).getAllByTitle(/file-\d+\.txt/)).toHaveLength(201)
  expect(screen.queryByRole('button', { name: 'Show more' })).toBeNull()
})

it('later-page transient failure retains the full range and selection until successful retry', async () => {
  registry = Array.from({ length: 101 }, (_, i) => artifact(i + 1)); await open(101)
  pageStatus = 503; refresh()
  await screen.findByText('Later page unavailable')
  expect(screen.getByTitle('file-101.txt · 12 B')).toBeDisabled()
  expect(screen.queryByText('Bytes of artifact-101')).toBeNull()
  pageStatus = 200
  fireEvent.click(within(screen.getByRole('complementary', { name: 'Bot details' })).getByRole('button', { name: 'Retry' }))
  expect(await screen.findByText('Bytes of artifact-101')).toBeInTheDocument()
})

it('successful disappearance on a later page clears selection, and reappearance does not restore it', async () => {
  registry = Array.from({ length: 101 }, (_, i) => artifact(i + 1)); await open(101)
  registry = registry.filter(a => a.sequence !== 101); registry.push(artifact(102)); refresh()
  await screen.findByTitle('file-102.txt · 12 B')
  expect(screen.queryByText('Bytes of artifact-101')).toBeNull()
  registry.push(artifact(101)); refresh()
  await screen.findByTitle('file-101.txt · 12 B')
  expect(screen.queryByText('Bytes of artifact-101')).toBeNull()
})

it.each([401, 403, 404, 410])('snapshot %i clears protected content and selection even after recovery', async status => {
  await open(); snapshotStatus = status; refresh()
  await screen.findByRole('button', { name: 'Retry workspace' })
  expect(screen.queryByText('Bytes of artifact-1')).toBeNull()
  snapshotStatus = 200; fireEvent.click(screen.getByRole('button', { name: 'Retry workspace' }))
  fireEvent.click(await screen.findByRole('button', { name: 'Watcher details' }))
  fireEvent.click(screen.getByRole('tab', { name: 'Library' }))
  await screen.findByTitle('file-1.txt · 12 B')
  expect(screen.queryByText('Bytes of artifact-1')).toBeNull()
})

it.each([401, 403, 404, 410])('later-page %i invalidates all retained rows and selected bytes', async status => {
  registry = Array.from({ length: 101 }, (_, i) => artifact(i + 1)); await open(101)
  pageStatus = status; refresh()
  await screen.findByText('Files unavailable')
  expect(screen.queryByTitle('file-1.txt · 12 B')).toBeNull()
  expect(screen.queryByText('Bytes of artifact-101')).toBeNull()
  pageStatus = 200; refresh()
  await screen.findByTitle('file-1.txt · 12 B')
  expect(screen.queryByText('Bytes of artifact-101')).toBeNull()
})

it('Home mismatch is authoritative invalidation, not a recoverable transport failure', async () => {
  await open(); badHome = true; refresh()
  await screen.findByText('Files unavailable')
  expect(screen.queryByTitle('file-1.txt · 12 B')).toBeNull()
  badHome = false; refresh(); await screen.findByTitle('file-1.txt · 12 B')
  expect(screen.queryByText('Bytes of artifact-1')).toBeNull()
})

it('a successful snapshot Home identity change closes preview before new Home files load', async () => {
  await open(); const before = snapshotReads
  currentBot = { ...owner, home: { ...owner.home!, id: 'new-home' }, home_session_id: 'new-session' }; refresh()
  await waitFor(() => expect(snapshotReads).toBeGreaterThan(before))
  await waitFor(() => expect(screen.queryByRole('complementary', { name: 'Bot details' })).toBeNull())
  expect(screen.queryByText('Bytes of artifact-1')).toBeNull()
})
