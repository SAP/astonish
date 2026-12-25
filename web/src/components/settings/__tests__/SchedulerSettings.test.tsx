import { render, screen, within } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import SchedulerSettings from '../SchedulerSettings'
import { teamFetch } from '@/api/teamContext'
vi.mock('@/api/teamContext', () => ({ teamFetch: vi.fn() }))
it('makes Bot routine jobs navigation-only while preserving ordinary job controls', async () => {
  vi.mocked(teamFetch).mockResolvedValue(new Response(JSON.stringify({ jobs: [
    { id: 'managed', name: 'Bot morning', scope: 'personal', mode: 'bot_routine', payload: { bot_id: 'bot-id' } },
    { id: 'ordinary', name: 'Ordinary', scope: 'personal', mode: 'adaptive' },
  ] })))
  render(<SchedulerSettings config={{ enabled: true }} />)
  const card = await screen.findByRole('article', { name: 'Bot routine' })
  expect(within(card).getByRole('link', { name: 'Manage in Bots' })).toHaveAttribute('href', '#/bots')
  expect(within(card).queryByRole('button')).not.toBeInTheDocument()
  expect(screen.getByTitle('Run now')).toBeInTheDocument()
})
