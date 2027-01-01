import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const notification = vi.hoisted(() => ({
  isPermissionGranted: vi.fn(),
  requestPermission: vi.fn(),
  sendNotification: vi.fn(),
}))
vi.mock('@tauri-apps/plugin-notification', () => notification)
vi.mock('@tauri-apps/plugin-dialog', () => ({ open: vi.fn(), ask: vi.fn() }))
vi.mock('@tauri-apps/api/core', () => ({ invoke: vi.fn() }))
vi.mock('@tauri-apps/api/event', () => ({ listen: vi.fn().mockResolvedValue(() => {}) }))

const wb = vi.hoisted(() => ({ read: vi.fn(), list: vi.fn(), open: vi.fn(), changes: vi.fn() }))
vi.mock('../localWorkbench', async orig => ({
  ...(await orig<typeof import('../localWorkbench')>()),
  localGitSource: () => ({ changes: wb.changes }),
  localFiles: () => ({ list: wb.list, read: wb.read, download: vi.fn() }),
  openInEngine: (...a: unknown[]) => wb.open(...a),
}))

const eng = vi.hoisted(() => ({ getSessionModel: vi.fn(), setSessionModel: vi.fn() }))
vi.mock('../localEngine', async orig => ({
  ...(await orig<typeof import('../localEngine')>()),
  getSessionModel: (...a: unknown[]) => eng.getSessionModel(...a),
  setSessionModel: (...a: unknown[]) => eng.setSessionModel(...a),
}))
const settings = vi.hoisted(() => ({ listProviders: vi.fn(), listProviderModels: vi.fn() }))
vi.mock('../localSettings', async orig => ({
  ...(await orig<typeof import('../localSettings')>()),
  listProviders: (...a: unknown[]) => settings.listProviders(...a),
  listProviderModels: (...a: unknown[]) => settings.listProviderModels(...a),
}))

import type { AgentChatAttachParams, AgentChatTransport } from '@/agents/useAgentChat'
import type { CodeProject } from '@/api/code'
import type { ConnectChatParams } from '@/api/studioChat'
import type { LocalSession, Repository } from '../localEngine'
import LocalSessionView from '../LocalSessionView'
import { READ_ONLY_TEXT } from '../localTransport'
import { resetNotificationPermission } from '../useDesktopLifecycle'
import { AFTER_TURN_TEXT } from '../LocalSessionView'

const repo: Repository = { id: 'r1', name: 'anvil', path: '/src/anvil', branch: 'main', remote: '', isGit: true, missing: false, addedAt: '' }
const sess = (over: Partial<LocalSession> = {}): LocalSession => ({
  id: 's1', title: 'Fix the build', updatedAt: '', messageCount: 0, working: false, readOnly: false, ...over,
})

interface Fake extends AgentChatTransport {
  turns: ConnectChatParams[]
  emit: (type: string, data?: Record<string, unknown>) => void
  done: () => void
}

function fakeTransport(history: Array<Record<string, unknown>> = []): Fake {
  let live: ConnectChatParams | null = null
  const t: Fake = {
    turns: [],
    connect: vi.fn((p: ConnectChatParams) => { t.turns.push(p); live = p; return new AbortController() }),
    attach: vi.fn((p: AgentChatAttachParams) => { p.onDone?.(); return new AbortController() }),
    status: vi.fn().mockResolvedValue({ running: false }),
    stop: vi.fn().mockResolvedValue(undefined),
    history: vi.fn().mockResolvedValue(history),
    emit: (type, data = {}) => act(() => { live?.onEvent(type, data) }),
    done: () => act(() => { live?.onEvent('done', {}); live?.onDone?.() }),
  }
  return t
}

async function send(text: string) {
  await userEvent.type(screen.getByRole('textbox', { name: 'Message Astonish' }), text)
  await userEvent.click(screen.getByRole('button', { name: 'Send' }))
}

