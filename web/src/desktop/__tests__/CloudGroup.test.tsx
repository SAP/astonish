import { describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import type { CodeProject, CodeSession } from '@/api/code'
import type { CodeCloudData } from '@/code/useCodeCloud'
import CloudGroup, { type CloudGroupProps } from '../CloudGroup'
import { CloudAccess, CloudView, cloudAccessOf, cloudSelectionFromPath, filterCloud, parseCloudSelection } from '../cloudSelection'

const now = new Date().toISOString()
const session = (id: string, over: Partial<CodeSession> = {}): CodeSession => ({
  id, title: `Session ${id}`, status: 'running', updatedAt: now, createdAt: now, ...over,
} as CodeSession)
const project = (id: string, name: string, over: Partial<CodeProject> = {}): CodeProject => ({
  id, name, status: 'ready', currentEnv: 1, cloneUrl: '', ...over,
} as CodeProject)

function data(over: Partial<CodeCloudData> = {}): CodeCloudData {
  return {
    sessions: [], projects: [], projectsLoading: false, loading: false, listError: null, startError: null, starting: false,
    dismissStartError: vi.fn(), start: vi.fn(), newProjectSession: vi.fn(), refresh: vi.fn(), refreshAll: vi.fn(),
    refreshProjects: vi.fn(), retryList: vi.fn(), missing: false, lookupError: null, retryLookup: vi.fn(), ...over,
  }
}

function renderGroup(over: Partial<CloudGroupProps> = {}) {
  const props: CloudGroupProps = {
    access: CloudAccess.Available, host: 'p.example', query: '', data: data(), selection: null, collapsed: false,
    onToggle: vi.fn(), onSelect: vi.fn(), onNewProjectSession: vi.fn(), onSignIn: vi.fn(), onConnect: vi.fn(), ...over,
  }
  const utils = render(<CloudGroup {...props} />)
  return { ...utils, props }
}

describe('CloudGroup access states', () => {
  it('signed out offers sign-in', async () => {
    const { props } = renderGroup({ access: CloudAccess.SignedOut })
    await userEvent.click(screen.getByRole('button', { name: 'Sign in to use Code Cloud' }))
    expect(props.onConnect).toHaveBeenCalled()
    expect(screen.queryByRole('button', { name: 'New in Cloud' })).toBeNull()
  })
  it('expired asks to sign in again to the host', async () => {
    const { props } = renderGroup({ access: CloudAccess.Expired })
    await userEvent.click(screen.getByRole('button', { name: 'Sign in again to p.example' }))
    expect(props.onSignIn).toHaveBeenCalled()
  })
  it('a sign-in without code asks to sign in again', async () => {
    const { props } = renderGroup({ access: CloudAccess.SignInAgain })
    expect(screen.getByText('Sign in again to use Code Cloud')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Sign in again' }))
    expect(props.onSignIn).toHaveBeenCalled()
  })
  it('a platform without code says so', () => {
    renderGroup({ access: CloudAccess.NotOffered })
    expect(screen.getByText('p.example does not offer Code Cloud to the desktop app yet')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'New in Cloud' })).toBeNull()
  })
})

