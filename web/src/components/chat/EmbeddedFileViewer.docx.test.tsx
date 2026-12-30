import { render, screen, fireEvent, waitFor } from '@testing-library/react'
import { describe, it, expect, vi, beforeEach } from 'vitest'
import EmbeddedFileViewer from './EmbeddedFileViewer'
import type { SessionArtifact } from './chatTypes'

const fetchArtifactContent = vi.fn()
vi.mock('../../api/studioChat', () => ({
  fetchArtifactContent: (...args: unknown[]) => fetchArtifactContent(...args),
  fetchArtifactBlob: vi.fn(),
  fetchArtifactPDFBlob: vi.fn(),
}))

const saveAs = vi.fn()
vi.mock('file-saver', () => ({ saveAs: (...args: unknown[]) => saveAs(...args) }))

vi.mock('./ArtifactMediaPlayer', () => ({
  default: () => <div data-testid="media-player" />,
}))

const artifact: SessionArtifact = {
  path: '/workspace/report.md',
  fileName: 'report.md',
  fileType: 'Markdown',
  toolName: 'write_file',
  isReport: true,
}

// Regression: @m2d/remark-docx 2.x defaults to a Uint8Array output. The
// viewer passed that to saveAs as if it were a Blob, so "Download as DOCX"
// silently produced nothing. The export must request (and save) a Blob.
describe('EmbeddedFileViewer DOCX export', () => {
  beforeEach(() => {
    fetchArtifactContent.mockReset()
    saveAs.mockReset()
  })

  it('saves a DOCX Blob named after the report', async () => {
    fetchArtifactContent.mockResolvedValue('# Report\n\n| a | b |\n|---|---|\n| 1 | 2 |\n')
    render(<EmbeddedFileViewer artifact={artifact} sessionId="s1" />)

    await screen.findByText('Report')
    fireEvent.click(screen.getByText('Download').closest('button')!)
    fireEvent.click(await screen.findByText('Download as DOCX'))

    await waitFor(() => expect(saveAs).toHaveBeenCalledTimes(1), { timeout: 10000 })
    const [blob, name] = saveAs.mock.calls[0]
    expect(blob).toBeInstanceOf(Blob)
    expect((blob as Blob).size).toBeGreaterThan(0)
    expect(name).toBe('report.docx')
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  }, 20000)
})
