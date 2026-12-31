import { act, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'

// BotsApp is the web's own Bots screen (tested in bots/__tests__); here a
// stub records the props the section passes it.
const view = vi.hoisted(() => ({ props: null as null | Record<string, any>, mounts: 0 }))
vi.mock('@/bots/BotsApp', async () => {
  const React = await import('react')
  function BotsAppStub(props: Record<string, any>) {
    view.props = props
    React.useEffect(() => { view.mounts += 1 }, [])
    return React.createElement('div', { 'data-testid': 'bots-app', 'data-bot': props.botId || '' },
      React.createElement('button', { type: 'button', onClick: () => props.onNavigate('/bots/team/b%201') }, 'Open stub'),
      React.createElement('button', { type: 'button', onClick: () => props.onNavigate('/bots') }, 'Home stub'))
  }
  return { default: BotsAppStub }
})

import BotsSection, { parseBotPath } from '../BotsSection'
import { SCOPE_MISSING_EVENT } from '../studioRouter'
import type { PlatformInfo } from '../localPlatform'

const withBots: PlatformInfo = { state: 'connected', url: 'https://p.example', scopes: ['chat', 'chat:tools', 'apps', 'bots'] }

function renderSection(over: Partial<Parameters<typeof BotsSection>[0]> = {}) {
  const props = {
    theme: 'dark' as const, platform: withBots, host: 'p.example', teamKey: 'core',
    onSignIn: vi.fn(), onScopeMissing: vi.fn(), ...over,
  }
  const r = render(<BotsSection {...props} />)
  return { ...r, props }
}

beforeEach(() => {
  view.props = null
  view.mounts = 0
})

describe('BotsSection', () => {
  it('a sign-in with bots shows the web Bots screen', () => {
    renderSection()
    expect(screen.getByTestId('bots-app')).toBeInTheDocument()
    expect(view.props).toMatchObject({ theme: 'dark', botId: '' })
  })

  it('unknown scopes (an older engine) count as available', () => {
    renderSection({ platform: { state: 'connected', url: 'https://p.example' } })
    expect(screen.getByTestId('bots-app')).toBeInTheDocument()
  })

  it('a sign-in without bots asks for a new sign-in', async () => {
    const { props } = renderSection({ platform: { state: 'connected', scopes: ['chat', 'apps'], offeredScopes: ['chat', 'apps', 'bots'] } })
    expect(screen.getByRole('status')).toHaveTextContent('Bots needs a new sign-in to p.example.')
    expect(screen.queryByTestId('bots-app')).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Sign in again' }))
    expect(props.onSignIn).toHaveBeenCalledTimes(1)
  })

  it('a platform that does not offer bots says so', () => {
    renderSection({ platform: { state: 'connected', scopes: ['chat', 'apps'], offeredScopes: ['chat', 'apps'] } })
    expect(screen.getByRole('status')).toHaveTextContent('p.example does not offer Bots to the desktop app yet.')
    expect(screen.queryByRole('button', { name: 'Sign in again' })).toBeNull()
    expect(screen.queryByTestId('bots-app')).toBeNull()
  })

  it('an expired sign-in shows the expired banner', () => {
    renderSection({ platform: { state: 'expired', url: 'https://p.example' } })
    expect(screen.getByRole('status')).toHaveTextContent('Your session on p.example expired.')
    expect(screen.queryByTestId('bots-app')).toBeNull()
  })

  it('navigation opens a Bot and returns to the home', async () => {
    renderSection()
    await userEvent.click(screen.getByRole('button', { name: 'Open stub' }))
    expect(screen.getByTestId('bots-app')).toHaveAttribute('data-bot', 'b 1')
    await userEvent.click(screen.getByRole('button', { name: 'Home stub' }))
    expect(screen.getByTestId('bots-app')).toHaveAttribute('data-bot', '')
  })

  it('a team change remounts the screen on its home', async () => {
    const { rerender, props } = renderSection()
    await userEvent.click(screen.getByRole('button', { name: 'Open stub' }))
    expect(view.mounts).toBe(1)
    rerender(<BotsSection {...props} teamKey="research" />)
    expect(view.mounts).toBe(2)
    expect(screen.getByTestId('bots-app')).toHaveAttribute('data-bot', '')
  })

  it('a missing bots scope from the gateway asks for a platform re-read; other scopes do not', () => {
    const { props } = renderSection()
    act(() => { window.dispatchEvent(new CustomEvent(SCOPE_MISSING_EVENT, { detail: { scope: 'apps' } })) })
    expect(props.onScopeMissing).not.toHaveBeenCalled()
    act(() => { window.dispatchEvent(new CustomEvent(SCOPE_MISSING_EVENT, { detail: { scope: 'bots' } })) })
    expect(props.onScopeMissing).toHaveBeenCalledTimes(1)
  })
})

describe('parseBotPath', () => {
  it('reads the Bot id of a Bot path', () => {
    expect(parseBotPath('/bots/personal/b1')).toBe('b1')
    expect(parseBotPath('/bots/team/b%2F2')).toBe('b/2')
  })
  it('anything else is the home', () => {
    expect(parseBotPath('/bots')).toBe('')
    expect(parseBotPath('/bots/other/b1')).toBe('')
    expect(parseBotPath('/apps/x')).toBe('')
    expect(parseBotPath('/bots/team/%E0%A4%A')).toBe('')
  })
})
