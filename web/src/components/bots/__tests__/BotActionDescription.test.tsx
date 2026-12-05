import { expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { BotReviewCard } from '../BotReviewCard'
import { type Bot, type BotApproval } from '@/api/bots'

const bot = { id: 'bot', scope: 'personal', status: 'active', version: 1 } as Bot
const approval: BotApproval = { id: 'a', run_id: 'r', version: 1, action_digest: 'digest', action: {}, status: 'pending', expires_at: '2099-01-01' }

it.each(['pending', 'approved', 'consumed'] as const)('describes skill loading without default JSON in %s', status => {
  render(<BotReviewCard bot={bot} approval={{ ...approval, status, action: { tool: 'skill_lookup', effect: 'unknown', arguments: { name: 'verify-live-with-drill' } } }} readOnly={status === 'consumed'} onChange={vi.fn()} />)
  expect(screen.getByText('Load skill verify-live-with-drill')).toBeVisible()
  const technical = screen.getByLabelText('Captured action details')
  expect(technical).not.toBeVisible()
  expect(screen.getByText('Technical details').closest('details')).not.toHaveAttribute('open')
  expect(screen.getByRole('article')).not.toHaveTextContent(/dangerous|unsafe/i)
  fireEvent.click(screen.getByText('Technical details'))
  // jsdom does not implement the native details click toggle; browser proof covers it.
  expect(technical).toHaveTextContent('verify-live-with-drill')
})

it('describes exact browser dimensions from encoded arguments', () => {
  render(<BotReviewCard bot={bot} approval={{ ...approval, action: { tool: 'browser_resize', arguments: '{"width":1440,"height":900}' } }} readOnly onChange={vi.fn()} />)
  expect(screen.getByText('Resize browser to 1440 × 900')).toBeVisible()
})

it('gives unknown tools readable bounded labels and preserves exact sanitized technical details', () => {
  const long = 'a'.repeat(400)
  render(<BotReviewCard bot={bot} approval={{ ...approval, action: { tool: 'future_tool', effect: 'unknown', arguments: { target_path: '/tmp/report.txt', message: long, nested: { safe: 'retained', password: 'hide-me' }, api_token: 'hide-token' }, checkpoint: 'hide-checkpoint' } }} readOnly onChange={vi.fn()} />)
  expect(screen.getByText('Run future tool')).toBeVisible()
  const friendly = screen.getByLabelText('Action description')
  expect(friendly).toHaveTextContent('Target path')
  expect(friendly).toHaveTextContent('/tmp/report.txt')
  expect(friendly).toHaveTextContent('Nested · Safe')
  expect(friendly).not.toHaveTextContent(long)
  expect(screen.getByLabelText('Captured action details')).toHaveTextContent(long)
  expect(screen.getByRole('article')).not.toHaveTextContent(/hide-me|hide-token|hide-checkpoint|dangerous|unsafe/i)
})

it('redacts private fields inside encoded arguments before either presentation', () => {
  render(<BotReviewCard bot={bot} approval={{ ...approval, action: { tool: 'skill_lookup', arguments: JSON.stringify({ name: 'verify-live-with-drill', password: 'secret-pass', nested: { checkpoint: 'private-state' } }) } }} readOnly onChange={vi.fn()} />)
  expect(screen.getByText('Load skill verify-live-with-drill')).toBeVisible()
  expect(screen.getByRole('article')).not.toHaveTextContent(/secret-pass|private-state|password|checkpoint/)
})

it('bounds parameter rows while retaining full public data for inspection', () => {
  const args = Object.fromEntries(Array.from({ length: 12 }, (_, index) => [`item_${index}`, `value-${index}`]))
  render(<BotReviewCard bot={bot} approval={{ ...approval, action: { tool: 'future_tool', arguments: args } }} readOnly onChange={vi.fn()} />)
  expect(screen.getByLabelText('Action description').querySelectorAll('dt')).toHaveLength(8)
  expect(screen.getByText('More parameters in technical details.')).toBeVisible()
  expect(screen.getByLabelText('Captured action details')).toHaveTextContent('value-11')
})

it.each(['{"tool":"email"}', '["email"]'])('does not substitute JSON summary text for a friendly action: %s', summary => {
  render(<BotReviewCard bot={bot} approval={{ ...approval, action: { summary } }} readOnly onChange={vi.fn()} />)
  expect(screen.getByText('Review saved action')).toBeVisible()
  expect(screen.getByLabelText('Action description')).not.toHaveTextContent(summary)
})

it.each([
  [{}, 'Review saved action', 'No action parameters were provided.'],
  [{ tool: 'browser_resize', arguments: {} }, 'Resize browser', 'No action parameters were provided.'],
  [{ tool: 'skill_lookup', arguments: '{bad JSON' }, 'Load skill', 'Saved action parameters could not be read.'],
  [{ tool: 123, arguments: null }, 'Review saved action', 'No action parameters were provided.'],
])('handles empty or invalid saved parameters without guessing: %j', (action, title, note) => {
  render(<BotReviewCard bot={bot} approval={{ ...approval, action }} readOnly onChange={vi.fn()} />)
  expect(screen.getByText(title)).toBeVisible()
  expect(screen.getByText(note)).toBeVisible()
})
