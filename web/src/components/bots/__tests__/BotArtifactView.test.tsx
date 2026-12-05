import { beforeEach, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import BotArtifactView from '../BotArtifactView'
import { teamFetch } from '@/api/teamContext'
vi.mock('@/api/teamContext', () => ({ teamFetch: vi.fn(), getActiveTeam: () => 'team' }))
const artifact = { id: 'artifact', home_id: 'home', relative_path: 'generated/capture.png', sha256: 'a'.repeat(64), size_bytes: 70, media_type: 'image/png', title: 'Capture' }
beforeEach(() => { vi.clearAllMocks(); URL.createObjectURL = vi.fn(() => 'blob:safe'); URL.revokeObjectURL = vi.fn() })
it('fetches authenticated raster bytes and revokes on replacement/unmount', async () => {
 vi.mocked(teamFetch).mockImplementation(async () => new Response(new Uint8Array([1,2]), { headers: { 'Content-Type': 'image/png' } }))
 const view = render(<BotArtifactView artifact={artifact} botId="bot" scope="team" />)
 expect(await screen.findByRole('img')).toHaveAttribute('src', 'blob:safe')
 expect(teamFetch).toHaveBeenCalledWith('/api/studio/bots/bot/artifacts/artifact/preview?scope=team', expect.objectContaining({ signal: expect.any(AbortSignal) }))
 view.rerender(<BotArtifactView artifact={{ ...artifact, id: 'revision' }} botId="bot" scope="team" />)
 await waitFor(() => expect(URL.revokeObjectURL).toHaveBeenCalledWith('blob:safe'))
 view.unmount(); expect(URL.revokeObjectURL).toHaveBeenCalledTimes(2)
})
it('keeps SVG inert text and failed review available, and invalidates on forbidden bytes', async () => {
 vi.mocked(teamFetch).mockResolvedValueOnce(new Response(JSON.stringify({ content: '<svg><script>bad()</script></svg>', truncated: false })))
 const view = render(<BotArtifactView artifact={{ ...artifact, media_type: 'image/svg+xml' }} botId="bot" scope="team" reviewState="failed" />)
 expect(await screen.findByText('<svg><script>bad()</script></svg>')).toBeInTheDocument()
 expect(screen.queryByRole('img')).toBeNull(); expect(screen.getByRole('button', { name: 'Download' })).not.toBeDisabled()
 vi.mocked(teamFetch).mockResolvedValueOnce(new Response('Forbidden', { status: 403 }))
 view.rerender(<BotArtifactView artifact={artifact} botId="bot" scope="team" />)
 expect(await screen.findByRole('alert')).toHaveTextContent('Forbidden')
 expect(screen.getByRole('button', { name: 'Download' })).toBeDisabled()
})
