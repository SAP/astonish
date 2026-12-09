import { beforeEach, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import BotEmployeeMessage from '../BotEmployeeMessage'
import { BotPublicationDelivery, publicationMarkdownComponents, publicationMarkdownUrlTransform } from '../BotFilesPanel'
import * as api from '@/api/botFiles'
import { markdownComponents } from '@/components/chat/markdownComponents'
vi.mock('@/api/botFiles', async original => ({ ...await original<typeof api>(), previewBotArtifactBlob: vi.fn(), downloadBotFile: vi.fn(), botFileAccess: vi.fn((target, preview, freshness) => ({ identity: JSON.stringify(target), freshness, preview: preview === 'text', readBlob: (signal: AbortSignal) => api.previewBotArtifactBlob(target, signal), readPreview: (signal: AbortSignal) => api.previewBotFile(target, signal), download: (signal: AbortSignal) => api.downloadBotFile(target, signal) })) }))
const artifact = { id: 'image', home_id: 'home', relative_path: 'generated/capture.png', sha256: 'a'.repeat(64), size_bytes: 70, media_type: 'image/png', title: 'Capture', preview: 'download' as const }
const publication: api.BotFilePublication = { schema_version: 1, bot_id: 'bot', run_id: 'run', home_id: 'home', home_session_id: 'session', report_sequence: 3, event_id: 'accepted', summary: '**Useful finding:** the page loaded. [Saved capture](generated/capture.png). ![Capture](generated/capture.png) [Missing](other/capture.png) [Source](https://example.com)', artifacts: [artifact] }
beforeEach(() => { vi.clearAllMocks(); URL.createObjectURL = vi.fn(() => 'blob:accepted'); URL.revokeObjectURL = vi.fn(); vi.mocked(api.previewBotArtifactBlob).mockResolvedValue(new Blob(['png'], { type: 'image/png' })) })
it.each(['personal', 'team'] as const)('retains markdown commentary, resolves exact saved paths and previews accepted raster once (%s)', async scope => {
  const view = render(<><BotEmployeeMessage components={publicationMarkdownComponents(publication, markdownComponents)} urlTransform={publicationMarkdownUrlTransform(publication)}>{publication.summary}</BotEmployeeMessage><BotPublicationDelivery publication={publication} scope={scope} /></>)
  expect(screen.getByText('Useful finding:', { selector: 'strong' })).toBeVisible()
  expect(screen.getByRole('link', { name: 'Source' })).toHaveAttribute('href', 'https://example.com')
  expect(screen.queryByRole('link', { name: 'Missing' })).toBeNull()
  expect(screen.queryByRole('link', { name: 'Saved capture' })).toBeNull()
  const image = await screen.findByRole('img', { name: 'Capture' })
  expect(image).toHaveAttribute('src', 'blob:accepted')
  expect(screen.getAllByRole('img')).toHaveLength(1)
  expect(api.previewBotArtifactBlob).toHaveBeenCalledWith({ kind: 'report', botId: 'bot', scope, path: artifact.relative_path, runId: 'run', reportSequence: 3, artifactId: 'image' }, expect.any(AbortSignal))
  fireEvent.click(screen.getByRole('button', { name: 'Saved capture' }))
  expect(document.activeElement).toHaveAttribute('id', 'accepted/image')
  fireEvent.click(screen.getByRole('button', { name: 'Open image Capture' }))
  fireEvent.change(await screen.findByRole('combobox', { name: 'Download image' }), { target: { value: 'original' } })
  expect(api.downloadBotFile).toHaveBeenCalledWith(expect.objectContaining({ kind: 'report', scope, runId: 'run', reportSequence: 3, artifactId: 'image' }), expect.any(AbortSignal))
  view.unmount()
  expect(URL.revokeObjectURL).toHaveBeenCalledWith('blob:accepted')
})
it.each(['artifact://image', 'artifact:image', 'generated/capture.png', './generated/capture.png', 'generated%2Fcapture.png'])('suppresses duplicate accepted image and resolves only accepted references (%s)', async reference => {
  const summary = `![Duplicate screenshot](${reference})\n\n**Useful finding:** the page loaded. [Saved capture](${reference}) [Unknown](artifact://other) ![Unknown image](artifact:other) [Unsafe](javascript:alert%281%29)`
  const view = render(<><BotEmployeeMessage components={publicationMarkdownComponents(publication, markdownComponents)} urlTransform={publicationMarkdownUrlTransform(publication)}>{summary}</BotEmployeeMessage><BotPublicationDelivery publication={publication} scope="personal" /></>)
  expect(screen.queryByText('Duplicate screenshot')).toBeNull()
  expect(screen.queryByRole('button', { name: 'Duplicate screenshot' })).toBeNull()
  expect(screen.getByText('Useful finding:', { selector: 'strong' })).toBeVisible()
  expect(screen.getByRole('button', { name: 'Saved capture' })).toBeVisible()
  expect(screen.queryByRole('link', { name: 'Unknown' })).toBeNull()
  expect(screen.queryByRole('link', { name: 'Unsafe' })).toBeNull()
  expect(await screen.findByRole('img', { name: 'Capture' })).toHaveAttribute('src', 'blob:accepted')
  expect(screen.getAllByRole('img')).toHaveLength(1)
  expect(view.container.querySelector('[src^="artifact:"], [href^="artifact:"], [href^="javascript:"]')).toBeNull()
})
it('retains the default sanitizer for unmatched protocols', () => {
  const transform = publicationMarkdownUrlTransform(publication)
  for (const url of ['artifact://other', 'artifact:other', 'javascript:alert(1)', 'data:image/png;base64,a', 'file:///capture.png']) expect(transform(url, 'src', { type: 'element', tagName: 'img', properties: {}, children: [] })).toBe('')
})
