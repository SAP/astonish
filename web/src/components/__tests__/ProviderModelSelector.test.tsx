import { render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'

vi.mock('../../api/teamContext', () => ({ teamFetch: vi.fn() }))

import { teamFetch } from '../../api/teamContext'
import ProviderModelSelector from '../ProviderModelSelector'

describe('ProviderModelSelector', () => {
  beforeEach(() => { vi.mocked(teamFetch).mockReset() })

  it('uses loadModels instead of the Studio API when given', async () => {
    const loadModels = vi.fn().mockResolvedValue([{ id: 'fake-a', name: 'fake-a' }, { id: 'fake-b' }])
    render(<ProviderModelSelector isOpen onClose={() => {}} onSelect={() => {}} provider="local" loadModels={loadModels} />)
    expect((await screen.findAllByText('fake-b')).length).toBeGreaterThan(0)
    expect(loadModels).toHaveBeenCalledTimes(1)
    expect(teamFetch).not.toHaveBeenCalled()
  })

  it('shows a loadModels error', async () => {
    render(<ProviderModelSelector isOpen onClose={() => {}} onSelect={() => {}} loadModels={() => Promise.reject(new Error('engine down'))} />)
    expect(await screen.findByText('engine down')).toBeInTheDocument()
  })

  it('fetches from the Studio API by default', async () => {
    vi.mocked(teamFetch).mockResolvedValue(new Response(JSON.stringify({ models: [{ id: 'gpt-x' }] }), { status: 200 }))
    render(<ProviderModelSelector isOpen onClose={() => {}} onSelect={() => {}} provider="openai" />)
    await waitFor(() => expect(teamFetch).toHaveBeenCalledWith('/api/providers/openai/models-metadata'))
    expect((await screen.findAllByText('gpt-x')).length).toBeGreaterThan(0)
  })
})
