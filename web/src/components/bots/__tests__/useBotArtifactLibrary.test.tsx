import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import { BotFilesWorkspaceShell } from '../BotFileLibrary'
import { useBotArtifactLibrary } from '../useBotArtifactLibrary'
import { listBotArtifacts, type BotArtifactRecord } from '@/api/botFiles'
import { BotAPIError, type Bot } from '@/api/bots'
vi.mock('@/api/botFiles', async original => ({ ...await original<typeof import('@/api/botFiles')>(), listBotArtifacts: vi.fn() }))
const bot = { id: 'bot', scope: 'team', name: 'Watcher', home_session_id: 'session', home: { id: 'home' } } as Bot
const artifact = { id: 'one', home_id: 'home', home_session_id: 'session', relative_path: 'capture.png', ready_at: '2026-12-09T00:00:00Z', size_bytes: 12 } as BotArtifactRecord
function Library({ owner = bot }: { owner?: Bot }) {
 const library = useBotArtifactLibrary(owner, 0)
 return <BotFilesWorkspaceShell name={owner.name} identity={`${owner.id}/${owner.home?.id}/${owner.home_session_id}`} entries={library.artifacts.map(a => ({ id: a.id, filename: a.relative_path, relativePath: a.relative_path, size: a.size_bytes || 0 }))} status={library.status} error={library.error} onOpen={library.onOpen} onClose={library.onClose} onRetry={library.retry} renderPreview={entry => <p>Bytes of {entry.id}</p>}>{null}</BotFilesWorkspaceShell>
}
beforeEach(() => vi.clearAllMocks())
async function select() {
 fireEvent.click(screen.getByRole('button', { name: 'Watcher details' }))
 fireEvent.click(await screen.findByTitle('capture.png · 12 B'))
 expect(screen.getByText('Bytes of one')).toBeInTheDocument()
}
it('actual hook keeps selected identity across background loading and transient error to Ready', async () => {
 vi.mocked(listBotArtifacts).mockResolvedValueOnce({ artifacts: [artifact] })
 render(<Library />); await select()
 let resolve!: (page: { artifacts: BotArtifactRecord[] }) => void
 vi.mocked(listBotArtifacts).mockImplementationOnce(() => new Promise(done => { resolve = done }))
 act(() => window.dispatchEvent(new Event('astonish:bots-updated')))
 expect(screen.getByRole('status')).toHaveTextContent('Loading files')
 expect(screen.queryByText('Bytes of one')).toBeNull()
 await act(async () => resolve({ artifacts: [artifact] }))
 expect(screen.getByText('Bytes of one')).toBeInTheDocument()
 vi.mocked(listBotArtifacts).mockRejectedValueOnce(new BotAPIError(503, 'Temporary'))
 act(() => window.dispatchEvent(new Event('astonish:bots-updated')))
 expect(await screen.findByRole('alert')).toHaveTextContent('Temporary')
 expect(screen.getByTitle('capture.png · 12 B')).toBeDisabled()
 expect(screen.queryByText('Bytes of one')).toBeNull()
 vi.mocked(listBotArtifacts).mockResolvedValueOnce({ artifacts: [artifact] })
 fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
 expect(await screen.findByText('Bytes of one')).toBeInTheDocument()
})
it.each([401, 403, 404, 410])('authorization/deletion %i clears selection permanently', async status => {
 vi.mocked(listBotArtifacts).mockResolvedValueOnce({ artifacts: [artifact] })
 render(<Library />); await select()
 vi.mocked(listBotArtifacts).mockRejectedValueOnce(new BotAPIError(status, 'Unavailable'))
 act(() => window.dispatchEvent(new Event('astonish:bots-updated')))
 await waitFor(() => expect(screen.getByRole('status')).toHaveTextContent('Files unavailable'))
 expect(screen.queryByText('Bytes of one')).toBeNull()
 vi.mocked(listBotArtifacts).mockResolvedValueOnce({ artifacts: [artifact] })
 act(() => window.dispatchEvent(new Event('astonish:bots-updated')))
 expect(await screen.findByTitle('capture.png · 12 B')).not.toBeDisabled()
 expect(screen.queryByText('Bytes of one')).toBeNull()
})
it('successful disappearance clears selection and a Home change discards last-known rows', async () => {
 vi.mocked(listBotArtifacts).mockResolvedValueOnce({ artifacts: [artifact] })
 const view = render(<Library />); await select()
 vi.mocked(listBotArtifacts).mockResolvedValueOnce({ artifacts: [] })
 act(() => window.dispatchEvent(new Event('astonish:bots-updated')))
 expect(await screen.findByText(/No files yet/)).toBeInTheDocument()
 vi.mocked(listBotArtifacts).mockResolvedValueOnce({ artifacts: [artifact] })
 act(() => window.dispatchEvent(new Event('astonish:bots-updated')))
 expect(await screen.findByTitle('capture.png · 12 B')).toBeInTheDocument()
 expect(screen.queryByText('Bytes of one')).toBeNull()
 vi.mocked(listBotArtifacts).mockRejectedValueOnce(new BotAPIError(503, 'Temporary'))
 view.rerender(<Library owner={{ ...bot, home: { ...bot.home!, id: 'new-home' } }} />)
 expect(screen.queryByRole('complementary')).toBeNull()
 fireEvent.click(screen.getByRole('button', { name: 'Watcher details' }))
 expect(await screen.findByRole('alert')).toHaveTextContent('Temporary')
 expect(screen.queryByTitle('capture.png · 12 B')).toBeNull()
})
