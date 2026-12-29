import { describe, expect, it } from 'vitest'

import { PACK_PRESETS, addRolePreset, flowOf, gateModeOf, removeKind, ruleSentence, setGateMode } from '../packDraft'
import { softwareDev } from './packFixture'

describe('packDraft', () => {
  it('lays out software-dev as Requirements → Architecture/UX → work → review', () => {
    const d = softwareDev()
    const { columns, skipped } = flowOf(d, new Set(['touches_ui']))
    expect(columns).toEqual([['REQ'], ['ARCH', 'UX'], ['CODE', 'BUG'], ['REV']])
    expect(skipped.size).toBe(0)
    // Without the UI flag the UX design is needed by nothing that runs.
    expect(flowOf(d, new Set()).skipped).toEqual(new Set(['UX']))
  })

  it('puts cyclic kinds in a last column', () => {
    const d = softwareDev()
    d.rules.push({ type: 'requires', kind: 'REQ', needs: ['REV'] })
    const { columns } = flowOf(d, new Set())
    expect(columns[columns.length - 1]).toContain('REQ')
  })

  it('maps gates to Automatic, Approval and Risk-based', () => {
    const d = softwareDev()
    expect(gateModeOf(d, 'REQ')).toBe('approval')
    expect(gateModeOf(d, 'ARCH')).toBe('risk')
    expect(gateModeOf(d, 'UX')).toBe('auto')
    setGateMode(d, 'UX', 'approval', { approver: 'designer' })
    const ux = d.gates!.find(g => g.kind === 'UX')!
    expect(ux).toMatchObject({ id: 'ux', approver: 'designer' })
    expect(ux.riskAtLeast).toBeUndefined()
    expect(ux.blocks).toEqual(['CODE', 'BUG', 'REV'])
    setGateMode(d, 'UX', 'risk')
    expect(d.gates!.find(g => g.kind === 'UX')!.riskAtLeast).toBe('medium')
    setGateMode(d, 'REQ', 'auto')
    expect(gateModeOf(d, 'REQ')).toBe('auto')
    expect(d.gates!.map(g => g.kind)).toEqual(['ARCH', 'UX'])
  })

  it('adds a preset once with its rules', () => {
    const d = softwareDev()
    const docs = PACK_PRESETS.find(p => p.id === 'docs')!
    addRolePreset(d, docs)
    addRolePreset(d, docs)
    expect(d.roles.filter(r => r.id === 'docs')).toHaveLength(1)
    expect(d.kinds.filter(k => k.id === 'DOC')).toHaveLength(1)
    expect(d.rules.filter(r => r.kind === 'DOC')).toEqual([expect.objectContaining({ needs: ['REQ'] })])
    expect(flowOf(d, new Set()).columns[1]).toContain('DOC')
  })

  it('removing a kind drops the rules and gates that name it', () => {
    const d = softwareDev()
    removeKind(d, 'REQ')
    expect(d.kinds.some(k => k.id === 'REQ')).toBe(false)
    expect(d.rules.some(r => r.type === 'requires' && r.kind === 'BUG')).toBe(false)
    expect(d.gates!.some(g => g.kind === 'REQ')).toBe(false)
    removeKind(d, 'BUG')
    expect(d.findingsKind).toBeUndefined()
    expect(d.rules.find(r => r.type === 'deliver_requires')!.allDone).toEqual(['CODE'])
    expect(d.gates![0].blocks).toEqual(['CODE', 'REV'])
  })

  it('describes rules in plain words', () => {
    const d = softwareDev()
    expect(ruleSentence(d.rules[1], d)).toBe('Implementation waits for UX design when the request is touches_ui (an earlier delivery counts).')
    expect(ruleSentence(d.rules[6], d)).toBe('Implementation may be sent back by reviews at most 3 times.')
  })
})
