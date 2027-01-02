import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'

vi.mock('../../api/teamContext', () => ({ teamFetch: vi.fn() }))

import LocalModelChip, { CHOOSE_MODEL_TEXT } from '../LocalModelChip'

const base = {
  provider: 'fake', model: 'fake-a', configured: true, providers: ['fake', 'other'],
  loadModels: vi.fn().mockResolvedValue([{ id: 'fake-a' }, { id: 'fake-b' }]),
  onSelect: vi.fn().mockResolvedValue(undefined),
}

describe('LocalModelChip', () => {
  it('labels the current model or asks to choose one', () => {
    const { rerender } = render(<LocalModelChip {...base} />)
    expect(screen.getByRole('button', { name: 'Model' })).toHaveTextContent('fake · fake-a')
    rerender(<LocalModelChip {...base} configured={false} provider="" model="" />)
    expect(screen.getByRole('button', { name: 'Model' })).toHaveTextContent(CHOOSE_MODEL_TEXT)
  })

  it('browses the provider models and selects one', async () => {
    const onSelect = vi.fn().mockResolvedValue(undefined)
    const onOpen = vi.fn()
    render(<LocalModelChip {...base} onSelect={onSelect} onOpen={onOpen} />)
    await userEvent.click(screen.getByRole('button', { name: 'Model' }))
    expect(onOpen).toHaveBeenCalled()
    await userEvent.click(await screen.findByRole('button', { name: /Browse models/ }))
    await userEvent.click((await screen.findAllByText('fake-b'))[0])
    await waitFor(() => expect(onSelect).toHaveBeenCalledWith('fake', 'fake-b'))
    expect(base.loadModels).toHaveBeenCalledWith('fake')
  })

  it('Browse models keeps the provider just picked (the popover closing does not reset it)', async () => {
    const loadModels = vi.fn(async (p: string) => (p === 'other' ? [{ id: 'other-x' }] : [{ id: 'fake-a' }]))
    const onSelect = vi.fn().mockResolvedValue(undefined)
    render(<LocalModelChip {...base} loadModels={loadModels} onSelect={onSelect} />)
    await userEvent.click(screen.getByRole('button', { name: 'Model' }))
    await userEvent.click(await screen.findByRole('combobox', { name: 'Provider' }))
    await userEvent.click(await screen.findByRole('option', { name: 'other' }))
    await userEvent.click(screen.getByRole('button', { name: /Browse models/ }))
    await userEvent.click((await screen.findAllByText('other-x'))[0])
    await waitFor(() => expect(onSelect).toHaveBeenCalledWith('other', 'other-x'))
    expect(loadModels).not.toHaveBeenCalledWith('fake')
  })

  it('shows an error with Retry when switching fails', async () => {
    const onSelect = vi.fn().mockRejectedValueOnce(new Error('busy')).mockResolvedValue(undefined)
    render(<LocalModelChip {...base} onSelect={onSelect} />)
    await userEvent.click(screen.getByRole('button', { name: 'Model' }))
    await userEvent.click(await screen.findByRole('button', { name: /Browse models/ }))
    await userEvent.click((await screen.findAllByText('fake-b'))[0])
    expect(await screen.findByRole('alert')).toHaveTextContent('Could not switch the model: busy')
    await userEvent.click(screen.getByRole('button', { name: /Retry/ }))
    await waitFor(() => expect(onSelect).toHaveBeenCalledTimes(2))
    await waitFor(() => expect(screen.queryByRole('alert')).not.toBeInTheDocument())
  })

  it('is disabled with a reason', () => {
    render(<LocalModelChip {...base} disabled disabledReason="Available after this turn" />)
    const chip = screen.getByRole('button', { name: 'Model' })
    expect(chip).toBeDisabled()
    expect(chip).toHaveAttribute('title', 'Available after this turn')
  })

  it('offers Manage providers when there are none', async () => {
    const onManage = vi.fn()
    render(<LocalModelChip {...base} providers={[]} configured={false} provider="" onManageProviders={onManage} />)
    await userEvent.click(screen.getByRole('button', { name: 'Model' }))
    expect(await screen.findByText('No providers yet')).toBeInTheDocument()
    await userEvent.click(screen.getByRole('button', { name: /Manage providers/ }))
    expect(onManage).toHaveBeenCalled()
  })
})

describe('LocalModelChip trigger style', () => {
  it('matches the Cloud composer chip: a ghost button with the Cpu icon, no pill', () => {
    render(<LocalModelChip provider="fake" model="fake-a" configured providers={['fake']} loadModels={async () => []} onSelect={async () => {}} />)
    const trigger = screen.getByTestId('local-model-chip')
    expect(trigger.className).not.toMatch(/rounded-full|border-\[color|bg-background/)
    expect(trigger.querySelector('svg.lucide-cpu')).not.toBeNull()
  })
})
