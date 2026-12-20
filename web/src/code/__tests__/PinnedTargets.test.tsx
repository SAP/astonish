import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

const runMakeTarget = vi.fn()
vi.mock('@/api/code', async (orig) => ({
  ...(await orig<typeof import('@/api/code')>()),
  runMakeTarget: (...a: unknown[]) => runMakeTarget(...a),
}))

import PinnedTargets from '../PinnedTargets'

describe('PinnedTargets', () => {
  beforeEach(() => { runMakeTarget.mockReset() })

  it('is hidden without pins', () => {
    const { container } = render(<PinnedTargets sessionId="s1" pinned={[]} />)
    expect(container).toBeEmptyDOMElement()
  })

  it('runs a pinned target', async () => {
    runMakeTarget.mockResolvedValue({ name: 'mk-daemon', status: 'running' })
    const onRan = vi.fn()
    render(<PinnedTargets sessionId="s1" pinned={['daemon']} onRan={onRan} />)
    await userEvent.click(screen.getByRole('button', { name: 'Run daemon' }))
    expect(runMakeTarget).toHaveBeenCalledWith('s1', 'daemon')
    expect(await screen.findByText('started')).toBeInTheDocument()
    expect(onRan).toHaveBeenCalledWith('daemon')
  })

  it('shows an error marker with the message as title', async () => {
    runMakeTarget.mockRejectedValue(new Error('No Makefile'))
    render(<PinnedTargets sessionId="s1" pinned={['daemon']} />)
    await userEvent.click(screen.getByRole('button', { name: 'Run daemon' }))
    expect(await screen.findByTestId('pinned-error-daemon')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Run daemon/ })).toHaveAttribute('title', 'No Makefile')
  })

  it('shows one control for many pins: the button runs the selected one, the menu lists all', async () => {
    runMakeTarget.mockResolvedValue({ name: 'mk-x', status: 'running' })
    window.localStorage.clear()
    render(<PinnedTargets sessionId="s1" projectId="p1" pinned={['a', 'b', 'c', 'd', 'e', 'f']} />)
    expect(screen.getByRole('button', { name: 'Run a' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Run e' })).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Pinned targets' }))
    const items = await screen.findAllByRole('menuitem')
    expect(items.map(i => i.textContent)).toEqual(expect.arrayContaining([expect.stringContaining('f')]))
    expect(items).toHaveLength(6)
    await userEvent.click(screen.getByRole('menuitem', { name: 'Run e from menu' }))
    expect(runMakeTarget).toHaveBeenCalledWith('s1', 'e')
    // The chosen target becomes the button's target (remembered per project).
    expect(await screen.findByRole('button', { name: 'Run e' })).toBeInTheDocument()
    expect(window.localStorage.getItem('astonish-code-pinned-target:p1')).toBe('e')
  })

  it('has no menu for a single pin', () => {
    render(<PinnedTargets sessionId="s1" pinned={['daemon']} />)
    expect(screen.queryByRole('button', { name: 'Pinned targets' })).toBeNull()
  })

  it('is disabled while the session is not running', () => {
    render(<PinnedTargets sessionId="s1" pinned={['daemon']} disabled />)
    expect(screen.getByRole('button', { name: 'Run daemon' })).toBeDisabled()
  })
})
