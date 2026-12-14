import { beforeEach, expect, it, vi } from 'vitest'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import BotArtifactView from '../BotArtifactView'
import { teamFetch } from '@/api/teamContext'
import { BotAPIError } from '@/api/bots'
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

it('keeps accepted thumbnail compact, opens shared image dialog, escapes and downloads the original with scoped authority', async () => {
 const access = { identity: 'personal/bot/report/1/image', freshness: artifact.sha256, preview: false, readBlob: vi.fn().mockResolvedValue(new Blob(['png'], { type: 'image/png' })), readPreview: vi.fn(), download: vi.fn().mockResolvedValue(undefined) }
 const view = render(<BotArtifactView compact artifact={artifact} botId="bot" scope="personal" fileAccess={access} />)
 expect(screen.getByRole('status')).toHaveTextContent('Loading preview')
 const thumb = await screen.findByRole('img', { name: 'Capture' })
 expect(thumb).toHaveClass('max-h-48')
 const button = screen.getByRole('button', { name: 'Open image Capture' })
 expect(button.getAttribute('style')).toContain('border: 0px')
 expect(button.getAttribute('style')).toContain('background: transparent')
 expect(button.getAttribute('style')).toContain('padding: 0px')
 expect(button).not.toHaveClass('border', 'w-full')
 expect(thumb).toHaveStyle({ width: 'auto', height: 'auto', maxWidth: '240px', maxHeight: '192px' })
 expect(screen.queryByText(/bytes|Review|generated\//)).toBeNull()
 fireEvent.click(screen.getByRole('button', { name: 'Open image Capture' }))
 expect(await screen.findByRole('dialog', { name: 'Preview capture.png' })).toBeVisible()
 fireEvent.change(screen.getByRole('combobox', { name: 'Download image' }), { target: { value: 'original' } })
 await waitFor(() => expect(access.download).toHaveBeenCalledWith(expect.any(AbortSignal)))
 expect(access.readBlob).toHaveBeenCalledTimes(1)
 expect(teamFetch).not.toHaveBeenCalled()
 fireEvent.keyDown(document, { key: 'Escape' })
 expect(screen.queryByRole('dialog')).toBeNull()
 view.unmount(); expect(URL.revokeObjectURL).toHaveBeenCalledWith('blob:safe')
})
it.each([415, 503])('compact preview %i still downloads the same-origin scoped original', async status => {
 vi.mocked(teamFetch).mockImplementation(async url => String(url).includes('download-ticket')
  ? new Response(JSON.stringify({ url: '/api/studio/bots/bot/artifacts/artifact/download?scope=team&ticket=authorized' }))
  : new Response('Preview unavailable', { status }))
 const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
  expect(this.href).toContain('/api/studio/bots/bot/artifacts/artifact/download?scope=team&ticket=authorized')
  expect(new URL(this.href).origin).toBe(window.location.origin)
 })
 const view = render(<BotArtifactView compact artifact={artifact} botId="bot" scope="team" />)
 expect(screen.getByRole('button', { name: 'Download' })).not.toBeDisabled()
 expect(await screen.findByRole('alert')).toHaveTextContent('Preview unavailable')
 fireEvent.click(screen.getByRole('button', { name: 'Download' }))
 await waitFor(() => expect(click).toHaveBeenCalledOnce())
 expect(teamFetch).toHaveBeenCalledWith('/api/studio/bots/bot/artifacts/artifact/download-ticket?scope=team', expect.objectContaining({ method: 'POST', signal: expect.any(AbortSignal) }))
 view.unmount(); click.mockRestore()
})
it.each([401, 403, 404, 410])('compact preview %i removes byte-access actions', async status => {
 const invalidated = vi.fn()
 const access = { identity: 'denied', freshness: 'sha', preview: false, readBlob: vi.fn().mockRejectedValue(new BotAPIError(status, 'Unavailable')), readPreview: vi.fn(), download: vi.fn() }
 render(<BotArtifactView compact artifact={artifact} botId="bot" scope="team" fileAccess={access} onInvalidated={invalidated} />)
 expect(await screen.findByRole('alert')).toHaveTextContent('Unavailable')
 expect(screen.queryByRole('button', { name: 'Download' })).toBeNull()
 expect(screen.queryByRole('img')).toBeNull()
 expect(invalidated).toHaveBeenCalledOnce()
})
it('download invalidation fences a pending compact preview', async () => {
 let resolve!: (blob: Blob) => void
 const access = { identity: 'denied-download', freshness: 'sha', preview: false, readBlob: vi.fn(() => new Promise<Blob>(done => { resolve = done })), readPreview: vi.fn(), download: vi.fn().mockRejectedValue(new BotAPIError(403, 'Forbidden')) }
 render(<BotArtifactView compact artifact={artifact} botId="bot" scope="team" fileAccess={access} />)
 fireEvent.click(screen.getByRole('button', { name: 'Download' }))
 expect((await screen.findAllByRole('alert'))[0]).toHaveTextContent('Files unavailable')
 await act(async () => resolve(new Blob(['png'], { type: 'image/png' })))
 expect(screen.queryByRole('img')).toBeNull()
 expect(screen.queryByRole('button', { name: 'Download' })).toBeNull()
})
it('retains compact preview denial without an active image or unscoped download', async () => {
 const access = { identity: 'denied', freshness: 'sha', preview: false, readBlob: vi.fn().mockRejectedValue(new Error('Forbidden')), readPreview: vi.fn(), download: vi.fn() }
 render(<BotArtifactView compact artifact={artifact} botId="bot" scope="team" fileAccess={access} />)
 expect(await screen.findByRole('alert')).toHaveTextContent('Forbidden')
 expect(screen.queryByRole('img')).toBeNull(); expect(screen.queryByRole('combobox')).toBeNull()
})
