import { createPortal } from 'react-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import type { SessionModelStatus } from '@/api/studioChat'

const fetchSessionModelStatus = vi.fn()
const patchSessionModel = vi.fn()
const fetchAvailableProviders = vi.fn()
vi.mock('@/api/studioChat', () => ({
  fetchSessionModelStatus: (...a: unknown[]) => fetchSessionModelStatus(...a),
  patchSessionModel: (...a: unknown[]) => patchSessionModel(...a),
  fetchAvailableProviders: (...a: unknown[]) => fetchAvailableProviders(...a),
}))

vi.mock('@/components/ProviderModelSelector', () => ({
  default: ({ isOpen, onSelect }: { isOpen: boolean; onSelect: (id: string) => void }) =>
    isOpen ? createPortal(<div role="dialog" data-slot="dialog-content"><button onClick={() => onSelect('claude-4')}>Select claude-4</button></div>, document.body) : null,
}))

import CodeModelChip from '../CodeModelChip'
import { CodeMode } from '../codeModes'

const status = (over: Partial<SessionModelStatus> = {}): SessionModelStatus => ({
  pinnedProvider: 'openai',
  pinnedModel: 'gpt-5',
  effectiveProvider: 'openai',
  effectiveModel: 'gpt-5',
  credentialsAvailable: true,
  availableProviders: ['anthropic', 'openai'],
  ...over,
})

async function pickAnthropic(user: ReturnType<typeof userEvent.setup>) {
  await user.click(screen.getByRole('button', { name: /^Model:/ }))
  await user.click(screen.getByRole('combobox'))
  await user.click(await screen.findByRole('option', { name: 'anthropic' }))
  await user.click(screen.getByRole('button', { name: /browse models/i }))
  await user.click(screen.getByRole('button', { name: 'Select claude-4' }))
  await user.click(screen.getByRole('button', { name: 'Save' }))
}