describe('CloudGroup lists', () => {
  it('nests sessions under projects and lists the others', () => {
    renderGroup({ data: data({
      projects: [project('p1', 'rocket'), project('p2', 'empty')],
      sessions: [session('a', { projectId: 'p1' }), session('b'), session('c', { projectId: 'gone' })],
    }) })
    const nested = screen.getByRole('list', { name: 'rocket sessions' })
    expect(within(nested).getByRole('button', { name: /^session Session a/ })).toBeInTheDocument()
    expect(screen.queryByRole('list', { name: 'empty sessions' })).toBeNull()
    const other = screen.getByRole('list', { name: 'Other cloud sessions' })
    expect(within(other).getAllByRole('button').map(b => b.getAttribute('aria-label'))).toEqual(['session Session b running', 'session Session c running'])
    expect(screen.getByText('Other sessions')).toBeInTheDocument()
  })
  it('shows the loading, empty and error states; Retry reloads', async () => {
    const { rerender, props } = renderGroup({ data: data({ loading: true, projectsLoading: true }) })
    expect(screen.getByTestId('cloud-projects-loading')).toBeInTheDocument()
    expect(screen.getByTestId('cloud-sessions-loading')).toBeInTheDocument()
    rerender(<CloudGroup {...props} data={data()} />)
    expect(screen.getByText('No projects yet — publish a session or import a repository.')).toBeInTheDocument()
    expect(screen.getByText('No sessions yet')).toBeInTheDocument()
    const d = data({ listError: 'boom' })
    rerender(<CloudGroup {...props} data={d} />)
    expect(screen.getByText("Couldn't load sessions.")).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(d.retryList).toHaveBeenCalled()
  })
  it('search filters project names and session titles, case-insensitive', () => {
    const d = data({
      projects: [project('p1', 'Rocket'), project('p2', 'Forge')],
      sessions: [session('a', { projectId: 'p1', title: 'Launch' }), session('b', { projectId: 'p2', title: 'Fix BUILD' }), session('c', { title: 'Docs' })],
    })
    const { rerender, props } = renderGroup({ data: d, query: 'rock' })
    expect(screen.getByRole('button', { name: /^project Rocket/ })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /^session Launch/ })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /^project Forge/ })).toBeNull()
    expect(screen.queryByRole('button', { name: /^session Docs/ })).toBeNull()
    rerender(<CloudGroup {...props} query="build" />)
    expect(screen.getByRole('button', { name: /^project Forge/ })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /^project Rocket/ })).toBeNull()
    rerender(<CloudGroup {...props} query="DOCS" />)
    expect(screen.getByRole('button', { name: /^session Docs/ })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /^project/ })).toBeNull()
  })
  it('clicking rows selects the project or session; the active row is marked', async () => {
    const d = data({ projects: [project('p1', 'rocket')], sessions: [session('a', { projectId: 'p1' })] })
    const { props, rerender } = renderGroup({ data: d })
    await userEvent.click(screen.getByRole('button', { name: /^project rocket/ }))
    expect(props.onSelect).toHaveBeenCalledWith({ view: CloudView.Project, id: 'p1' })
    await userEvent.click(screen.getByRole('button', { name: /^session Session a/ }))
    expect(props.onSelect).toHaveBeenCalledWith({ view: CloudView.Session, id: 'a' })
    rerender(<CloudGroup {...props} selection={{ view: CloudView.Session, id: 'a' }} />)
    expect(screen.getByRole('button', { name: /^session Session a/ })).toHaveAttribute('aria-current', 'page')
    expect(screen.getByRole('button', { name: /^project rocket/ })).not.toHaveAttribute('aria-current')
    rerender(<CloudGroup {...props} selection={{ view: CloudView.Project, id: 'p1' }} />)
    expect(screen.getByRole('button', { name: /^project rocket/ })).toHaveAttribute('aria-current', 'page')
  })
  it('the project + starts a session, follows the web rule, and spins while pending', async () => {
    const { props, rerender } = renderGroup({ data: data({ projects: [project('p1', 'rocket'), project('p2', 'draft', { currentEnv: 0 })] }) })
    const plus = screen.getByRole('button', { name: 'New session in rocket' })
    expect(plus).toHaveAttribute('title', 'New session in rocket')
    await userEvent.click(plus)
    expect(props.onNewProjectSession).toHaveBeenCalledWith('p1')
    const blocked = screen.getByRole('button', { name: 'New session in draft' })
    expect(blocked).toBeDisabled()
    expect(blocked).toHaveAttribute('title', 'Available once the repository is created')
    rerender(<CloudGroup {...props} data={data({ projects: [project('p1', 'rocket')], sessions: [session('pending-1', { projectId: 'p1' })] })} />)
    const busy = screen.getByRole('button', { name: 'New session in rocket' })
    expect(busy).toBeDisabled()
    expect(busy).toHaveAttribute('title', 'Starting a session…')
  })
  it('the + menu opens New session, Import repository and Process Studio', async () => {
    const { props } = renderGroup()
    for (const [item, view] of [['New session', CloudView.Home], ['Import repository', CloudView.Import], ['Process Studio', CloudView.Processes]] as const) {
      await userEvent.click(screen.getByRole('button', { name: 'New in Cloud' }))
      await userEvent.click(await screen.findByRole('menuitem', { name: item }))
      expect(props.onSelect).toHaveBeenLastCalledWith({ view })
    }
  })
  it('collapses from its header', async () => {
    const { props, rerender } = renderGroup({ data: data({ sessions: [session('a')] }) })
    const header = screen.getByRole('button', { name: 'Cloud group' })
    expect(header).toHaveAttribute('aria-expanded', 'true')
    await userEvent.click(header)
    expect(props.onToggle).toHaveBeenCalled()
    rerender(<CloudGroup {...props} collapsed />)
    expect(screen.getByRole('button', { name: 'Cloud group' })).toHaveAttribute('aria-expanded', 'false')
    expect(screen.queryByRole('button', { name: /^session Session a/ })).toBeNull()
  })
})

describe('cloudSelection', () => {
  it('maps web Code routes to selections and ignores others', () => {
    expect(cloudSelectionFromPath('/code/s/abc')).toEqual({ view: 'session', id: 'abc' })
    expect(cloudSelectionFromPath('#/code/p/p1')).toEqual({ view: 'project', id: 'p1' })
    expect(cloudSelectionFromPath('/code/import')).toEqual({ view: 'import' })
    expect(cloudSelectionFromPath('/code/processes')).toEqual({ view: 'processes' })
    expect(cloudSelectionFromPath('/code/processes/x')).toEqual({ view: 'processes', subKey: 'x' })
    expect(cloudSelectionFromPath('/code')).toEqual({ view: 'home' })
    expect(cloudSelectionFromPath('/chat/x')).toBeNull()
  })
  it('parses a stored selection, refusing bad ones', () => {
    expect(parseCloudSelection(JSON.stringify({ view: 'session', id: 's' }))).toEqual({ view: 'session', id: 's' })
    expect(parseCloudSelection(JSON.stringify({ view: 'session' }))).toBeNull()
    expect(parseCloudSelection(JSON.stringify({ view: 'nope' }))).toBeNull()
    expect(parseCloudSelection('{')).toBeNull()
    expect(parseCloudSelection(null)).toBeNull()
  })
  it('access follows the platform state and the code scope', () => {
    expect(cloudAccessOf(null)).toBe(CloudAccess.SignedOut)
    expect(cloudAccessOf({ state: 'disconnected' })).toBe(CloudAccess.SignedOut)
    expect(cloudAccessOf({ state: 'expired' })).toBe(CloudAccess.Expired)
    expect(cloudAccessOf({ state: 'connected', scopes: ['chat', 'code'] })).toBe(CloudAccess.Available)
    expect(cloudAccessOf({ state: 'connected', scopes: ['chat'], offeredScopes: ['chat', 'code'] })).toBe(CloudAccess.SignInAgain)
    expect(cloudAccessOf({ state: 'connected', scopes: ['chat'], offeredScopes: ['chat'] })).toBe(CloudAccess.NotOffered)
  })
  it('filterCloud keeps unknown-project sessions with the others', () => {
    const out = filterCloud([project('p1', 'a')], [session('x', { projectId: 'zz' })], '')
    expect(out.other.map(s => s.id)).toEqual(['x'])
  })
})
