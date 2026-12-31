import { render, screen, waitFor } from '@testing-library/react'
import baseUserEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'

import AccountMenu from '../AccountMenu'
import type { PlatformInfo } from '../localPlatform'

const connected: PlatformInfo = {
  state: 'connected', url: 'https://p.example', email: 'dev@astonish.local', displayName: 'Dev User',
  org: 'Acme', team: 'Core', serverVersion: 'v1.2.3',
}

// Radix leaves pointer-events: none on <body> briefly after a menu or dialog closes.
const userEvent = baseUserEvent.setup({ pointerEventsCheck: 0 })

describe('AccountMenu', () => {
  it('shows the account and its details in the menu', async () => {
    render(<AccountMenu platform={connected} onSignOut={vi.fn()} onReconnect={vi.fn()} />)
    const pill = screen.getByRole('button', { name: 'Account: dev@astonish.local' })
    // Only the initials show in the title bar; the identity is in the menu.
    expect(pill).toHaveTextContent(/^DU$/)
    await userEvent.click(pill)
    const menu = await screen.findByRole('menu')
    expect(menu).toHaveTextContent('Dev User')
    expect(menu).toHaveTextContent('dev@astonish.local')
    expect(menu).toHaveTextContent('Acme / Core')
    expect(menu).toHaveTextContent('p.example · v1.2.3')
    expect(screen.getByRole('menuitem', { name: /Sign out…/ })).toBeInTheDocument()
  })

  it('asks before signing out and shows errors inline', async () => {
    const onSignOut = vi.fn().mockRejectedValueOnce(new Error('revoke failed')).mockResolvedValueOnce(undefined)
    render(<AccountMenu platform={connected} onSignOut={onSignOut} onReconnect={vi.fn()} />)
    await userEvent.click(screen.getByRole('button', { name: 'Account: dev@astonish.local' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: /Sign out…/ }))
    expect(await screen.findByText('Sign out of p.example? Local projects are not affected.')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(onSignOut).not.toHaveBeenCalled()

    await userEvent.click(screen.getByRole('button', { name: 'Account: dev@astonish.local' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: /Sign out…/ }))
    await userEvent.click(await screen.findByRole('button', { name: 'Sign out' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('revoke failed')
    await userEvent.click(screen.getByRole('button', { name: 'Sign out' }))
    await waitFor(() => expect(onSignOut).toHaveBeenCalledTimes(2))
    await waitFor(() => expect(screen.queryByText(/Sign out of p\.example/)).toBeNull())
  })

  it('an expired session shows Sign in again', async () => {
    const onReconnect = vi.fn()
    render(<AccountMenu platform={{ ...connected, state: 'expired' }} onSignOut={vi.fn()} onReconnect={onReconnect} />)
    expect(screen.queryByRole('button', { name: /Account:/ })).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Sign in again' }))
    expect(onReconnect).toHaveBeenCalled()
  })
})