beforeEach(() => {
  window.localStorage.clear()
  resetNotificationPermission()
  Object.values(notification).forEach(fn => fn.mockReset())
  notification.isPermissionGranted.mockResolvedValue(true)
  wb.changes.mockReset()
  wb.changes.mockResolvedValue({ repo: true, branch: 'main', changes: [] })
  eng.getSessionModel.mockReset()
  eng.getSessionModel.mockRejectedValue(new Error('no engine'))
  eng.setSessionModel.mockReset()
  settings.listProviders.mockReset()
  settings.listProviders.mockResolvedValue([])
  settings.listProviderModels.mockReset()
  settings.listProviderModels.mockResolvedValue([])
})
afterEach(() => {
  delete (window as unknown as Record<string, unknown>).__TAURI_INTERNALS__
  vi.restoreAllMocks()
})

describe('LocalSessionView', () => {
  it('shows the header, empty text and the local auto-approve hint', async () => {
    render(<LocalSessionView repository={repo} session={sess()} transport={fakeTransport()} />)
    expect(screen.getByText('This Mac · anvil · main')).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Fix the build' })).toBeInTheDocument()
    expect(await screen.findByText('Describe what you want to change in this folder.')).toBeInTheDocument()
    expect(screen.getByTitle('Tools run on this computer with your permissions')).toBeInTheDocument()
  })

  it('live order matches a restore from history, and an approval option is the next turn', async () => {
    const t = fakeTransport()
    const { container, unmount } = render(<LocalSessionView repository={repo} session={sess()} transport={t} />)
    await waitFor(() => expect(t.history).toHaveBeenCalledWith('s1', 'astonish_code'))
    await send('Create hello.txt')
    expect(t.turns[0]).toMatchObject({ sessionId: 's1', message: 'Create hello.txt', autoApprove: false })
    t.emit('text', { text: 'Writing ' })
    t.emit('text', { text: 'the file.' })
    t.emit('tool_call', { name: 'read_file', args: { path: 'a' } })
    t.emit('tool_result', { name: 'read_file', result: { ok: true } })
    t.emit('approval', { tool: 'write_file', options: ['Yes', 'No'] })
    t.done()
    const group = await screen.findByRole('group', { name: 'Tool approval' })
    const live = container.textContent
    expect(live!.indexOf('Create hello.txt')).toBeLessThan(live!.indexOf('Writing the file.'))
    expect(live!.indexOf('Writing the file.')).toBeLessThan(live!.indexOf('write_file'))

    await userEvent.click(within(group).getByRole('button', { name: 'Yes' }))
    expect(t.turns[1]).toMatchObject({ message: 'Yes', autoApprove: false })
    unmount()

    const restored = fakeTransport([
      { type: 'user', content: 'Create hello.txt' },
      { type: 'agent', content: 'Writing the file.' },
      { type: 'tool_call', toolName: 'read_file', toolArgs: { path: 'a' } },
      { type: 'tool_result', toolName: 'read_file', toolResult: { ok: true } },
      { type: 'approval', toolName: 'write_file', options: ['Yes', 'No'] },
    ])
    const again = render(<LocalSessionView repository={repo} session={sess()} transport={restored} />)
    await screen.findByRole('group', { name: 'Tool approval' })
    expect(again.container.textContent).toBe(live)
  })

  it('renders a folder approval with its paths', async () => {
    const t = fakeTransport([{ type: 'approval', toolName: 'read_file', kind: 'folder', paths: ['/etc/hosts'], options: ['Allow once', 'Deny'] }])
    render(<LocalSessionView repository={repo} session={sess()} transport={t} />)
    const group = await screen.findByRole('group', { name: 'Folder access approval' })
    expect(within(group).getByText('Allow access outside the project')).toBeInTheDocument()
    expect(within(group).getByText('/etc/hosts')).toBeInTheDocument()
  })

  it('plan approval sends approvedPlanExecution', async () => {
    const t = fakeTransport([{
      type: 'plan', goal: 'Add index.html',
      steps: [{ name: 'write', description: 'Write index.html', files: [], status: 'pending' }],
    }])
    render(<LocalSessionView repository={repo} session={sess()} transport={t} />)
    // The transcript keeps a summary card; the full plan is in the side panel's Plan tab.
    expect(await screen.findByTestId('code-plan-summary')).toBeInTheDocument()
    const panel = screen.getByRole('complementary', { name: 'Session panel' })
    expect(within(panel).getByTestId('code-plan-pane')).toHaveTextContent('Write index.html')
    await userEvent.click(within(panel).getByRole('button', { name: /Approve plan/ }))
    expect(t.turns[0]).toMatchObject({ approvedPlanExecution: true })
  })

  it('a plan announced live appears in the side panel without leaving the session', async () => {
    window.localStorage.setItem('astonish-desktop-panel-open', '0')
    const t = fakeTransport()
    render(<LocalSessionView repository={repo} session={sess()} transport={t} />)
    await waitFor(() => expect(t.history).toHaveBeenCalled())
    expect(screen.queryByRole('complementary', { name: 'Session panel' })).toBeNull()
    await send('plan it')
    t.emit('plan', {
      status: 'pending',
      snapshot: { plan_id: 'p1', revision: 1, sequence: 1, goal: 'Add index.html', document: { context: 'Why' }, steps: [{ name: 'write', description: 'Write index.html', status: 'pending' }] },
    })
    t.done()
    expect(await screen.findByTestId('code-plan-summary')).toHaveTextContent('Add index.html')
    const panel = await screen.findByRole('complementary', { name: 'Session panel' })
    expect(within(panel).getByTestId('code-plan-pane')).toHaveTextContent('Write index.html')
  })

  it('read-only disables the composer with the lock text', async () => {
    const t = fakeTransport()
    render(<LocalSessionView repository={repo} session={sess({ readOnly: true })} transport={t} />)
    await waitFor(() => expect(t.status).toHaveBeenCalled())
    expect(screen.getByRole('status')).toHaveTextContent(READ_ONLY_TEXT)
    const box = screen.getByRole('textbox', { name: 'Message Astonish' })
    expect(box).toBeDisabled()
    expect(box).toHaveAttribute('placeholder', READ_ONLY_TEXT)
  })

  it('Stop calls the transport stop while a turn runs', async () => {
    const t = fakeTransport()
    render(<LocalSessionView repository={repo} session={sess()} transport={t} />)
    await waitFor(() => expect(t.history).toHaveBeenCalled())
    await send('go')
    await userEvent.click(screen.getByRole('button', { name: /^Stop$/ }))
    await waitFor(() => expect(t.stop).toHaveBeenCalledWith('s1'))
  })

  it('notifies on approval and done while unfocused', async () => {
    ;(window as unknown as Record<string, unknown>).__TAURI_INTERNALS__ = {}
    vi.spyOn(document, 'hasFocus').mockReturnValue(false)
    const t = fakeTransport()
    render(<LocalSessionView repository={repo} session={sess()} transport={t} />)
    await waitFor(() => expect(t.history).toHaveBeenCalled())
    await send('go')
    t.emit('approval', { tool: 'write_file', options: ['Yes'] })
    t.done()
    await waitFor(() => expect(notification.sendNotification).toHaveBeenCalledWith({ title: 'Astonish', body: 'Fix the build: finished' }))
    expect(notification.sendNotification).toHaveBeenCalledWith({ title: 'Astonish', body: 'Fix the build: needs your approval' })
  })

  it('does not notify while focused', async () => {
    ;(window as unknown as Record<string, unknown>).__TAURI_INTERNALS__ = {}
    vi.spyOn(document, 'hasFocus').mockReturnValue(true)
    const t = fakeTransport()
    render(<LocalSessionView repository={repo} session={sess()} transport={t} />)
    await waitFor(() => expect(t.history).toHaveBeenCalled())
    await send('go')
    t.done()
    await new Promise(r => setTimeout(r, 0))
    expect(notification.sendNotification).not.toHaveBeenCalled()
  })

  it('a file the agent mentions opens in the Files tab', async () => {
    wb.list.mockResolvedValue({ path: '', entries: [] })
    wb.read.mockResolvedValue({ content: '- item', truncated: false })
    const t = fakeTransport()
    render(<LocalSessionView repository={repo} session={sess()} transport={t} />)
    await waitFor(() => expect(t.history).toHaveBeenCalled())
    await send('where is it?')
    t.emit('text', { text: 'See `notes/todo.md` and [the guide](/src/anvil/docs/guide.md).' })
    t.done()
    await userEvent.click(await screen.findByRole('button', { name: 'notes/todo.md' }))
    const panel = screen.getByRole('complementary', { name: 'Session panel' })
    expect(within(panel).getByRole('tab', { name: 'Files' })).toHaveAttribute('aria-selected', 'true')
    await waitFor(() => expect(wb.read).toHaveBeenCalledWith('s1', 'notes/todo.md'))
    await userEvent.click(screen.getByRole('link', { name: 'the guide' }))
    await waitFor(() => expect(wb.read).toHaveBeenCalledWith('s1', 'docs/guide.md'))
  })

  it('header opens the session folder in the editor and Finder', async () => {
    wb.open.mockResolvedValue({ opened: 'cursor' })
    render(<LocalSessionView repository={repo} session={sess()} transport={fakeTransport()} />)
    await userEvent.click(screen.getByRole('button', { name: 'Open in editor' }))
    expect(wb.open).toHaveBeenCalledWith('r1', 's1', { target: 'editor' })
    expect(await screen.findByText('Opened in cursor')).toBeInTheDocument()
    wb.open.mockResolvedValue({ opened: 'open' })
    await userEvent.click(screen.getByRole('button', { name: 'Reveal in Finder' }))
    expect(wb.open).toHaveBeenLastCalledWith('r1', 's1', { target: 'finder' })
    expect(await screen.findByText('Opened in Finder')).toBeInTheDocument()
    wb.open.mockRejectedValue(new Error('no editor'))
    await userEvent.click(screen.getByRole('button', { name: 'Open in editor' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('no editor')
  })

  it('a workspace session shows its branch, opens its own checkout and offers Reintegrate', async () => {
    const ws = { id: 'w', path: '/ws/anvil-1', branch: 'astonish/ws-1', sourceBranch: 'main' }
    render(<LocalSessionView repository={repo} session={sess({ workspace: ws })} transport={fakeTransport()} />)
    expect(screen.getByTestId('session-context')).toHaveTextContent('Workspace · astonish/ws-1')
    expect(screen.getByRole('button', { name: /Reintegrate/ })).toBeEnabled()
    const panel = screen.getByRole('complementary', { name: 'Session panel' })
    expect(within(panel).getByText('/ws/anvil-1')).toBeInTheDocument()
  })

  it('Continue in Cloud shows with a matching project, disabled while a turn runs or read-only', async () => {
    const project = { id: 'p1', name: 'rocket', repoOwner: 'acme', repoName: 'anvil', cloneUrl: 'x', status: 'ready' } as CodeProject
    const t = fakeTransport()
    const { unmount } = render(<LocalSessionView repository={repo} session={sess()} transport={t} cloudProject={project} />)
    const btn = screen.getByRole('button', { name: /Continue in Cloud/ })
    expect(btn).toBeEnabled()
    await waitFor(() => expect(t.history).toHaveBeenCalled())
    await send('go')
    await waitFor(() => expect(screen.getByRole('button', { name: /Continue in Cloud/ })).toBeDisabled())
    expect(screen.getByRole('button', { name: /Continue in Cloud/ })).toHaveAttribute('title', AFTER_TURN_TEXT)
    t.done()
    await waitFor(() => expect(screen.getByRole('button', { name: /Continue in Cloud/ })).toBeEnabled())
    await userEvent.click(screen.getByRole('button', { name: /Continue in Cloud/ }))
    expect(await screen.findByRole('dialog')).toHaveTextContent('Continue Fix the build in Code Cloud')
    unmount()
    render(<LocalSessionView repository={repo} session={sess({ readOnly: true })} transport={fakeTransport()} cloudProject={project} />)
    expect(screen.getByRole('button', { name: /Continue in Cloud/ })).toBeDisabled()
  })

  it('no Continue in Cloud without a matching project', () => {
    render(<LocalSessionView repository={repo} session={sess()} transport={fakeTransport()} cloudProject={null} />)
    expect(screen.queryByRole('button', { name: /Continue in Cloud/ })).toBeNull()
  })

  it('the header branch follows a checkout seen after a turn', async () => {
    wb.changes.mockResolvedValue({ repo: true, branch: 'feature/x', changes: [] })
    const t = fakeTransport()
    render(<LocalSessionView repository={repo} session={sess()} transport={t} />)
    expect(screen.getByTestId('session-context')).toHaveTextContent('This Mac · anvil · main')
    await waitFor(() => expect(t.history).toHaveBeenCalled())
    await send('switch branch')
    t.done()
    await waitFor(() => expect(screen.getByTestId('session-context')).toHaveTextContent('This Mac · anvil · feature/x'))
  })

  it('shows the model chip in the composer, disabled while a turn runs, and the permissions shield', async () => {
    const t = fakeTransport()
    render(<LocalSessionView repository={repo} session={sess()} transport={t} />)
    const chip = await screen.findByRole('button', { name: 'Model' })
    expect(chip).toHaveTextContent('Choose a model')
    expect(chip).toBeEnabled()
    expect(screen.getByRole('button', { name: 'Session permissions' })).toBeInTheDocument()
    await send('go')
    await waitFor(() => expect(screen.getByRole('button', { name: 'Model' })).toBeDisabled())
    expect(screen.getByRole('button', { name: 'Model' })).toHaveAttribute('title', AFTER_TURN_TEXT)
    t.done()
    await waitFor(() => expect(screen.getByRole('button', { name: 'Model' })).toBeEnabled())
  })

  it('shows and sets the model of the selected mode for this session only', async () => {
    eng.getSessionModel.mockImplementation(async (_r: string, _s: string, mode?: string) => (
      mode === 'plan'
        ? { provider: 'fake', model: 'fake-plan', configured: true, mode: 'plan' }
        : { provider: 'fake', model: 'fake-normal', configured: true, mode: 'normal' }))
    eng.setSessionModel.mockResolvedValue({ provider: 'fake', model: 'fake-b', configured: true, mode: 'plan' })
    settings.listProviders.mockResolvedValue([{ name: 'fake' }])
    settings.listProviderModels.mockResolvedValue([{ id: 'fake-b' }])
    render(<LocalSessionView repository={repo} session={sess()} transport={fakeTransport()} />)
    await waitFor(() => expect(screen.getByRole('button', { name: 'Model' })).toHaveTextContent('fake-normal'))
    expect(eng.getSessionModel).toHaveBeenCalledWith('r1', 's1', 'normal')
    await userEvent.click(screen.getByRole('radio', { name: /Plan/ }))
    await waitFor(() => expect(screen.getByRole('button', { name: 'Model' })).toHaveTextContent('fake-plan'))
    expect(eng.getSessionModel).toHaveBeenLastCalledWith('r1', 's1', 'plan')
    await userEvent.click(screen.getByRole('button', { name: 'Model' }))
    await userEvent.click(await screen.findByRole('button', { name: /Browse models/ }))
    await userEvent.click((await screen.findAllByText('fake-b'))[0])
    await waitFor(() => expect(eng.setSessionModel).toHaveBeenCalledWith('r1', 's1', 'fake', 'fake-b', 'plan'))
  })
})
