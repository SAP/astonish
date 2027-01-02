import { describe, it, expect, vi, beforeEach } from 'vitest'
import { render, screen, act, waitFor, fireEvent } from '@testing-library/react'
import StudioChat, { StudioChatSurface } from '../StudioChat'
import { appendStreamingAgentText } from '../chat/streamingText'
import type { AgentMessage } from '../chat/chatTypes'
import { connectChat, connectChatStream, fetchCacheDiagnostics, fetchKnowledgeDebug, fetchSessionHistory, fetchSessions, fetchSessionStatus, patchSessionModel } from '../../api/studioChat'

// Mock all API modules
vi.mock('../../api/studioChat', async original => ({
  ...await original<typeof import('../../api/studioChat')>(),
  fetchSessions: vi.fn().mockResolvedValue([]),
  fetchSessionHistory: vi.fn().mockResolvedValue([]),
  deleteSession: vi.fn().mockResolvedValue({}),
  connectChat: vi.fn().mockReturnValue(new AbortController()),
  fetchCacheDiagnostics: vi.fn().mockResolvedValue({ sessionId: 'sess-debug', assistantTurn: 1, rounds: [] }),
  fetchKnowledgeDebug: vi.fn().mockResolvedValue({ sessionId: 'sess-debug', invocationId: 'inv-1', knowledge: null, tools: null }),
  stopChat: vi.fn().mockResolvedValue({}),
  fetchSessionStatus: vi.fn().mockResolvedValue({ running: false }),
  connectChatStream: vi.fn().mockReturnValue(new AbortController()),
  fetchNetworkDenials: vi.fn().mockResolvedValue([]),
  fetchSessionModelStatus: vi.fn().mockResolvedValue(null),
  patchSessionModel: vi.fn().mockResolvedValue({}),
  fetchAvailableProviders: vi.fn().mockResolvedValue([]),
}))

vi.mock('../../api/platform', () => ({
  listSessionMemories: vi.fn().mockResolvedValue({ memories: [] }),
}))

// Mock HomePage to avoid its dependencies
vi.mock('../HomePage', () => ({ default: () => <div data-testid="home-page">HomePage</div> }))

// Mock react-markdown to avoid ESM issues
vi.mock('react-markdown', async original => {
  const actual = await original<typeof import('react-markdown')>()
  return { ...actual, default: (props: import('react-markdown').Options) => props.children?.includes('SpaceX home page desktop screenshot') ? <actual.default {...props} /> : <span>{props.children}</span> }
})
vi.mock('remark-gfm', async original => await original())

