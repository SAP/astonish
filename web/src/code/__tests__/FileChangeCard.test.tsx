import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'

import type { ChatMsg } from '@/components/chat/chatTypes'
import CodeTranscript from '../CodeTranscript'
import { fileChangeFromStep, parseVerificationContext } from '../fileChange'

const created = '@@ notes.md:1 (created)\n+ 1| # Title\n+ 2| \n+ 3| body'
const edited = '@@ app.go:41\n  40| func a() {\n- 41| \treturn 1\n+ 41| \treturn 2\n  42| }'

describe('parseVerificationContext', () => {
  it('reads the header and numbered rows', () => {
    const p = parseVerificationContext(edited)
    expect(p.name).toBe('app.go')
    expect(p.created).toBe(false)
    expect(p.rows.map(r => r.kind)).toEqual([' ', '-', '+', ' '])
    expect(p.rows[1]).toEqual({ kind: '-', n: 41, text: '\treturn 1' })
    expect(parseVerificationContext(created).created).toBe(true)
  })
})

describe('fileChangeFromStep', () => {
  it('uses only successful writes that recorded verification_context', () => {
    const ok = fileChangeFromStep({ toolName: 'write_file', callIndex: 0, status: 'complete', args: { path: '/r/notes.md', content: 'x' }, result: { verification_context: created } })
    expect(ok).toMatchObject({ path: '/r/notes.md', created: true, added: 3, removed: 0 })
    expect(fileChangeFromStep({ toolName: 'write_file', callIndex: 0, status: 'error', args: { path: 'a' }, result: { verification_context: created } })).toBeNull()
    expect(fileChangeFromStep({ toolName: 'edit_file', callIndex: 0, status: 'complete', args: { path: 'a' }, result: { success: false, verification_context: edited } })).toBeNull()
    expect(fileChangeFromStep({ toolName: 'edit_file', callIndex: 0, status: 'complete', args: { path: 'a', old_string: 'x', new_string: 'y' }, result: { message: 'ok' } })).toBeNull()
    expect(fileChangeFromStep({ toolName: 'read_file', callIndex: 0, status: 'complete', args: {}, result: { verification_context: edited } })).toBeNull()
  })
})

describe('CodeTranscript file change card', () => {
  const msgs = (tool: string, args: Record<string, unknown>, result: Record<string, unknown>) => [
    { type: 'user', content: 'write it' },
    { type: 'tool_call', toolName: tool, toolArgs: args },
    { type: 'tool_result', toolName: tool, toolResult: result },
    { type: 'agent', content: 'done' },
  ] as ChatMsg[]

  it('shows the created file with its lines after the activity line', () => {
    render(<CodeTranscript messages={msgs('write_file', { path: '/repo/notes.md', content: '# Title' }, { path: '/repo/notes.md', verification_context: created })} isStreaming={false} loading={false} workspace="/repo" />)
    const card = screen.getByTestId('file-change-card')
    expect(card).toHaveAccessibleName('Created notes.md')
    expect(card).toHaveTextContent('+3')
    expect(card).toHaveTextContent('# Title')
    fireEvent.click(screen.getByRole('button', { name: /notes\.md/ }))
    expect(card).not.toHaveTextContent('# Title')
  })

  it('shows an edit with removed and added lines', () => {
    render(<CodeTranscript messages={msgs('edit_file', { path: 'app.go', old_string: 'return 1', new_string: 'return 2' }, { success: true, verification_context: edited })} isStreaming={false} loading={false} />)
    const card = screen.getByTestId('file-change-card')
    expect(card).toHaveAccessibleName('Edited app.go')
    expect(card).toHaveTextContent('+1')
    expect(card).toHaveTextContent('−1')
    expect(card.querySelectorAll('tr[data-diff="-"]')).toHaveLength(1)
    expect(card.querySelectorAll('tr[data-diff="+"]')).toHaveLength(1)
  })

  it('shows no card for a failed write', () => {
    render(<CodeTranscript messages={msgs('write_file', { path: 'a.md', content: 'x' }, { error: 'permission denied' })} isStreaming={false} loading={false} />)
    expect(screen.queryByTestId('file-change-card')).toBeNull()
  })
})
