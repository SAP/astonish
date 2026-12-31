import { act, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'

// AppsView is the web's own Apps screen (tested in components/__tests__);
// here a stub records the props the section passes it.
const view = vi.hoisted(() => ({ props: null as null | Record<string, any>, mounts: 0 }))
vi.mock('@/components/AppsView', async () => {
  const React = await import('react')
  function AppsViewStub(props: Record<string, any>) {
    view.props = props
    React.useEffect(() => { view.mounts += 1 }, [])
    return React.createElement('div', { 'data-testid': 'apps-view', 'data-app': props.appName || '' })
  }
  return { default: AppsViewStub }
})

const api = vi.hoisted(() => ({ publishAppToTeam: vi.fn(), forkAppToPersonal: vi.fn() }))
vi.mock('@/api/apps', () => api)

import AppsSection from '../AppsSection'
import { SCOPE_MISSING_EVENT } from '../studioRouter'
import type { PlatformInfo } from '../localPlatform'

const withApps: PlatformInfo = { state: 'connected', url: 'https://p.example', scopes: ['chat', 'chat:tools', 'apps'] }
const app = { slug: 'tetris', name: 'Tetris', description: '', version: 1, updatedAt: '' } as any

function renderSection(over: Partial<Parameters<typeof AppsSection>[0]> = {}) {
  const props = {
    theme: 'dark', platform: withApps, host: 'p.example', teamKey: 'core',
    onSignIn: vi.fn(), onImproveApp: vi.fn(), onNotice: vi.fn(), onScopeMissing: vi.fn(), ...over,
  }
  const r = render(<AppsSection {...props} />)
  return { ...r, props }
}

beforeEach(() => {
  view.props = null
  view.mounts = 0
  api.publishAppToTeam.mockReset()
  api.forkAppToPersonal.mockReset()
})

describe('AppsSection', () => {
  it('a sign-in with apps shows the web Apps view in platform mode, keyed by team', () => {
    const { rerender, props } = renderSection()
    expect(screen.getByTestId('apps-view')).toBeInTheDocument()
    expect(view.props).toMatchObject({ isPlatformMode: true, theme: 'dark', appName: '' })
    expect(view.mounts).toBe(1)
    rerender(<AppsSection {...props} teamKey="research" />)
    expect(view.mounts).toBe(2)
  })

  it('navigation is local: /apps/<slug> opens the app, /apps returns to the list', () => {
    renderSection()
    act(() => { view.props!.onNavigate('/apps/my%20app') })
    expect(screen.getByTestId('apps-view')).toHaveAttribute('data-app', 'my app')
    act(() => { view.props!.onNavigate('/apps') })
    expect(screen.getByTestId('apps-view')).toHaveAttribute('data-app', '')
  })

  it('passes Improve with AI through', () => {
    const { props } = renderSection()
    view.props!.onImproveApp('I want to improve this app.', 'ctx')
    expect(props.onImproveApp).toHaveBeenCalledWith('I want to improve this app.', 'ctx')
  })

  it('a sign-in without apps shows Sign in again and no list', async () => {
    const { props } = renderSection({ platform: { ...withApps, scopes: ['chat'], offeredScopes: ['chat', 'apps'] } })
    expect(screen.queryByTestId('apps-view')).toBeNull()
    expect(screen.getByRole('status')).toHaveTextContent('Apps needs a new sign-in to p.example.')
    await userEvent.click(screen.getByRole('button', { name: 'Sign in again' }))
    expect(props.onSignIn).toHaveBeenCalled()
  })

  it('a platform that does not offer apps says so, with no button', () => {
    renderSection({ platform: { ...withApps, scopes: ['chat'], offeredScopes: ['chat', 'chat:tools'] } })
    expect(screen.queryByTestId('apps-view')).toBeNull()
    expect(screen.getByRole('status')).toHaveTextContent('p.example does not offer Apps to the desktop app yet.')
    expect(screen.queryByRole('button')).toBeNull()
  })

  it('an expired sign-in shows the expired banner', async () => {
    const { props } = renderSection({ platform: { ...withApps, state: 'expired' } })
    expect(screen.queryByTestId('apps-view')).toBeNull()
    expect(screen.getByRole('status')).toHaveTextContent('Your session on p.example expired.')
    await userEvent.click(screen.getByRole('button', { name: 'Sign in again' }))
    expect(props.onSignIn).toHaveBeenCalled()
  })

  it('publish shows a notice and refreshes the list; a failure shows the error', async () => {
    const updated = vi.fn()
    window.addEventListener('astonish:apps-updated', updated)
    const { props } = renderSection()
    api.publishAppToTeam.mockResolvedValueOnce({ slug: 'tetris' })
    act(() => { view.props!.onPublishApp(app) })
    await waitFor(() => expect(props.onNotice).toHaveBeenCalledWith('App "Tetris" published to team'))
    expect(api.publishAppToTeam).toHaveBeenCalledWith('tetris')
    expect(updated).toHaveBeenCalledTimes(1)
    api.publishAppToTeam.mockRejectedValueOnce(new Error('no team'))
    act(() => { view.props!.onPublishApp(app) })
    await waitFor(() => expect(props.onNotice).toHaveBeenCalledWith('Failed to publish app: no team'))
    window.removeEventListener('astonish:apps-updated', updated)
  })

  it('fork shows a notice; a failure shows the error', async () => {
    const { props } = renderSection()
    api.forkAppToPersonal.mockResolvedValueOnce({ slug: 'tetris' })
    act(() => { view.props!.onForkApp(app) })
    await waitFor(() => expect(props.onNotice).toHaveBeenCalledWith('App "Tetris" forked to personal'))
    api.forkAppToPersonal.mockRejectedValueOnce(new Error('boom'))
    act(() => { view.props!.onForkApp(app) })
    await waitFor(() => expect(props.onNotice).toHaveBeenCalledWith('Failed to fork app: boom'))
  })

  it('a missing-scope answer from the gateway asks for a platform re-read', () => {
    const { props } = renderSection()
    act(() => { window.dispatchEvent(new CustomEvent(SCOPE_MISSING_EVENT, { detail: { scope: 'apps' } })) })
    expect(props.onScopeMissing).toHaveBeenCalledTimes(1)
    // Another scope (Bots) is not an Apps concern.
    act(() => { window.dispatchEvent(new CustomEvent(SCOPE_MISSING_EVENT, { detail: { scope: 'bots' } })) })
    expect(props.onScopeMissing).toHaveBeenCalledTimes(1)
  })
})
