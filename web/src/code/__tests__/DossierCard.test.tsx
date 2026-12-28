import { describe, expect, it, vi } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import type { CodeProcessDossier } from '@/api/code'
import DossierCard, { fmtLead } from '../DossierCard'

const usage = { inputTokens: 12000, outputTokens: 3400, seconds: 0 }
const base: CodeProcessDossier = {
  delivery: 1, request: 'Add a coupon field', track: 'feature', pack: 'Software development', packVersion: '1', packDigest: 'd',
  outcome: 'in_place', startedAt: '', deliveredAt: '', leadSeconds: 3900, usage,
  orchestrator: { turns: 4, usage: { inputTokens: 1000, outputTokens: 200, seconds: 0 } },
  roles: [{ role: 'dev', name: 'Developer', turns: 2, usage }],
  documents: ['docs/coupon/requirements.md'],
  items: [
    { id: 'CODE-1', kind: 'CODE', kindLabel: 'Code', title: 'Implement the field', owner: 'dev', ownerName: 'Developer', loops: 1, summary: 'Implemented.' },
    { id: 'REV-2', kind: 'REV', kindLabel: 'Review', title: 'Review', ownerName: 'QA Engineer', verdict: 'approved' },
  ],
  gates: [{ id: 'G-1', kindLabel: 'Requirements', status: 'approved' }],
}

describe('DossierCard', () => {
  it('links the pull request for project deliveries', () => {
    render(<DossierCard dossier={{ ...base, outcome: 'pull_request', prUrl: 'https://github.com/o/r/pull/3' }} standalone={false} />)
    expect(screen.getByTestId('dossier-pr-link')).toHaveAttribute('href', 'https://github.com/o/r/pull/3')
    expect(screen.queryByTestId('dossier-publish')).toBeNull()
  })

  it('shows a standalone delivery with items, reviews, approvals, team and lead time', () => {
    render(<DossierCard dossier={base} standalone />)
    expect(screen.getByTestId('dossier-headline')).toHaveTextContent('Delivered in the sandbox')
    expect(screen.getByTestId('dossier-stats')).toHaveTextContent('Lead time1h 5m')
    const items = screen.getByTestId('dossier-items')
    expect(items).toHaveTextContent('Implement the field')
    expect(items).toHaveTextContent('Developer')
    expect(items).toHaveTextContent('1 review loop')
    expect(items).toHaveTextContent('approved')
    expect(screen.getByTestId('dossier-approvals')).toHaveTextContent('G-1Requirements · approved')
    const team = screen.getByTestId('dossier-team')
    expect(within(team).getByText('Orchestrator').closest('tr')).toHaveTextContent('Orchestrator41.2k')
    // Report summaries are collapsed to one line per item; a click shows them.
    expect(screen.queryByText('Implemented.')).toBeNull()
  })

  it('expands an item report on click and offers the full dossier from a compact card', async () => {
    const { unmount } = render(<DossierCard dossier={base} standalone />)
    await userEvent.click(screen.getByRole('button', { name: /Implement the field/ }))
    expect(screen.getByText('Implemented.')).toBeInTheDocument()
    unmount()
    const onShowDetails = vi.fn()
    const many = { ...base, items: Array.from({ length: 8 }, (_, i) => ({ id: `CODE-${i}`, kind: 'CODE', kindLabel: 'Code', title: `Item ${i}` })) }
    render(<DossierCard dossier={many} standalone compact onShowDetails={onShowDetails} />)
    expect(screen.getByText('Item 4')).toBeInTheDocument()
    expect(screen.queryByText('Item 5')).toBeNull()
    await userEvent.click(screen.getByText('+3 more in the full dossier'))
    await userEvent.click(screen.getByTestId('dossier-details'))
    expect(onShowDetails).toHaveBeenCalledTimes(2)
  })

  it('omits empty sections and hides details when compact', () => {
    const { unmount } = render(<DossierCard dossier={{ ...base, gates: [] }} standalone />)
    expect(screen.queryByTestId('dossier-approvals')).toBeNull()
    unmount()
    render(<DossierCard dossier={base} standalone compact />)
    expect(screen.getByTestId('dossier-items')).toBeInTheDocument()
    expect(screen.queryByTestId('dossier-team')).toBeNull()
    expect(screen.queryByText('Implemented.')).toBeNull()
  })

  it('opens documents only with a file handler', async () => {
    const onOpenFile = vi.fn()
    const { unmount } = render(<DossierCard dossier={base} standalone onOpenFile={onOpenFile} />)
    await userEvent.click(screen.getByTitle('docs/coupon/requirements.md'))
    expect(onOpenFile).toHaveBeenCalledWith('docs/coupon/requirements.md')
    unmount()
    render(<DossierCard dossier={base} standalone />)
    expect(screen.getByTitle('docs/coupon/requirements.md')).toBeDisabled()
  })

  it('offers Publish for standalone sessions, disabled with the reason', async () => {
    const onPublish = vi.fn()
    const { unmount } = render(<DossierCard dossier={base} standalone onPublish={onPublish} />)
    await userEvent.click(screen.getByTestId('dossier-publish'))
    expect(onPublish).toHaveBeenCalled()
    unmount()
    render(<DossierCard dossier={base} standalone onPublish={onPublish} publishBlocked="Resume the session to publish" />)
    expect(screen.getByTestId('dossier-publish')).toBeDisabled()
    expect(screen.getByTestId('dossier-publish').parentElement).toHaveAttribute('title', 'Resume the session to publish')
  })

  it('formats the lead time', () => {
    expect(fmtLead(45)).toBe('<1 min')
    expect(fmtLead(600)).toBe('10 min')
    expect(fmtLead(3900)).toBe('1h 5m')
  })
})
