import { useState } from 'react'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'

import TitleBar from '../TitleBar'
import type { PlatformInfo } from '../localPlatform'

const connected: PlatformInfo = {
  state: 'connected', url: 'https://p.example', email: 'dev@astonish.local', displayName: 'Dev User',
  org: 'Acme', team: 'Core', serverVersion: 'v1.2.3',
}

function Harness() {
  const [platform, setPlatform] = useState<PlatformInfo>(connected)
  return (
    <>
      <TitleBar platform={platform} onSignOut={async () => { setPlatform({ state: 'disconnected' }) }} />
      <button type="button">Local button</button>
    </>
  )
}

describe('TitleBar handlers', () => {
  it('shows no account menu without onSignOut', () => {
    render(<TitleBar platform={connected} />)
    expect(screen.queryByRole('button', { name: /Account:/ })).toBeNull()
  })

  it('Sign in again falls back to onConnect and is disabled without either', async () => {
    const expired: PlatformInfo = { ...connected, state: 'expired' }
    const onConnect = vi.fn()
    const { unmount } = render(<TitleBar platform={expired} onSignOut={async () => {}} onConnect={onConnect} />)
    await userEvent.click(screen.getByRole('button', { name: /Sign in again/ }))
    expect(onConnect).toHaveBeenCalled()
    unmount()
    render(<TitleBar platform={expired} onSignOut={async () => {}} />)
    expect(screen.getByRole('button', { name: /Sign in again/ })).toBeDisabled()
  })
})

describe('TitleBar sign out', () => {
  // Regression: signing out swapped the account pill for Connect while the
  // Radix confirm dialog (opened from the dropdown) was still open, leaving
  // pointer-events: none on <body>, so nothing in the app could be clicked.
  it('leaves the app clickable after signing out', async () => {
    // Real pointer-events checks: a stuck body would make these clicks throw.
    const user = userEvent.setup()
    render(<Harness />)
    await user.click(screen.getByRole('button', { name: 'Account: dev@astonish.local' }))
    await user.click(await screen.findByRole('menuitem', { name: /Sign out…/ }))
    await user.click(await screen.findByRole('button', { name: 'Sign out' }))

    const connect = await screen.findByRole('button', { name: 'Connect to a platform' })
    await waitFor(() => expect(document.body.style.pointerEvents).not.toBe('none'))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    await user.click(screen.getByRole('button', { name: 'Local button' }))
    await user.click(connect)
  })
})

describe('TitleBar sections', () => {
  it('shows the section tabs when there is more than one, and switches', async () => {
    const { APP_SECTIONS, AppSection } = await import('../appSections')
    const onSectionChange = vi.fn()
    const { rerender } = render(<TitleBar sections={[APP_SECTIONS[0]]} section={AppSection.Code} />)
    expect(screen.queryByRole('navigation', { name: 'Sections' })).toBeNull()
    rerender(<TitleBar sections={[...APP_SECTIONS]} section={AppSection.Code} onSectionChange={onSectionChange} busySection={AppSection.Chat} />)
    const nav = screen.getByRole('navigation', { name: 'Sections' })
    expect(nav).toHaveTextContent('Code')
    expect(screen.getByRole('button', { name: 'Code' })).toHaveAttribute('aria-current', 'page')
    expect(screen.getByRole('button', { name: /Chat/ })).toHaveAttribute('title', 'Chat (⌘2)')
    expect(within(nav).getByRole('button', { name: 'Apps' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Apps' })).toHaveAttribute('title', 'Apps (⌘3)')
    expect(within(nav).getByRole('button', { name: 'Bots' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Bots' })).toHaveAttribute('title', 'Bots (⌘4)')
    // The dot is decorative; the tab's name says it works.
    expect(screen.getByRole('button', { name: 'Chat, working' })).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /Chat/ }))
    expect(onSectionChange).toHaveBeenCalledWith(AppSection.Chat)
  })
})
