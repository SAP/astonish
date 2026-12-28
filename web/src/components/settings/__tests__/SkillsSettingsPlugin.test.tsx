import { render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import SkillsSettings from '../SkillsSettings'

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

describe('SkillsSettings plugin skills', () => {
  const originalFetch = globalThis.fetch
  let calls: string[] = []

  beforeEach(() => {
    calls = []
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
      calls.push(url)
      if (url.startsWith('/api/skills?') || url === '/api/skills') {
        return json({
          skills: [
            { name: 'my-skill', description: 'Mine', source: 'custom', eligible: true, editable: true },
            { name: 'figma:design-review', description: 'Review designs', source: 'plugin', scope: 'plugin', eligible: true, editable: false },
          ],
          is_team_admin: false,
          is_org_admin: false,
        })
      }
      if (url.includes('/content')) {
        return json({ name: 'figma:design-review', content: 'Body', raw_file: '---\nname: design-review\n---\nBody', editable: false, source: 'plugin', scope: 'plugin' })
      }
      if (url.includes('/files')) return json({ files: [] })
      return json({})
    }) as typeof fetch
  })

  afterEach(() => {
    globalThis.fetch = originalFetch
  })

  it('does not list plugin skills (they are shown in the plugin detail panel)', async () => {
    render(<SkillsSettings config={{}} />)
    await waitFor(() => expect(screen.getByText('my-skill')).toBeInTheDocument())
    expect(screen.queryByText('figma:design-review')).toBeNull()
    expect(screen.queryByText('From plugins')).toBeNull()
    expect(screen.queryByTestId('skill-plugin-badge')).toBeNull()
    // The user's own skill keeps its edit controls.
    const mine = screen.getByText('my-skill').closest('.group') as HTMLElement
    expect(within(mine).getByTitle('Edit')).toBeInTheDocument()
  })
})
