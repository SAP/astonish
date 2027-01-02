import { fireEvent, render, screen, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'

import type { ChatMsg } from '@/components/chat/chatTypes'
import CodeTranscript, { TRANSCRIPT_PAGE } from '../CodeTranscript'

function conversation(n: number): ChatMsg[] {
  return Array.from({ length: n }, (_, i) => (i % 2 === 0
    ? { type: 'user', content: `question ${i}` }
    : { type: 'agent', content: `answer ${i}` })) as ChatMsg[]
}

describe('CodeTranscript paging', () => {
  it('renders only the latest page of a long session and loads earlier pages on demand', () => {
    const total = TRANSCRIPT_PAGE * 2 + 10
    render(<CodeTranscript messages={conversation(total)} isStreaming={false} loading={false} />)
    expect(screen.getByText(`answer ${total - 1}`)).toBeInTheDocument()
    expect(screen.queryByText('question 0')).toBeNull()
    const more = screen.getByRole('button', { name: `Show earlier messages (${total - TRANSCRIPT_PAGE})` })
    fireEvent.click(more)
    expect(screen.getByRole('button', { name: `Show earlier messages (${total - 2 * TRANSCRIPT_PAGE})` })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /Show earlier messages/ }))
    expect(screen.getByText('question 0')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Show earlier messages/ })).toBeNull()
  })

  it('shows short sessions in full without the button', () => {
    render(<CodeTranscript messages={conversation(10)} isStreaming={false} loading={false} />)
    expect(screen.getByText('question 0')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Show earlier messages/ })).toBeNull()
  })
})

describe('CodeTranscript approval card', () => {
  it('shows the command a shell approval will run', () => {
    const msgs = [{ type: 'approval', toolName: 'shell_command', options: ['Allow', 'Deny'], args: { command: 'ls -lah' } }] as ChatMsg[]
    render(<CodeTranscript messages={msgs} isStreaming={false} loading={false} onApproval={() => {}} />)
    expect(screen.getByLabelText('Command')).toHaveTextContent('ls -lah')
  })

  it('lists the arguments of other tools', () => {
    const msgs = [{ type: 'approval', toolName: 'write_file', options: ['Allow'], args: { file_path: '/tmp/a.txt', content: 'hi' } }] as ChatMsg[]
    render(<CodeTranscript messages={msgs} isStreaming={false} loading={false} />)
    const list = screen.getByLabelText('Arguments')
    expect(list).toHaveTextContent('file_path')
    expect(list).toHaveTextContent('/tmp/a.txt')
  })
})

describe('CodeTranscript answered approval', () => {
  it('replaces the buttons with a decision line once the choice is sent', () => {
    const msgs = [
      { type: 'approval', toolName: 'shell_command', options: ['Allow', 'Always Allow', 'Deny'], args: { command: 'ls -lah' } },
      { type: 'user', content: 'Allow' },
      { type: 'agent', content: 'listed' },
    ] as ChatMsg[]
    render(<CodeTranscript messages={msgs} isStreaming={false} loading={false} onApproval={() => {}} />)
    expect(screen.queryByRole('button', { name: 'Allow' })).toBeNull()
    const line = screen.getByLabelText('Tool approval decision')
    expect(line).toHaveTextContent('Allow')
    expect(line).toHaveTextContent('ls -lah')
    expect(screen.getByText('listed')).toBeInTheDocument()
  })

  it('keeps the buttons while the approval waits', () => {
    const msgs = [{ type: 'approval', toolName: 'shell_command', options: ['Allow', 'Deny'], args: { command: 'ls' } }] as ChatMsg[]
    render(<CodeTranscript messages={msgs} isStreaming={false} loading={false} onApproval={() => {}} />)
    expect(screen.getByRole('button', { name: 'Allow' })).toBeEnabled()
  })
})

describe('CodeTranscript working line', () => {
  it('uses the host text when given (desktop: this Mac)', () => {
    render(<CodeTranscript messages={[{ type: 'user', content: 'hi' }] as ChatMsg[]} isStreaming loading={false} workingText="Astonish is working in astonish on this Mac…" />)
    expect(screen.getByRole('status')).toHaveTextContent('Astonish is working in astonish on this Mac…')
    expect(screen.getByRole('status')).not.toHaveTextContent('container')
  })

  it('keeps the container text in Code Cloud', () => {
    render(<CodeTranscript messages={[{ type: 'user', content: 'hi' }] as ChatMsg[]} isStreaming loading={false} container="sbx-1" />)
    expect(screen.getByRole('status')).toHaveTextContent('Astonish is working in sbx-1…')
  })
})