describe('StudioChat', () => {
  it('splits differing known invocations without restamping the earlier streaming bubble', () => {
    const first = appendStreamingAgentText([], 'First', 'bot-report:one')
    const next = appendStreamingAgentText(first, 'Second', 'bot-report:two')
    expect(next).toHaveLength(2)
    expect(next[0]).toMatchObject({ content: 'First', invocationId: 'bot-report:one', _streaming: false })
    expect(next[1]).toMatchObject({ content: 'Second', invocationId: 'bot-report:two', _streaming: true })
    expect(first[0]).toMatchObject({ content: 'First', _streaming: true })
  })

  it('still merges same-invocation and ordinary ID-less chunks', () => {
    const same = appendStreamingAgentText(appendStreamingAgentText([], 'Hello', 'one'), ' world', 'one')
    expect(same).toHaveLength(1)
    expect(same[0]).toMatchObject({ content: 'Hello world', invocationId: 'one' })
    const ordinary = appendStreamingAgentText(appendStreamingAgentText([], 'Hello'), ' world')
    expect(ordinary).toHaveLength(1)
    expect(ordinary[0]).toMatchObject({ content: 'Hello world' })
  })

  it('preserves the first chunk server timestamp and omits missing or invalid values', () => {
    const timestamp = '2026-11-27T18:01:02Z'
    const first = appendStreamingAgentText([], 'First', 'one', timestamp)
    const same = appendStreamingAgentText(first, ' chunk', 'one', '2026-11-27T18:03:04Z')
    expect((same[0] as AgentMessage).timestamp).toBe(timestamp)
    const second = appendStreamingAgentText(same, 'Second', 'two', '2026-11-27T18:05:06Z')
    expect((second[0] as AgentMessage).timestamp).toBe(timestamp)
    expect((second[1] as AgentMessage).timestamp).toBe('2026-11-27T18:05:06Z')
    for (const invalid of [undefined, '', 'invalid', '123', '2026-99-99T18:00:00Z']) {
      const message = appendStreamingAgentText([], 'Untimed', 'one', invalid)
      expect((message[0] as AgentMessage).timestamp).toBeUndefined()
      const later = appendStreamingAgentText(message, ' chunk', 'one', timestamp)
      expect((later[0] as AgentMessage).timestamp).toBeUndefined()
    }
  })

  it.each(['light', 'dark'])('renders server delivery times beside Agent in transcript and activity in %s', async theme => {
    const timestamp = '2026-11-27T18:01:02Z'
    vi.mocked(fetchSessionHistory).mockResolvedValueOnce({
      id: 'delivery-times', title: 'Delivery times', messages: [
        { type: 'agent', content: 'Intermediate', timestamp },
        { type: 'tool_call', toolName: 'shell_command', toolArgs: {} },
        { type: 'tool_result', toolName: 'shell_command', toolResult: {} },
        { type: 'agent', content: 'Final', timestamp },
        { type: 'agent', content: 'Missing' },
        { type: 'agent', content: 'Invalid', timestamp: 'invalid' },
      ],
    } as never)
    const view = render(<StudioChat theme={theme} hideSidebar initialSessionId="delivery-times" />)
    const activity = await screen.findByTestId('tool-activity-block')
    fireEvent.click(activity.querySelector('button')!)
    const times = view.container.querySelectorAll('time')
    expect(times).toHaveLength(2)
    for (const time of times) {
      expect(time).toHaveAttribute('datetime', timestamp)
      expect(time).toHaveTextContent(new Date(timestamp).toLocaleString(undefined, { year: 'numeric', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', second: '2-digit' }))
      expect(time.parentElement).toHaveTextContent('Agent')
      expect(time.parentElement).toHaveStyle({ color: 'var(--text-muted)' })
    }
    expect(activity.querySelector('time')).not.toBeNull()
    expect(screen.getByText('Final').closest('[data-message-index]')!.querySelector('time')).not.toBeNull()
    for (const content of ['Missing', 'Invalid']) expect(screen.getByText(content).closest('[data-message-index]')!.querySelector('time')).toBeNull()
    view.unmount()
  })

  it.each(['light', 'dark'])('does not expose chat promotion in %s mode', async theme => {
    const view = render(<StudioChat theme={theme} hideSidebar />)
    expect(screen.queryByRole('button', { name: 'Promote Chat to Bot' })).not.toBeInTheDocument()

    vi.mocked(fetchSessionHistory).mockResolvedValueOnce({
      id: 'promotion-hidden', title: 'Existing chat',
      messages: [{ type: 'user', role: 'user', content: 'Hello' }],
    })
    view.unmount()
    const existing = render(<StudioChat theme={theme} hideSidebar initialSessionId="promotion-hidden" />)
    await waitFor(() => expect(fetchSessionHistory).toHaveBeenCalledWith('promotion-hidden'))
    expect(await screen.findByText('Hello')).toBeVisible()
    expect(screen.queryByRole('button', { name: 'Promote Chat to Bot' })).not.toBeInTheDocument()
    existing.unmount()
  })

  it('preserves a focused unfinished composer draft while an active Chat stream completes', async () => {
    vi.mocked(fetchSessionStatus).mockResolvedValueOnce({ sessionId: 'draft-stream', running: true })
    vi.mocked(fetchSessionHistory).mockResolvedValueOnce({ id: 'draft-stream', title: 'Draft stream', messages: [] })
    const view = render(<StudioChat theme="dark" initialSessionId="draft-stream" hideSidebar />)
    await waitFor(() => expect(connectChatStream).toHaveBeenCalled())
    const stream = vi.mocked(connectChatStream).mock.calls.at(-1)![0]
    const composer = await screen.findByTestId('chat-input')
    expect(composer).not.toBeDisabled()
    composer.focus()
    fireEvent.change(composer, { target: { value: 'Unfinished next instruction' } })
    const sendsBefore = vi.mocked(connectChat).mock.calls.length
    fireEvent.keyDown(composer, { key: 'Enter', code: 'Enter' })
    expect(vi.mocked(connectChat).mock.calls).toHaveLength(sendsBefore)
    await act(async () => { stream.onEvent('text', { text: 'Current turn complete' }); stream.onEvent('done', {}) })
    expect(screen.getByTestId('chat-input')).toBe(composer)
    expect(composer).toHaveFocus()
    expect(composer).toHaveValue('Unfinished next instruction')
    view.unmount()
  })

  it.each(['send', 'reconnect'] as const)('renders mixed public activity through %s', async mode => {
    vi.mocked(connectChatStream).mockClear()
    vi.mocked(fetchSessionStatus).mockResolvedValueOnce({ sessionId: 'mixed', running: mode === 'reconnect' })
    vi.mocked(fetchSessionHistory).mockResolvedValueOnce({ id: 'mixed', title: 'Mixed', messages: [] })
    const onSend = vi.fn()
    const view = render(<StudioChat theme="dark" initialSessionId="mixed" hideSidebar />)
    if (mode === 'send') {
      fireEvent.change(await screen.findByTestId('chat-input'), { target: { value: 'Compare public evidence' } })
      fireEvent.keyDown(screen.getByTestId('chat-input'), { key: 'Enter', code: 'Enter' })
      await waitFor(() => expect(connectChat).toHaveBeenCalled())
    } else {
      await waitFor(() => expect(connectChatStream).toHaveBeenCalled())
    }
    const stream = mode === 'send' ? vi.mocked(connectChat).mock.calls.at(-1)![0] : vi.mocked(connectChatStream).mock.calls.at(-1)![0]
    await act(async () => {
      stream.onEvent('text', { text: 'Mixed public acknowledgement' })
      stream.onEvent('system', { content: 'Public mixed execution boundary' })
      stream.onEvent('tool_call', { id: 'read', name: 'read_file', args: { path: '/workspace/public-receipt.txt' } })
      stream.onEvent('tool_result', { id: 'read', name: 'read_file', result: { content: 'Public receipt' } })
      stream.onEvent('subtask_progress', { event_type: 'delegation_start', batch_id: 'batch', tasks: [{ task_id: 'research', name: 'Mixed research', description: 'Compare evidence' }] })
      stream.onEvent('subtask_progress', { event_type: 'task_start', batch_id: 'batch', task_id: 'research', task_name: 'Mixed research' })
      stream.onEvent('subtask_progress', { event_type: 'task_complete', batch_id: 'batch', task_id: 'research', task_name: 'Mixed research', status: 'success' })
      stream.onEvent('subtask_progress', { event_type: 'plan_snapshot', snapshot: { plan_id: 'plan', goal: 'Mixed verification plan', revision: 1, sequence: 1, document: { lifecycle: 'approved' }, steps: [{ name: 'check', description: 'Verify public receipt', status: 'complete' }] } })
      stream.onEvent('error', { message: 'Public recoverable error' })
      stream.onEvent('text', { text: 'Mixed presentation complete' })
      stream.onEvent('turn_complete', {})
    })
    expect(view.container).toHaveTextContent('Mixed public acknowledgement')
    expect(view.container).toHaveTextContent('Mixed presentation complete')
    expect(screen.getByTestId('tool-activity-block')).toBeVisible()
    expect(screen.getByText('Mixed research')).toBeVisible()
    expect(screen.getByText('Mixed verification plan')).toBeVisible()
    expect(onSend).not.toHaveBeenCalled()
    view.unmount()
  })

  it.each(['send', 'reconnect'] as const)('applies the same ordered presentation events through %s', async mode => {
    vi.mocked(connectChatStream).mockClear()
    vi.mocked(fetchSessionStatus).mockResolvedValueOnce({ sessionId: 'shared-events', running: mode === 'reconnect' })
    vi.mocked(fetchSessionHistory).mockResolvedValueOnce({ id: 'shared-events', title: 'Shared events', messages: [] })
    const view = render(<StudioChat theme="dark" initialSessionId="shared-events" hideSidebar />)
    await waitFor(() => expect(fetchSessionStatus).toHaveBeenCalledWith('shared-events'))
    if (mode === 'send') {
      fireEvent.change(screen.getByTestId('chat-input'), { target: { value: 'Exercise shared events' } })
      fireEvent.keyDown(screen.getByTestId('chat-input'), { key: 'Enter', code: 'Enter' })
      await waitFor(() => expect(connectChat).toHaveBeenCalled())
    } else {
      await waitFor(() => expect(connectChatStream).toHaveBeenCalled())
    }
    const stream = mode === 'send'
      ? vi.mocked(connectChat).mock.calls.at(-1)![0]
      : vi.mocked(connectChatStream).mock.calls.at(-1)![0]
    await act(async () => {
      stream.onEvent('text', { text: 'First ' })
      stream.onEvent('thinking', { text: 'Temporary progress' })
      stream.onEvent('text', { text: 'segment' })
      stream.onEvent('system', { content: 'Shared system boundary' })
      stream.onEvent('flow_output', { content: 'Saved flow output' })
      stream.onEvent('text', { text: 'Final answer' })
      stream.onEvent('done', {})
      stream.onDone?.()
    })
    expect(screen.getAllByTestId('agent-message-bubble').map(node => node.textContent)).toEqual([
      'First segment', 'Saved flow output', 'Final answer',
    ])
    expect(screen.getByText('Shared system boundary')).toBeVisible()
    expect(screen.queryByText('Temporary progress')).not.toBeInTheDocument()
    expect(screen.queryByTestId('thinking-indicator')).not.toBeInTheDocument()
    expect(screen.queryByText(/stopped responding unexpectedly/)).not.toBeInTheDocument()
    view.unmount()
  })

  it('does not pin a model or dispatch a wizard command while replaying', async () => {
    vi.mocked(connectChatStream).mockClear()
    vi.mocked(patchSessionModel).mockClear()
    vi.mocked(fetchSessionStatus).mockResolvedValueOnce({ sessionId: 'replay-only', running: true })
    vi.mocked(fetchSessionHistory).mockResolvedValueOnce({ id: 'replay-only', title: 'Replay only', messages: [] })
    const view = render(<StudioChat theme="dark" initialSessionId="replay-only" hideSidebar />)
    await waitFor(() => expect(connectChatStream).toHaveBeenCalled())
    const stream = vi.mocked(connectChatStream).mock.calls.at(-1)![0]
    await act(async () => {
      stream.onEvent('session', { sessionId: 'replay-only', isNew: true })
      stream.onEvent('tutorial_redirect', { wizard_system_prompt: 'Never execute replayed instructions', hint: 'replayed' })
      stream.onEvent('done', {})
    })
    expect(connectChat).not.toHaveBeenCalled()
    expect(patchSessionModel).not.toHaveBeenCalled()
    view.unmount()
  })

  it('tutorial_redirect pins tutorial tool groups and sends wizard prompt', async () => {
    vi.mocked(connectChat).mockClear()
    const view = render(<StudioChat theme="dark" hideSidebar />)
    fireEvent.change(screen.getByTestId('chat-input'), { target: { value: '/tutorial checkout flow' } })
    fireEvent.keyDown(screen.getByTestId('chat-input'), { key: 'Enter', code: 'Enter' })
    await waitFor(() => expect(connectChat).toHaveBeenCalledTimes(1))
    const first = vi.mocked(connectChat).mock.calls.at(-1)![0]
    expect(first.message).toBe('/tutorial checkout flow')
    await act(async () => {
      first.onEvent('session', { sessionId: 'tutorial-session', isNew: true })
      first.onEvent('tutorial_redirect', {
        hint: 'checkout flow',
        wizard_system_prompt: 'Tutorial wizard prompt',
        wizard_kind: 'tutorial',
        pinned_tool_groups: ['tutorial', 'browser'],
      })
      first.onEvent('done', {})
      first.onDone?.()
    })
    await waitFor(() => expect(connectChat).toHaveBeenCalledTimes(2))
    const kickoff = vi.mocked(connectChat).mock.calls.at(-1)![0]
    expect(kickoff.message).toContain('checkout flow')
    expect(kickoff.message).toContain('tutorial video')
    expect(kickoff.systemContext).toBe('Tutorial wizard prompt')
    expect(kickoff.pinnedToolGroups).toEqual(['tutorial', 'browser'])
    view.unmount()
  })
  const defaultProps = {
    theme: 'dark',
  }

  beforeEach(() => {
    vi.mocked(connectChat).mockClear()
    vi.mocked(connectChatStream).mockClear()
    // Active reconnects bypass history. Clear unconsumed one-shot responses between examples so
    // they cannot select another test's transport or restored transcript.
    vi.mocked(fetchSessionStatus).mockReset().mockResolvedValue({ sessionId: '', running: false })
    vi.mocked(fetchSessionHistory).mockReset().mockResolvedValue({ id: '', title: '', messages: [] })
    vi.mocked(fetchKnowledgeDebug).mockReset().mockResolvedValue({ sessionId: 'sess-debug', invocationId: 'inv-1', knowledge: null, tools: null })
    vi.mocked(fetchCacheDiagnostics).mockClear()
    const storage = new Map<string, string>()
    vi.stubGlobal('localStorage', {
      getItem: (key: string) => storage.get(key) ?? null,
      setItem: (key: string, value: string) => storage.set(key, value),
      removeItem: (key: string) => storage.delete(key),
    })
  })

  it('renders transcript and activity agent replies without a bubble (ChatGPT-style)', async () => {
    vi.mocked(fetchSessionHistory).mockResolvedValue({
      id: 'agent-bubbles', title: 'Agent bubbles', messages: [
        { type: 'agent', content: 'Writing the first section.' },
        { type: 'tool_call', toolName: 'shell_command', toolArgs: { command: 'printf first' } },
        { type: 'tool_result', toolName: 'shell_command', toolResult: { exit_code: 0 } },
        { type: 'agent', content: 'Finished.' },
      ],
    } as never)

    render(<StudioChat {...defaultProps} initialSessionId="agent-bubbles" />)

    const activity = await screen.findByTestId('tool-activity-block')
    fireEvent.click(activity.querySelector('button')!)
    const bubbles = await screen.findAllByTestId('agent-message-bubble')
    expect(bubbles).toHaveLength(2)
    for (const bubble of bubbles) {
      // Only user messages get a bubble; agent replies share one plain treatment.
      expect(bubble).toHaveClass('chat-bubble-agent')
      expect(bubble.getAttribute('style') || '').not.toMatch(/background|border/)
    }
  })

  it('renders the sidebar with Chats title', async () => {
    render(<StudioChat {...defaultProps} />)
    expect(screen.getByText('Chats')).toBeInTheDocument()
    await act(async () => {
      await new Promise(resolve => setTimeout(resolve, 0))
    })
  })

  it('renders the new conversation button', async () => {
    render(<StudioChat {...defaultProps} />)
    // The "+" button for new conversation
    const buttons = screen.getAllByRole('button')
    // At minimum there should be new chat button and collapse toggle
    expect(buttons.length).toBeGreaterThanOrEqual(2)
    await act(async () => {
      await new Promise(resolve => setTimeout(resolve, 0))
    })
  })

  it('renders the message input area', async () => {
    render(<StudioChat {...defaultProps} />)
    const textarea = screen.getByTestId('chat-input')
    expect(textarea).toBeInTheDocument()
    await act(async () => {
      await new Promise(resolve => setTimeout(resolve, 0))
    })
  })

  it('shows the HomePage when there are no messages', async () => {
    render(<StudioChat {...defaultProps} />)
    expect(screen.getByTestId('home-page')).toBeInTheDocument()
    await act(async () => {
      await new Promise(resolve => setTimeout(resolve, 0))
    })
  })

  it('renders the send button', async () => {
    render(<StudioChat {...defaultProps} />)
    // The send button is present in the input area
    const buttons = screen.getAllByRole('button')
    expect(buttons.length).toBeGreaterThan(0)
    await act(async () => {
      await new Promise(resolve => setTimeout(resolve, 0))
    })
  })

  it('renders the search input in sidebar', async () => {
    render(<StudioChat {...defaultProps} />)
    const searchInput = screen.getByPlaceholderText(/search/i)
    expect(searchInput).toBeInTheDocument()
    await act(async () => {
      await new Promise(resolve => setTimeout(resolve, 0))
    })
  })

  it('shows the browser-local Debug toggle only to platform superadmins and sends debug', async () => {
    const storage = new Map<string, string>()
    vi.stubGlobal('localStorage', {
      getItem: (key: string) => storage.get(key) ?? null,
      setItem: (key: string, value: string) => storage.set(key, value),
      removeItem: (key: string) => storage.delete(key),
    })
    const { rerender } = render(<StudioChat {...defaultProps} isPlatformMode platformRole="member" />)
    expect(screen.queryByRole('switch', { name: 'Debug cache diagnostics' })).not.toBeInTheDocument()

    rerender(<StudioChat {...defaultProps} isPlatformMode platformRole="superadmin" />)
    fireEvent.click(screen.getByRole('switch', { name: 'Debug cache diagnostics' }))
    expect(storage.get('astonish-studio-cache-debug')).toBe('true')
    fireEvent.change(screen.getByTestId('chat-input'), { target: { value: 'hello' } })
    fireEvent.keyDown(screen.getByTestId('chat-input'), { key: 'Enter', code: 'Enter' })

    await waitFor(() => expect(connectChat).toHaveBeenCalledWith(expect.objectContaining({ debug: true })))
  })

  it('opens diagnostics inline for an assistant turn', async () => {
    vi.mocked(fetchSessionHistory).mockResolvedValue({
      id: 'sess-debug',
      title: 'Debug',
      messages: [{ role: 'assistant', type: 'agent', content: 'Answer', invocationId: 'inv-1' }],
    })
    vi.mocked(fetchCacheDiagnostics).mockResolvedValue({
      sessionId: 'sess-debug',
      invocationId: 'inv-1',
      rounds: [{
        invocationId: 'inv-1', kind: 'provider', stage: 'provider_dispatch', status: 'succeeded', call: 1, stream: true, provider: 'google', model: 'gemini',
        captureLevel: 'canonical-adk', inputHash: 'request-hash', stablePrefixElements: 3,
        stablePrefixBytes: 512, startedAt: '2026-08-29T00:00:00Z', timeToFirstResponse: 1,
        duration: 2, responseCount: 1, payloadOriginalBytes: 10, payloadCapturedBytes: 10,
        payloadTruncated: false, binaryElisions: 0, payload: { cachedTokens: 120 },
        usage: { reported: true, cacheReported: true, promptTokens: 150, cachedTokens: 120, candidateTokens: 10, thoughtTokens: 0, toolUseTokens: 0, totalTokens: 160 },
      }],
    })

    render(<StudioChat {...defaultProps} initialSessionId="sess-debug" isPlatformMode platformRole="superadmin" />)
    const button = await screen.findByRole('button', { name: 'Turn debug (Memory and Cache) for this assistant turn' })
    fireEvent.click(button)

    // Debug panel now opens with tabs — click the Cache tab to see cache diagnostics
    const cacheTab = await screen.findByRole('button', { name: 'Cache' })
    fireEvent.click(cacheTab)

    expect(await screen.findByText('Provider round 1')).toBeInTheDocument()
    expect(screen.getByText('Provider cache hit')).toBeInTheDocument()
    expect(screen.getByText('3 elements · 512 bytes')).toBeInTheDocument()
    expect(fetchCacheDiagnostics).toHaveBeenCalledWith('sess-debug', 'inv-1')
  })

  it('opens Memory for each live assistant invocation after two sends', async () => {
    localStorage.setItem('astonish-studio-cache-debug', 'true')
    render(<StudioChat {...defaultProps} isPlatformMode platformRole="superadmin" />)
    for (const invocationId of ['live-1', 'live-2']) {
      fireEvent.change(screen.getByTestId('chat-input'), { target: { value: `Question ${invocationId}` } })
      fireEvent.keyDown(screen.getByTestId('chat-input'), { key: 'Enter', code: 'Enter' })
      const options = vi.mocked(connectChat).mock.calls.at(-1)![0]
      expect(options.debug).toBe(true)
      await act(async () => {
        options.onEvent('session', { sessionId: 'live-session', isNew: invocationId === 'live-1' })
        options.onEvent('text', { text: `Answer ${invocationId}`, invocationId })
        options.onEvent('done', { status: 'complete', invocationId })
        options.onDone?.()
      })
    }
    const buttons = screen.getAllByRole('button', { name: 'Turn debug (Memory and Cache) for this assistant turn' })
    expect(buttons).toHaveLength(2)
    fireEvent.click(buttons[0])
    await waitFor(() => expect(fetchKnowledgeDebug).toHaveBeenLastCalledWith('live-session', 'live-1'))
    fireEvent.click(buttons[0])
    fireEvent.click(buttons[1])
    await waitFor(() => expect(fetchKnowledgeDebug).toHaveBeenLastCalledWith('live-session', 'live-2'))
    expect(fetchCacheDiagnostics).not.toHaveBeenCalled()
  })

  it('restores two turns into the default Memory tab with matching invocation while capture is off', async () => {
    vi.mocked(fetchSessionHistory).mockResolvedValue({
      id: 'sess-debug', title: 'Restored', messages: [
        { role: 'user', type: 'user', content: 'First question' },
        { role: 'assistant', type: 'agent', content: 'First answer', invocationId: 'inv-1' },
        { role: 'user', type: 'user', content: 'Second question' },
        { role: 'assistant', type: 'agent', content: 'Second answer', invocationId: 'inv-2' },
      ],
    })
    vi.mocked(fetchKnowledgeDebug).mockImplementation(async (sessionId, invocationId) => ({
      sessionId, invocationId, tools: null,
      knowledge: {
        version: 1, invocation_id: invocationId, dispatched: true, capture_status: 'captured',
        type: 'knowledge', query: '', bm25_query_len: 0, results: [], result_count: 1, estimated_tokens: 10,
        snapshot: { text: `Memory for ${invocationId}\n  exact text`, snippets: [], capture_bytes: 30, original_bytes: 30, truncated: false, redacted: false },
      },
    }))
    render(<StudioChat {...defaultProps} initialSessionId="sess-debug" isPlatformMode platformRole="superadmin" />)
    const buttons = await screen.findAllByRole('button', { name: 'Turn debug (Memory and Cache) for this assistant turn' })
    expect(buttons).toHaveLength(2)
    expect(buttons[0]).toHaveAttribute('title', 'Turn debug (Memory and Cache)')
    expect(screen.getByRole('switch', { name: 'Debug cache diagnostics' })).toHaveAttribute('aria-checked', 'false')
    fireEvent.click(buttons[0])
    expect((await screen.findByTestId('injected-memory-text')).textContent).toBe('Memory for inv-1\n  exact text')
    expect(fetchKnowledgeDebug).toHaveBeenLastCalledWith('sess-debug', 'inv-1')
    expect(fetchCacheDiagnostics).not.toHaveBeenCalled()
    fireEvent.click(buttons[0])
    fireEvent.click(buttons[1])
    expect((await screen.findByTestId('injected-memory-text')).textContent).toBe('Memory for inv-2\n  exact text')
    expect(fetchKnowledgeDebug).toHaveBeenLastCalledWith('sess-debug', 'inv-2')
    expect(fetchCacheDiagnostics).not.toHaveBeenCalled()
  })

  it.each([
    { isPlatformMode: true, platformRole: 'member' },
    { isPlatformMode: false, platformRole: 'superadmin' },
  ])('hides turn inspection outside platform superadmin access: %j', async props => {
    localStorage.setItem('astonish-studio-cache-debug', 'true')
    vi.mocked(fetchSessionHistory).mockResolvedValue({
      id: 'sess-debug', title: 'Restored', messages: [{ role: 'assistant', type: 'agent', content: 'Restricted answer', invocationId: 'inv-1' }],
    })
    render(<StudioChat {...defaultProps} {...props} initialSessionId="sess-debug" />)
    await screen.findByText('Restricted answer')
    expect(screen.queryByRole('button', { name: /Turn debug/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('switch', { name: 'Debug cache diagnostics' })).not.toBeInTheDocument()
    expect(fetchKnowledgeDebug).not.toHaveBeenCalled()
    fireEvent.change(screen.getByTestId('chat-input'), { target: { value: 'hello' } })
    fireEvent.keyDown(screen.getByTestId('chat-input'), { key: 'Enter', code: 'Enter' })
    await waitFor(() => expect(connectChat).toHaveBeenCalledWith(expect.objectContaining({ debug: false })))
  })

  it('sends debug false when the superadmin capture toggle is off', async () => {
    render(<StudioChat {...defaultProps} isPlatformMode platformRole="superadmin" />)
    fireEvent.change(screen.getByTestId('chat-input'), { target: { value: 'hello' } })
    fireEvent.keyDown(screen.getByTestId('chat-input'), { key: 'Enter', code: 'Enter' })
    await waitFor(() => expect(connectChat).toHaveBeenCalledWith(expect.objectContaining({ debug: false })))
  })

  it('retains copy, raw view and invocation debug inside restored activity', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } })
    vi.mocked(fetchSessionHistory).mockResolvedValue({
      id: 'nested-debug', title: 'Nested', messages: [
        { type: 'agent', content: '**Intermediate**', invocationId: 'nested-inv' },
        { type: 'tool_call', toolName: 'read_file', toolArgs: {} },
        { type: 'tool_result', toolName: 'read_file', toolResult: 'ok' },
        { type: 'agent', content: 'Final outside', invocationId: 'final-inv' },
      ],
    } as never)
    render(<StudioChat {...defaultProps} initialSessionId="nested-debug" isPlatformMode platformRole="superadmin" />)
    await screen.findByText('Final outside')
    const block = screen.getByTestId('tool-activity-block')
    fireEvent.click(block.querySelector('button')!)
    fireEvent.click(block.querySelector('[title="Copy"]')!)
    expect(writeText).toHaveBeenCalledWith('**Intermediate**')
    fireEvent.click(block.querySelector('[title="Show raw markdown"]')!)
    expect(block.querySelector('pre')).toHaveTextContent('**Intermediate**')
    fireEvent.click(block.querySelector('[title="Turn debug (Memory and Cache)"]')!)
    await waitFor(() => expect(fetchKnowledgeDebug).toHaveBeenLastCalledWith('nested-debug', 'nested-inv'))
    expect(screen.getByText('Final outside').closest('[data-testid="tool-activity-block"]')).toBeNull()
  })

  it.each(['error', 'eof', 'stop', 'session'] as const)('preserves received text and clears progress on %s', async ending => {
    render(<StudioChat {...defaultProps} />)
    fireEvent.change(screen.getByTestId('chat-input'), { target: { value: 'start' } })
    fireEvent.keyDown(screen.getByTestId('chat-input'), { key: 'Enter', code: 'Enter' })
    const options = vi.mocked(connectChat).mock.calls.at(-1)![0]
    await act(async () => {
      options.onEvent('text', { text: 'Received partial', invocationId: 'partial-inv' })
      options.onEvent('thinking', { text: 'Temporary generation status' })
    })
    expect(screen.getByTestId('thinking-indicator')).toHaveTextContent('Temporary generation status')
    await act(async () => {
      if (ending === 'error') options.onError?.(new Error('Disconnected'))
      if (ending === 'eof') options.onDone?.()
      if (ending === 'stop') fireEvent.click(screen.getByTitle('Stop'))
      if (ending === 'session') options.onEvent('new_session', { sessionId: 'next-session' })
    })
    expect(screen.queryByText('Temporary generation status')).not.toBeInTheDocument()
    if (ending !== 'session') expect(screen.getByText('Received partial')).toBeInTheDocument()
    if (ending === 'stop') {
      await act(async () => { options.onEvent('text', { text: 'Stale text' }); options.onDone?.() })
      expect(screen.queryByText(/Stale text/)).not.toBeInTheDocument()
    }
  })

  describe('chat_question rendering', () => {
    beforeEach(() => {
      vi.mocked(fetchSessionHistory).mockReset()
    })

    it('renders the explanatory assistant message outside tools before a question dialog', async () => {
      vi.mocked(fetchSessionHistory).mockResolvedValue({
        messages: [
          { type: 'tool_call', toolName: 'delegate_tasks', toolArgs: {} },
          { type: 'tool_result', toolName: 'delegate_tasks', toolResult: 'research complete' },
          { type: 'agent', content: 'The treatment uses four acts and an open-ended conclusion.' },
          { type: 'tool_call', toolName: 'ask_user', toolArgs: { question: 'How should we proceed?' } },
          { type: 'tool_result', toolName: 'ask_user', toolResult: { pending: true } },
          {
            type: 'chat_question',
            questionId: 'q-context',
            kind: 'select',
            prompt: 'How should we proceed?',
            options: [{ id: 'build', label: 'Approve and build the script' }],
          },
        ],
      } as never)

      await act(async () => {
        render(<StudioChat {...defaultProps} initialSessionId="sess-context" />)
        await new Promise(resolve => setTimeout(resolve, 0))
      })

      const explanation = screen.getByText('The treatment uses four acts and an open-ended conclusion.')
      expect(explanation.closest('[data-testid="tool-activity-block"]')).toBeNull()
      expect(screen.getByText('How should we proceed?')).toBeVisible()
      expect(screen.getByText('Approve and build the script')).toBeVisible()
      expect(screen.getByTestId('tool-activity-block')).toBeInTheDocument()
    })

    it('renders a yesno chat question with Yes/No controls', async () => {
      vi.mocked(fetchSessionHistory).mockResolvedValue({
        messages: [
          {
            type: 'chat_question',
            questionId: 'q1',
            kind: 'yesno',
            prompt: 'Ship it?',
            options: [],
          },
        ],
      } as never)

      await act(async () => {
        render(<StudioChat {...defaultProps} initialSessionId="sess-1" />)
        await new Promise(resolve => setTimeout(resolve, 0))
      })

      expect(screen.getByText('Ship it?')).toBeInTheDocument()
      expect(screen.getByRole('button', { name: 'Yes' })).toBeInTheDocument()
      expect(screen.getByRole('button', { name: 'No' })).toBeInTheDocument()
    })

    it('renders a select chat question with option tiles', async () => {
      vi.mocked(fetchSessionHistory).mockResolvedValue({
        messages: [
          {
            type: 'chat_question',
            questionId: 'q2',
            kind: 'select',
            prompt: 'Pick a layout',
            options: [
              { id: 'a', label: 'Layout A', description: 'First' },
              { id: 'b', label: 'Layout B' },
            ],
          },
        ],
      } as never)

      await act(async () => {
        render(<StudioChat {...defaultProps} initialSessionId="sess-2" />)
        await new Promise(resolve => setTimeout(resolve, 0))
      })

      expect(screen.getByText('Pick a layout')).toBeInTheDocument()
      expect(screen.getByText('Layout A')).toBeInTheDocument()
      expect(screen.getByText('Layout B')).toBeInTheDocument()
      expect(screen.getAllByRole('radio')).toHaveLength(2)
    })

    it('collapses an answered question to the prompt after reload', async () => {
      vi.mocked(fetchSessionHistory).mockResolvedValue({
        messages: [
          {
            type: 'chat_question',
            questionId: 'q1',
            kind: 'select',
            prompt: "Who's the audience?",
            options: [
              { id: 'exec', label: 'Executives' },
              { id: 'eng', label: 'Engineers' },
            ],
          },
          { type: 'user', content: 'Executives' },
        ],
      } as never)

      await act(async () => {
        render(<StudioChat {...defaultProps} initialSessionId="sess-answered" />)
        await new Promise(resolve => setTimeout(resolve, 0))
      })

      await waitFor(() => {
        expect(screen.getByTestId('ask-user-answered')).toHaveTextContent("Who's the audience?")
      })
      expect(screen.getByText('Executives')).toBeInTheDocument()
      expect(screen.queryByRole('radio')).not.toBeInTheDocument()
      expect(screen.queryByText(/You chose/i)).not.toBeInTheDocument()
    })

    it('keeps a later unanswered question interactive after reload', async () => {
      vi.mocked(fetchSessionHistory).mockResolvedValue({
        messages: [
          {
            type: 'chat_question',
            questionId: 'q1',
            kind: 'select',
            prompt: "Who's the audience?",
            options: [
              { id: 'exec', label: 'Executives' },
              { id: 'eng', label: 'Engineers' },
            ],
          },
          { type: 'user', content: 'Executives' },
          {
            type: 'chat_question',
            questionId: 'q2',
            kind: 'select',
            prompt: 'How long should it be?',
            options: [
              { id: 'short', label: '5–8 slides' },
              { id: 'long', label: '12–15 slides' },
            ],
          },
        ],
      } as never)

      await act(async () => {
        render(<StudioChat {...defaultProps} initialSessionId="sess-mixed" />)
        await new Promise(resolve => setTimeout(resolve, 0))
      })

      await waitFor(() => {
        expect(screen.getByTestId('ask-user-answered')).toHaveTextContent("Who's the audience?")
      })
      expect(screen.getByText('How long should it be?')).toBeInTheDocument()
      expect(screen.getByText('5–8 slides')).toBeInTheDocument()
      expect(screen.getAllByRole('radio')).toHaveLength(2)
      expect(screen.queryByText('Engineers')).not.toBeInTheDocument()
    })
  })
})


describe('StudioChat desktop surface', () => {
  beforeEach(() => {
    vi.mocked(connectChat).mockClear()
    vi.mocked(connectChatStream).mockClear()
    vi.mocked(fetchSessions).mockReset().mockResolvedValue([])
    vi.mocked(fetchSessionStatus).mockReset().mockResolvedValue({ sessionId: '', running: false })
    vi.mocked(fetchSessionHistory).mockReset().mockResolvedValue({ id: '', title: '', messages: [] })
  })

  async function settle() {
    await act(async () => { await new Promise(resolve => setTimeout(resolve, 0)) })
  }

  it('offers only the desktop slash commands', async () => {
    render(<StudioChat theme="dark" hideSidebar surface={StudioChatSurface.Desktop} />)
    await settle()
    fireEvent.change(screen.getByTestId('chat-input'), { target: { value: '/' } })
    for (const cmd of ['/help', '/status', '/new', '/compact', '/distill']) expect(screen.getByText(cmd)).toBeInTheDocument()
    for (const cmd of ['/drill', '/drill-add', '/tutorial', '/tutorial-drill']) expect(screen.queryByText(cmd)).not.toBeInTheDocument()
  })

  it('keeps every slash command on the web', async () => {
    render(<StudioChat theme="dark" hideSidebar />)
    await settle()
    fireEvent.change(screen.getByTestId('chat-input'), { target: { value: '/' } })
    expect(screen.getByText('/tutorial')).toBeInTheDocument()
    expect(screen.queryByText('/tutorial-drill')).not.toBeInTheDocument()
    expect(screen.queryByText('/tutorial-drill-add')).not.toBeInTheDocument()
    expect(screen.queryByText('/drill')).not.toBeInTheDocument()
    expect(screen.queryByText('/drill-add')).not.toBeInTheDocument()
  })

  it('reports streaming and turn done', async () => {
    const streaming = vi.fn()
    const done = vi.fn()
    render(<StudioChat theme="dark" hideSidebar surface={StudioChatSurface.Desktop} onStreamingChange={streaming} onTurnDone={done} />)
    await settle()
    fireEvent.change(screen.getByTestId('chat-input'), { target: { value: 'hello' } })
    fireEvent.keyDown(screen.getByTestId('chat-input'), { key: 'Enter' })
    await waitFor(() => expect(connectChat).toHaveBeenCalled())
    expect(streaming).toHaveBeenLastCalledWith(true)
    const p = vi.mocked(connectChat).mock.calls.at(-1)![0]
    await act(async () => {
      p.onEvent('session', { sessionId: 'n1', isNew: true })
      p.onEvent('text', { text: 'hi' })
      p.onEvent('done', {})
    })
    expect(done).toHaveBeenCalledWith('n1')
    expect(streaming).toHaveBeenLastCalledWith(false)
  })

  it('re-attaches when the selected chat is running', async () => {
    const view = render(<StudioChat theme="dark" hideSidebar surface={StudioChatSurface.Desktop} initialSessionId="a" />)
    await waitFor(() => expect(fetchSessionHistory).toHaveBeenCalledWith('a'))
    vi.mocked(fetchSessionStatus).mockResolvedValue({ sessionId: 'b', running: true })
    view.rerender(<StudioChat theme="dark" hideSidebar surface={StudioChatSurface.Desktop} initialSessionId="b" />)
    await waitFor(() => expect(connectChatStream).toHaveBeenCalledWith(expect.objectContaining({ sessionId: 'b' })))
  })

  it('starts a new chat on newChatSignal', async () => {
    vi.mocked(fetchSessionHistory).mockResolvedValue({ id: 'x', title: 'X', messages: [{ type: 'user', role: 'user', content: 'Earlier' }] } as never)
    const view = render(<StudioChat theme="dark" hideSidebar surface={StudioChatSurface.Desktop} initialSessionId="x" newChatSignal={0} />)
    expect(await screen.findByText('Earlier')).toBeInTheDocument()
    view.rerender(<StudioChat theme="dark" hideSidebar surface={StudioChatSurface.Desktop} initialSessionId="x" newChatSignal={1} />)
    await waitFor(() => expect(screen.queryByText('Earlier')).not.toBeInTheDocument())
    expect(screen.getByTestId('home-page')).toBeInTheDocument()
  })

  it('shows the banner and keeps the text while the composer is disabled', async () => {
    render(<StudioChat theme="dark" hideSidebar surface={StudioChatSurface.Desktop} banner={<div role="status">Signed out</div>} composerDisabled />)
    await settle()
    expect(screen.getByRole('status')).toHaveTextContent('Signed out')
    const input = screen.getByTestId('chat-input') as HTMLTextAreaElement
    fireEvent.change(input, { target: { value: 'keep me' } })
    fireEvent.keyDown(input, { key: 'Enter' })
    await settle()
    expect(connectChat).not.toHaveBeenCalled()
    expect(input.value).toBe('keep me')
  })

  it('tells the host when the session list was reloaded', async () => {
    const changed = vi.fn()
    render(<StudioChat theme="dark" hideSidebar surface={StudioChatSurface.Desktop} onSessionListChanged={changed} />)
    await waitFor(() => expect(changed).toHaveBeenCalled())
  })
})
