import { render, screen, within } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'

vi.mock('@/api/code', async orig => ({ ...(await orig<typeof import('@/api/code')>()), listCodeProcessPacks: vi.fn().mockResolvedValue({ packs: [] }) }))

import CodeComposer from '../CodeComposer'
import { CodeMode } from '../codeModes'

const LONG_MODEL = 'sap_ai_core_sci · anthropic--claude-5.5-opus-with-a-very-long-name'

function renderComposer(extra: Partial<Parameters<typeof CodeComposer>[0]> = {}) {
  render(
    <CodeComposer variant="docked" value="" onChange={() => {}} onSubmit={() => {}}
      mode={CodeMode.Plan} onModeChange={() => {}} autoApprove onAutoApproveChange={() => {}}
      toolbarSlot={<button type="button" className="truncate">{LONG_MODEL}</button>}
      {...extra} />,
  )
}

describe('CodeComposer toolbar layout', () => {
  it('puts the mode and its options on the first row, the model, hints and Send on the second', () => {
    renderComposer()
    const settings = screen.getByTestId('composer-settings')
    const actions = screen.getByTestId('composer-actions')
    expect(within(settings).getByRole('radiogroup', { name: 'Mode' })).toBeInTheDocument()
    expect(within(settings).getByRole('switch', { name: 'Auto-approve' })).toBeInTheDocument()
    expect(within(settings).queryByText(LONG_MODEL)).toBeNull()

    const model = within(actions).getByTestId('composer-model')
    expect(model).toHaveTextContent(LONG_MODEL)
    // The model slot may shrink (it truncates) instead of pushing Send away.
    expect(model.className).toContain('min-w-0')
    const send = within(actions).getByRole('button', { name: 'Send' })
    expect(send.className).toContain('shrink-0')
    // Send is last in its row.
    expect(actions.lastElementChild).toBe(send)
  })

  it('keeps the Stop button on the action row', () => {
    renderComposer({ busy: true, onStop: () => {} })
    expect(within(screen.getByTestId('composer-actions')).getByRole('button', { name: 'Stop' })).toBeInTheDocument()
  })

  it('without a model slot the action row holds only the hints and Send', () => {
    renderComposer({ toolbarSlot: undefined })
    expect(screen.queryByTestId('composer-model')).toBeNull()
    expect(within(screen.getByTestId('composer-actions')).getByRole('button', { name: 'Send' })).toBeInTheDocument()
  })
})