describe('CodeModelChip', () => {
  beforeEach(() => {
    fetchSessionModelStatus.mockReset()
    patchSessionModel.mockReset()
    fetchAvailableProviders.mockReset().mockResolvedValue(['anthropic', 'openai'])
  })

  it('loads the status per mode and reloads when the mode changes', async () => {
    fetchSessionModelStatus.mockResolvedValue(status())
    const { rerender } = render(<CodeModelChip sessionId="s1" mode={CodeMode.Normal} />)
    await waitFor(() => expect(screen.getByTestId('code-model-chip-label')).toHaveTextContent('openai · gpt-5'))
    expect(fetchSessionModelStatus).toHaveBeenLastCalledWith('s1', 'normal')
    expect(screen.getByTestId('code-model-chip-label')).not.toHaveTextContent('(from Normal)')
    rerender(<CodeModelChip sessionId="s1" mode={CodeMode.Plan} />)
    await waitFor(() => expect(fetchSessionModelStatus).toHaveBeenLastCalledWith('s1', 'plan'))
  })

  it('shows "(from Normal)" when the mode has no pin of its own', async () => {
    fetchSessionModelStatus.mockResolvedValue(status({ modes: {} }))
    render(<CodeModelChip sessionId="s1" mode={CodeMode.Plan} />)
    await waitFor(() => expect(screen.getByTestId('code-model-chip-label')).toHaveTextContent('openai · gpt-5 (from Normal)'))
  })

  it('shows the Plan pin without "(from Normal)" when Plan has its own model', async () => {
    fetchSessionModelStatus.mockResolvedValue(status({ effectiveProvider: 'anthropic', effectiveModel: 'claude-4', modes: { plan: { pinnedProvider: 'anthropic', pinnedModel: 'claude-4' } } }))
    render(<CodeModelChip sessionId="s1" mode={CodeMode.Plan} />)
    await waitFor(() => expect(screen.getByTestId('code-model-chip-label')).toHaveTextContent('anthropic · claude-4'))
    expect(screen.getByTestId('code-model-chip-label')).not.toHaveTextContent('(from Normal)')
  })

  it('patches the selected mode and reloads its status', async () => {
    const user = userEvent.setup()
    fetchSessionModelStatus.mockResolvedValueOnce(status({ modes: {} }))
      .mockResolvedValue(status({ effectiveProvider: 'anthropic', effectiveModel: 'claude-4', modes: { plan: { pinnedProvider: 'anthropic', pinnedModel: 'claude-4' } } }))
    patchSessionModel.mockResolvedValue({ pinnedProvider: 'anthropic', pinnedModel: 'claude-4', effectiveProvider: 'anthropic', effectiveModel: 'claude-4', credentialsAvailable: true })
    render(<CodeModelChip sessionId="s1" mode={CodeMode.Plan} />)
    await waitFor(() => expect(screen.getByTestId('code-model-chip-label')).toHaveTextContent('(from Normal)'))
    await pickAnthropic(user)
    expect(patchSessionModel).toHaveBeenCalledWith('s1', 'anthropic', 'claude-4', 'plan')
    await waitFor(() => expect(screen.getByTestId('code-model-chip-label')).toHaveTextContent('anthropic · claude-4'))
    expect(screen.getByTestId('code-model-chip-label')).not.toHaveTextContent('(from Normal)')
  })

  it('drops a status response for a mode that is no longer shown', async () => {
    let resolveNormal!: (v: unknown) => void
    fetchSessionModelStatus.mockImplementation((_sid: string, m: string) => (m === 'normal'
      ? new Promise(r => { resolveNormal = r })
      : Promise.resolve(status({ effectiveProvider: 'openai', effectiveModel: 'gpt-plan', modes: { plan: { pinnedProvider: 'openai', pinnedModel: 'gpt-plan' } } }))))
    const { rerender } = render(<CodeModelChip sessionId="s1" mode={CodeMode.Normal} />)
    rerender(<CodeModelChip sessionId="s1" mode={CodeMode.Plan} />)
    await waitFor(() => expect(screen.getByTestId('code-model-chip-label')).toHaveTextContent('openai · gpt-plan'))
    resolveNormal(status({ effectiveProvider: 'anthropic', effectiveModel: 'claude-normal' }))
    await new Promise(r => setTimeout(r, 20))
    expect(screen.getByTestId('code-model-chip-label')).toHaveTextContent('openai · gpt-plan')
  })

  it('shows a load error inline', async () => {
    fetchSessionModelStatus.mockRejectedValue(new Error('boom'))
    render(<CodeModelChip sessionId="s1" mode={CodeMode.Normal} />)
    expect(await screen.findByTestId('code-model-chip-error')).toHaveTextContent('boom')
  })

  it('keeps the last label when a save fails', async () => {
    const user = userEvent.setup()
    fetchSessionModelStatus.mockResolvedValue(status())
    patchSessionModel.mockRejectedValue(new Error('denied'))
    render(<CodeModelChip sessionId="s1" mode={CodeMode.Normal} />)
    await waitFor(() => expect(screen.getByTestId('code-model-chip-label')).toHaveTextContent('openai · gpt-5'))
    await pickAnthropic(user)
    expect(await screen.findByTestId('code-model-chip-error')).toHaveTextContent('denied')
    expect(screen.getByTestId('code-model-chip-label')).toHaveTextContent('openai · gpt-5')
  })

  it('shows the empty state when no providers are configured', async () => {
    fetchSessionModelStatus.mockResolvedValue(status({ pinnedProvider: '', pinnedModel: '', availableProviders: [] }))
    render(<CodeModelChip sessionId="s1" mode={CodeMode.Normal} />)
    expect(await screen.findByText('No providers — configure in Settings')).toBeInTheDocument()
  })

  it('without a session reports the pick through onChange', async () => {
    const user = userEvent.setup()
    const onChange = vi.fn()
    render(<CodeModelChip mode={CodeMode.Factory} value={null} onChange={onChange} />)
    await waitFor(() => expect(fetchAvailableProviders).toHaveBeenCalled())
    await waitFor(() => expect(screen.getByRole('button', { name: /^Model:/ })).not.toBeDisabled())
    expect(screen.getByTestId('code-model-chip-label')).toHaveTextContent('Default')
    await pickAnthropic(user)
    expect(onChange).toHaveBeenCalledWith('anthropic', 'claude-4')
    expect(fetchSessionModelStatus).not.toHaveBeenCalled()
    expect(patchSessionModel).not.toHaveBeenCalled()
  })

  it('without a session shows the empty state when the provider list is empty', async () => {
    fetchAvailableProviders.mockResolvedValue([])
    render(<CodeModelChip mode={CodeMode.Normal} value={null} onChange={vi.fn()} />)
    expect(await screen.findByText('No providers — configure in Settings')).toBeInTheDocument()
  })
})