describe('CodeTranscript scroll position', () => {
  it('stays at the end while the opened transcript grows, until the user scrolls up', () => {
    const callbacks: Array<() => void> = []
    const original = globalThis.ResizeObserver
    globalThis.ResizeObserver = class { constructor(cb: () => void) { callbacks.push(cb) } observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver
    try {
      render(<CodeTranscript messages={conversation(10)} isStreaming={false} loading={false} />)
      const el = screen.getByTestId('code-transcript')
      let height = 4000
      Object.defineProperty(el, 'scrollHeight', { configurable: true, get: () => height })
      Object.defineProperty(el, 'clientHeight', { configurable: true, get: () => 600 })
      callbacks.forEach(cb => cb())
      expect(el.scrollTop).toBe(4000)
      height = 6000 // code blocks, images and tool output finished laying out
      callbacks.forEach(cb => cb())
      expect(el.scrollTop).toBe(6000)
      el.scrollTop = 100
      fireEvent.scroll(el)
      height = 7000
      callbacks.forEach(cb => cb())
      expect(el.scrollTop).toBe(100)
    } finally {
      globalThis.ResizeObserver = original
    }
  })
})

describe('CodeTranscript in a hidden view', () => {
  it('restores the scroll offset when its view shows again (display: none loses it)', () => {
    const callbacks: Array<() => void> = []
    const original = globalThis.ResizeObserver
    globalThis.ResizeObserver = class { constructor(cb: () => void) { callbacks.push(cb) } observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver
    try {
      render(<CodeTranscript messages={conversation(10)} isStreaming={false} loading={false} />)
      const el = screen.getByTestId('code-transcript')
      let client = 600
      Object.defineProperty(el, 'scrollHeight', { configurable: true, get: () => (client ? 6000 : 0) })
      Object.defineProperty(el, 'clientHeight', { configurable: true, get: () => client })
      el.scrollTop = 2500
      fireEvent.scroll(el) // the user scrolled up to read
      client = 0 // the section is hidden
      el.scrollTop = 0
      fireEvent.scroll(el)
      callbacks.forEach(cb => cb())
      client = 600 // shown again
      callbacks.forEach(cb => cb())
      expect(el.scrollTop).toBe(2500)
    } finally {
      globalThis.ResizeObserver = original
    }
  })
})

describe('CodeTranscript approval presentation', () => {
  it('titles the card by the action, keeps the tool name small, and explains Always Allow', () => {
    const msgs = [{ type: 'approval', toolName: 'shell_command', options: ['Allow', 'Always Allow', 'Deny'], args: { command: 'git status', working_dir: '/repo' } }] as ChatMsg[]
    render(<CodeTranscript messages={msgs} isStreaming={false} loading={false} onApproval={() => {}} />)
    const card = screen.getByRole('group', { name: 'Tool approval' })
    expect(within(card).getByTestId('approval-title')).toHaveTextContent('Run a command')
    expect(within(card).getByText('shell_command').tagName).toBe('CODE')
    expect(within(card).getByLabelText('Command')).toHaveTextContent('git status')
    expect(within(card).getByText('in /repo')).toBeInTheDocument()
    expect(within(card).getByRole('button', { name: 'Copy command' })).toBeInTheDocument()
    const always = within(card).getByRole('button', { name: 'Always Allow' })
    expect(always).toHaveAttribute('title', expect.stringContaining('rest of this session'))
    expect(always).toHaveAccessibleDescription(expect.stringContaining('rest of this session'))
  })

  it('an answered approval reads as a decision line with the action', () => {
    const msgs = [
      { type: 'approval', toolName: 'read_file', options: ['Allow', 'Deny'], args: { path: 'a.go' } },
      { type: 'user', content: 'Deny' },
    ] as ChatMsg[]
    render(<CodeTranscript messages={msgs} isStreaming={false} loading={false} />)
    expect(screen.getByLabelText('Tool approval decision')).toHaveTextContent('Denied·Read a filea.go')
  })
})

describe('CodeTranscript approval is the last thing', () => {
  const prose = '`read_file` wants to access files outside the project directory:\n  • /x/a.md\n\nProject directory: /repo'
  it('hides the prompt prose sent after the card', () => {
    const msgs = [
      { type: 'tool_call', toolName: 'read_file', toolArgs: { path: '/x/a.md' } },
      { type: 'approval', toolName: 'read_file', kind: 'folder', paths: ['/x/a.md'], options: ['Allow once', 'Deny'] },
      { type: 'agent', content: prose },
    ] as ChatMsg[]
    render(<CodeTranscript messages={msgs} isStreaming={false} loading={false} onApproval={() => {}} />)
    expect(screen.getByRole('group', { name: 'Folder access approval' })).toBeInTheDocument()
    expect(screen.queryByText(/wants to access files outside/)).toBeNull()
    expect(screen.queryByText(/Project directory:/)).toBeNull()
  })

  it('keeps ordinary agent text after an approval', () => {
    const msgs = [
      { type: 'approval', toolName: 'read_file', kind: 'folder', paths: ['/x'], options: ['Allow once', 'Deny'] },
      { type: 'agent', content: 'I need that file to continue.' },
    ] as ChatMsg[]
    render(<CodeTranscript messages={msgs} isStreaming={false} loading={false} />)
    expect(screen.getByText('I need that file to continue.')).toBeInTheDocument()
  })

  it('reads a stored answer instruction as the decision, not a user bubble', () => {
    const msgs = [
      { type: 'approval', toolName: 'read_file', kind: 'folder', paths: ['/x/a.md'], options: ['Allow once', 'Deny'] },
      { type: 'user', content: 'The user authorized `read_file`. Immediately retry the previous tool call with the exact same arguments.' },
    ] as ChatMsg[]
    render(<CodeTranscript messages={msgs} isStreaming={false} loading={false} />)
    expect(screen.getByLabelText('Folder access decision')).toHaveTextContent('Allowed')
    expect(screen.queryByText(/The user authorized/)).toBeNull()
  })
})
