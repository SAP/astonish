import { afterEach, describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import BrowserOnlyNotice from '../BrowserOnlyNotice'
import { getCodeHost, resetCodeHost, setCodeHost, WEB_CODE_HOST } from '../codeHost'

describe('codeHost', () => {
  afterEach(() => resetCodeHost())

  it('defaults to the web host with every pane enabled', () => {
    const h = getCodeHost()
    expect(h).toBe(WEB_CODE_HOST)
    expect([h.terminal, h.preview, h.computer, h.credentials]).toEqual([true, true, true, true])
    expect(h.openExternal).toBeUndefined()
    expect(h.browserUrl('/code/s/abc')).toBe(`${window.location.origin}${window.location.pathname}#/code/s/abc`)
  })

  it('setCodeHost overrides fields and keeps the rest of the web default', () => {
    setCodeHost({ terminal: false, credentials: false, browserUrl: r => `https://web.example${r}` })
    const h = getCodeHost()
    expect(h.terminal).toBe(false)
    expect(h.credentials).toBe(false)
    expect(h.preview).toBe(true)
    expect(h.browserUrl('/code')).toBe('https://web.example/code')
    resetCodeHost()
    expect(getCodeHost()).toBe(WEB_CODE_HOST)
  })

  it('the notice links to the browser and uses openExternal when set', async () => {
    const openExternal = vi.fn()
    setCodeHost({ terminal: false, browserUrl: r => `https://web.example/#${r}`, openExternal })
    render(<BrowserOnlyNotice what="the terminal" route="/code/s/s1" />)
    expect(screen.getByText('Open in the browser to use the terminal for now.')).toBeInTheDocument()
    const link = screen.getByRole('link', { name: /Open in browser/ })
    expect(link).toHaveAttribute('href', 'https://web.example/#/code/s/s1')
    await userEvent.click(link)
    expect(openExternal).toHaveBeenCalledWith('https://web.example/#/code/s/s1')
  })

  it('the notice has no link when the browser address is unknown', () => {
    setCodeHost({ browserUrl: () => undefined })
    render(<BrowserOnlyNotice what="the preview" route="/code" />)
    expect(screen.getByText('Open in the browser to use the preview for now.')).toBeInTheDocument()
    expect(screen.queryByRole('link')).toBeNull()
  })
})
