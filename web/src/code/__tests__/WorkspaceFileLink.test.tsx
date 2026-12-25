import { describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import CodeTranscript from '../CodeTranscript'
import { workspaceFilePath } from '../fileKinds'
import type { ChatMsg } from '@/components/chat/chatTypes'

describe('workspaceFilePath', () => {
  it('resolves workspace links and leaves other links alone', () => {
    expect(workspaceFilePath('workspace:outputs/a%20b.pdf')).toBe('outputs/a b.pdf')
    expect(workspaceFilePath('/root/workspace/outputs/x.zip')).toBe('outputs/x.zip')
    expect(workspaceFilePath('/sandbox/workspace/r.md', '/sandbox/workspace')).toBe('r.md')
    expect(workspaceFilePath('outputs/data.csv')).toBe('outputs/data.csv')
    expect(workspaceFilePath('./outputs/data.csv')).toBe('outputs/data.csv')
    for (const href of ['https://example.com/a.zip', 'mailto:a@b.c', '#top', '/etc/passwd', 'workspace:../x', 'outputs/../../x', '//cdn/x', '', undefined]) {
      expect(workspaceFilePath(href)).toBeNull()
    }
  })
})

describe('CodeTranscript workspace file links', () => {
  const messages: ChatMsg[] = [{ type: 'agent', content: 'Done.\n\nFiles:\n- [report.pdf](workspace:outputs/report.pdf)\n\nSee [the docs](https://example.com).' }]

  it('renders workspace links as download cards and keeps web links', async () => {
    const download = vi.fn().mockResolvedValue(undefined)
    render(<CodeTranscript messages={messages} isStreaming={false} loading={false} onDownloadFile={download} />)
    const card = screen.getByTestId('workspace-file-link')
    expect(card).toHaveTextContent('report.pdf')
    expect(card).toHaveTextContent('outputs')
    await userEvent.click(screen.getByRole('button', { name: 'Download report.pdf' }))
    expect(download).toHaveBeenCalledWith('outputs/report.pdf')
    const web = screen.getByRole('link', { name: 'the docs' })
    expect(web).toHaveAttribute('href', 'https://example.com')
    expect(web).toHaveAttribute('target', '_blank')
  })

  it('shows a download error on the card', async () => {
    const download = vi.fn().mockRejectedValue(new Error('file not found'))
    render(<CodeTranscript messages={messages} isStreaming={false} loading={false} onDownloadFile={download} />)
    await userEvent.click(screen.getByRole('button', { name: 'Download report.pdf' }))
    await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent('Download failed: file not found'))
  })

  it('without a download hook links stay plain', () => {
    render(<CodeTranscript messages={messages} isStreaming={false} loading={false} />)
    expect(screen.queryByTestId('workspace-file-link')).toBeNull()
  })
})
