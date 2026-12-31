import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'

import ChatComposer from '../ChatComposer'
import ChatToolbar from '../ChatToolbar'
import type { ChatAttachments } from '../useChatAttachments'

function noFiles(over: Partial<ChatAttachments> = {}): ChatAttachments {
  return {
    attachments: [], isDragOver: false, addFiles: vi.fn(), remove: vi.fn(), clear: vi.fn(), restore: vi.fn(),
    toPayloads: vi.fn().mockResolvedValue([]),
    dragProps: { onDragOver: vi.fn(), onDragLeave: vi.fn(), onDrop: vi.fn() },
    ...over,
  }
}

describe('ChatComposer', () => {
  it('sends with Enter and the send button; Shift+Enter does not send', async () => {
    const onSubmit = vi.fn()
    const onChange = vi.fn()
    const { rerender } = render(<ChatComposer value="" onChange={onChange} onSubmit={onSubmit} attachments={noFiles()} placeholder="Say hi" />)
    expect(screen.getByRole('button', { name: 'Send message' })).toBeDisabled()
    rerender(<ChatComposer value="hello" onChange={onChange} onSubmit={onSubmit} attachments={noFiles()} placeholder="Say hi" />)
    await userEvent.type(screen.getByTestId('chat-input'), '{Shift>}{Enter}{/Shift}')
    expect(onSubmit).not.toHaveBeenCalled()
    await userEvent.type(screen.getByTestId('chat-input'), '{Enter}')
    expect(onSubmit).toHaveBeenCalledTimes(1)
    await userEvent.click(screen.getByRole('button', { name: 'Send message' }))
    expect(onSubmit).toHaveBeenCalledTimes(2)
  })

  it('shows Stop while streaming and blocks sending', async () => {
    const onStop = vi.fn()
    render(<ChatComposer value="x" onChange={vi.fn()} onSubmit={vi.fn()} attachments={noFiles()} placeholder="p" streaming onStop={onStop} />)
    expect(screen.getByRole('button', { name: 'Send message' })).toBeDisabled()
    await userEvent.click(screen.getByTitle('Stop'))
    expect(onStop).toHaveBeenCalled()
  })

  it('lists attachments and removes them', async () => {
    const remove = vi.fn()
    const file = new File(['a'], 'notes.txt', { type: 'text/plain' })
    render(<ChatComposer value="" onChange={vi.fn()} onSubmit={vi.fn()} placeholder="p"
      attachments={noFiles({ remove, attachments: [{ id: 'a1', file, preview: null, mimeType: 'text/plain', name: 'notes.txt' }] })} />)
    expect(screen.getByText('notes.txt')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Send message' })).toBeEnabled()
    await userEvent.click(screen.getByTitle('Remove'))
    expect(remove).toHaveBeenCalledWith('a1')
  })

  it('is fully off when disabled, keeping the text', () => {
    render(<ChatComposer value="kept" onChange={vi.fn()} onSubmit={vi.fn()} attachments={noFiles()} placeholder="Signed out" disabled />)
    expect(screen.getByTestId('chat-input')).toBeDisabled()
    expect(screen.getByTestId('chat-input')).toHaveValue('kept')
    expect(screen.getByRole('button', { name: 'Send message' })).toBeDisabled()
  })
})

describe('ChatToolbar', () => {
  it('shows the model slot, toggles the memory scope and shows usage', async () => {
    const onMemoryScopeChange = vi.fn()
    render(<ChatToolbar model={<span>Model: x</span>} memoryScope="team" onMemoryScopeChange={onMemoryScopeChange}
      usage={{ inputTokens: 1, outputTokens: 1, totalTokens: 2 }} isStreaming={false} sessionStartTime={null} />)
    expect(screen.getByText('Model: x')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Team' }))
    expect(onMemoryScopeChange).toHaveBeenCalledWith('personal')
    expect(screen.getByTitle('Token usage')).toBeInTheDocument()
  })
})
