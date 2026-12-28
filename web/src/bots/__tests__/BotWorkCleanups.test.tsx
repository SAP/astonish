import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { makeTeam } from './fixtures'

const dismissBotWorkCleanup = vi.fn()
vi.mock('@/api/bots', async (orig) => ({
  ...(await orig<typeof import('@/api/bots')>()),
  dismissBotWorkCleanup: (...a: unknown[]) => dismissBotWorkCleanup(...a),
}))

import BotWorkCleanups from '../BotWorkCleanups'
import BotActivityPanel from '../BotActivityPanel'
import { fromCodeRun } from '@/code/agentView'
import { makeRun } from './fixtures'

describe('BotWorkCleanups', () => {
  beforeEach(() => { dismissBotWorkCleanup.mockReset() })

  it('renders nothing without cleanups', () => {
    const { container } = render(<BotWorkCleanups botId="b1" cleanups={[]} onTeamView={vi.fn()} />)
    expect(container).toBeEmptyDOMElement()
  })

  it('shows a retried cleanup with its error, and a blocked one with how to fix it', () => {
    render(<BotWorkCleanups botId="b1" artifactsDir="outputs" onTeamView={vi.fn()} cleanups={[
      { work: 'madrid', attempts: 2, lastError: 'computer unavailable', nextAt: '2026-12-28T10:00:00Z' },
      { work: 'rome', attempts: 1, lastError: 'outputs folder is a symlink', blocked: true },
    ]} />)
    const madrid = screen.getByTestId('bot-work-cleanup-madrid')
    expect(madrid).toHaveTextContent('Files of the deleted work madrid (outputs/madrid/) could not be removed yet.')
    expect(madrid).toHaveTextContent('computer unavailable')
    expect(madrid).toHaveTextContent("Tried again on the Lead's next turn after")
    const rome = screen.getByTestId('bot-work-cleanup-rome')
    expect(rome).toHaveTextContent('outputs folder is a symlink')
    expect(rome).toHaveTextContent('Retrying cannot fix this. Fix it in the Computer tab, then dismiss.')
  })

  it('Dismiss calls the API and refreshes; an error is shown', async () => {
    const view = makeTeam()
    dismissBotWorkCleanup.mockResolvedValueOnce(view).mockRejectedValueOnce(new Error('no pending file removal for this work'))
    const onTeamView = vi.fn()
    render(<BotWorkCleanups botId="b1" onTeamView={onTeamView} cleanups={[{ work: 'rome', blocked: true }, { work: 'oslo' }]} />)
    await userEvent.click(screen.getByRole('button', { name: 'Dismiss file removal of rome' }))
    expect(dismissBotWorkCleanup).toHaveBeenCalledWith('b1', 'rome')
    expect(onTeamView).toHaveBeenCalledWith(view)
    await userEvent.click(screen.getByRole('button', { name: 'Dismiss file removal of oslo' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('no pending file removal')
  })

  it('is shown in the Activity panel also when no work is left', () => {
    const run = fromCodeRun(makeRun({ items: [], workCleanups: [{ work: 'lisbon', lastError: 'computer unavailable' }] }))
    render(<BotActivityPanel botId="b1" botName="Scout" run={run} loading={false} error={null} onRetry={vi.fn()} onTeamView={vi.fn()} />)
    expect(screen.getByTestId('bot-work-cleanup-lisbon')).toBeInTheDocument()
    expect(screen.getByTestId('bot-activity-empty')).toBeInTheDocument()
  })
})
