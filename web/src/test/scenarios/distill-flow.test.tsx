/**
 * Distill Flow Scenario Tests (J1-J2)
 *
 */

import { describe, it, expect, vi, afterEach } from 'vitest'
import { waitFor } from '@testing-library/react'
// Shared mocks (react-markdown, remark-gfm, HomePage, MermaidBlock)
import './scenarioSetup'
import { renderChat } from '../helpers/renderChat'
import type { RenderChatResult } from '../helpers/renderChat'
import type { FixtureEvent } from '../helpers/sseSimulator'

import distillPreview from '../fixtures/scenarios/distill/distill-preview.json'
import distillSave from '../fixtures/scenarios/distill/distill-save.json'

// Mock FlowPreview since it pulls in ReactFlow and heavy deps
vi.mock('../../components/FlowPreview', () => ({
  default: () => (
    <div data-testid="flow-preview">Flow Preview</div>
  ),
}))

describe('Distill Flow Scenarios', () => {
  let result: RenderChatResult

  afterEach(() => {
    if (result) result.cleanup()
  })

  describe('J1: Distill Preview', () => {
    it('renders distill preview card with flow name and description', async () => {
      result = renderChat({
        scenarioEvents: distillPreview.events as FixtureEvent[],
      })

      await result.sendMessage('Distill this conversation')

      await waitFor(() => {
        const text = result.container.textContent || ''
        expect(text).toContain('research_flow')
        expect(text).toContain('Automated research pipeline')
      }, { timeout: 10000 })
    })

    it('opens harness panel for distill preview with stream placeholder', async () => {
      result = renderChat({
        scenarioEvents: distillPreview.events as FixtureEvent[],
      })

      await result.sendMessage('Distill this conversation')

      await waitFor(() => {
        const panel = result.container.querySelector('[data-testid="harness-panel"]')
        expect(panel).toBeTruthy()
        expect(panel?.getAttribute('data-harness-kind')).toBe('distill')
        expect(result.container.querySelector('[data-testid="harness-placeholder"]')).toBeTruthy()
        expect(result.container.querySelector('[data-testid="flow-preview"]')).toBeTruthy()
      }, { timeout: 10000 })
    })

    it('shows tags on the preview card', async () => {
      result = renderChat({
        scenarioEvents: distillPreview.events as FixtureEvent[],
      })

      await result.sendMessage('Distill this conversation')

      await waitFor(() => {
        const text = result.container.textContent || ''
        expect(text).toContain('research')
        expect(text).toContain('web')
      }, { timeout: 10000 })
    })

    it('shows explanation content', async () => {
      result = renderChat({
        scenarioEvents: distillPreview.events as FixtureEvent[],
      })

      await result.sendMessage('Distill this conversation')

      await waitFor(() => {
        const text = result.container.textContent || ''
        expect(text).toContain('This flow automates research')
      }, { timeout: 10000 })
    })
  })

  describe('J2: Distill Save', () => {
    it('renders saved confirmation with file path', async () => {
      result = renderChat({
        scenarioEvents: distillSave.events as FixtureEvent[],
      })

      await result.sendMessage('Save the flow')

      await waitFor(() => {
        const text = result.container.textContent || ''
        expect(text).toContain('research_flow.yaml')
      }, { timeout: 10000 })
    })

    it('shows run command after save', async () => {
      result = renderChat({
        scenarioEvents: distillSave.events as FixtureEvent[],
      })

      await result.sendMessage('Save the flow')

      await waitFor(() => {
        const text = result.container.textContent || ''
        expect(text).toContain('astonish run research_flow')
      }, { timeout: 10000 })
    })
  })
})
