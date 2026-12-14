import { describe, expect, it } from 'vitest'
import { formatToolPayload, groupToolActivity } from '../toolActivity'
import type { ChatMsg } from '../chatTypes'

describe('ordinary Chat scalar tool-result wire contract', () => {
  it.each([
    ['Clicked Agree', 'complete', 'Clicked Agree'],
    [{ error: 'EOF' }, 'error', 'EOF'],
    [{ error: 'failed to get browser page: failed to create page: write |1: file already closed' }, 'error', 'file already closed'],
  ] as const)('keeps payload and status after live/history JSON decoding: %j', (result, status, text) => {
    const wire = JSON.parse(JSON.stringify({ name: 'browser_evaluate', result }))
    const history = JSON.parse(JSON.stringify({ type: 'tool_result', toolName: wire.name, toolResult: wire.result }))
    for (const message of [history, { type: 'tool_result', toolName: wire.name, toolResult: wire.result }]) {
      const segments = groupToolActivity([
        { type: 'tool_call', toolName: 'browser_evaluate', toolArgs: {} }, message,
      ] as ChatMsg[])
      const activity = segments.find(segment => segment.kind === 'activity')
      expect(activity?.kind).toBe('activity')
      if (activity?.kind !== 'activity') throw new Error('missing tool activity')
      expect(activity.steps[0].status).toBe(status)
      expect(activity.steps[0].result).toEqual(result)
      expect(formatToolPayload(activity.steps[0].result)).toContain(text)
      expect(formatToolPayload(activity.steps[0].result)).not.toContain('"0":')
    }
  })
})
