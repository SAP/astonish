import BotArtifactView from './BotArtifactView'
import BotIdentityPanel from './BotIdentityPanel'
import { useBotArtifactLibrary } from './useBotArtifactLibrary'
import { useCallback, useRef, useState } from 'react'
import { Button } from '@/components/ui/button'
import * as api from '@/api/bots'
import { listControlProposals, sendBotMessage } from '@/api/botReviews'
import StudioChat from '../StudioChat'
import { type BotRoute } from './botRoute'
import { BotFilesWorkspaceShell, BotLibraryStatus } from './BotFileLibrary'
import { SnapshotErrorKind, useBotSnapshot } from './useBotSnapshot'
import { getActiveTeam } from '@/api/teamContext'
import { useWorkspaceResource as useResource } from './workspaceResource'
import BotContinueInteractive from './BotContinueInteractive'
import { RunStatus, canContinueBotProgress } from '@/api/botRunState'
import { BotReviewCard } from './BotReviewCard'
import type { BotOperationView } from '@/api/botOperationResult'

const conversationToolFree = (bot: api.Bot) => bot.status === api.BotStatus.Paused

const conversationReadOnly = (bot: api.Bot, userId?: string) => {
  const readOnly = !userId || bot.owner_id !== userId
  return bot.status === api.BotStatus.Deleted || bot.status === api.BotStatus.Stopped || ((bot.status === api.BotStatus.Paused) ? readOnly : !userId || (bot.scope === 'personal' && readOnly))
}

export default function BotWorkspace({ route, theme, userId }: { route: BotRoute; theme: string; userId?: string }) {
  const snapshot = useBotSnapshot(route.botId, route.scope, userId, true)
  const [revision, setRevision] = useState(0)
  const refresh = useCallback(() => { snapshot.retry(); setRevision(v => v + 1); window.dispatchEvent(new Event('astonish:bots-updated')) }, [snapshot.retry])
  const key = `${userId || ''}/${getActiveTeam() || ''}/${route.scope}/${route.botId}/${snapshot.data?.bot.home_session_id || ''}/${snapshot.data?.bot.home?.id || ''}`
  if (snapshot.deletionPending || snapshot.data?.bot.permanent_delete) return <section className="p-4"><p role="status">Deleting… Bot content is unavailable while backend cleanup is pending. Deletion will continue if you leave.</p><Button onClick={refresh}>Check deletion progress</Button></section>
  if (!snapshot.data) return <section className="p-4"><p role={snapshot.error ? 'alert' : 'status'}>{snapshot.error || 'Loading Bot…'}</p><Button onClick={refresh}>Retry workspace</Button></section>
  return <LoadedBotWorkspace key={key} bot={snapshot.data.bot} route={route} theme={theme} userId={userId} refresh={refresh} revision={revision + snapshot.data.latest_sequence} snapshot={snapshot} />
}
function LoadedBotWorkspace({ bot, route, theme, userId, refresh, revision, snapshot }: { bot: api.Bot; route: BotRoute; theme: string; userId?: string; refresh: () => void; revision: number; snapshot: ReturnType<typeof useBotSnapshot> }) {
  const library = useBotArtifactLibrary(bot, revision)
  const proposals = useResource(s => listControlProposals(bot, s), bot.id, revision)
  const approvals = useResource(s => api.listBotApprovals(bot.id, bot.scope, s), bot.id, revision)
  const request = useRef<{ signature: string; key: string } | null>(null)
  const readOnly = !userId || bot.owner_id !== userId
  const toolFree = conversationToolFree(bot)
  const conversationUnavailable = conversationReadOnly(bot, userId)
  const allApprovals = [...new Map([...(snapshot.data?.pending_approvals || []), ...(approvals.data?.approvals || [])].map(a => [a.id, a])).values()].sort((a, b) => Date.parse(a.expires_at) - Date.parse(b.expires_at))
  const onOperationsChange = useCallback((operations: BotOperationView[]) => {
    // Background reconciliation changes the root, never replays user input.
    void snapshot.syncOperations(operations).catch(() => { /* Send reports an unresolved projection; transport errors already surface in the snapshot. */ })
  }, [snapshot.syncOperations])
  const send = async (text: string, attachments?: import('@/api/studioChat').AttachmentPayload[], operations: BotOperationView[] = []) => {
    if (conversationUnavailable) throw new Error('This Bot conversation is read-only.')
    if (toolFree && attachments?.length) throw new Error('Attachments are unavailable in tool-free conversation.')
    const current = await snapshot.syncOperations(operations)
    if (conversationReadOnly(current, userId)) throw new Error('This Bot conversation is read-only.')
    if (conversationToolFree(current) && attachments?.length) throw new Error('Attachments are unavailable in tool-free conversation.')
    const signature = JSON.stringify([current.id, current.version, text, attachments])
    if (request.current?.signature !== signature) request.current = { signature, key: crypto.randomUUID() }
    const receipt = await sendBotMessage(current, text, request.current.key, attachments)
    request.current = null
    refresh()
    return receipt
  }
  const renderReview = (kind: 'proposal' | 'approval', id: string, question?: import('@/api/questions').Question) => <BotReviewCard key={`${kind}/${id}`} question={question} awaitingApproval={kind === 'approval'} bot={bot} proposal={kind === 'proposal' ? proposals.data?.proposals.find(p => p.id === id) : undefined} approval={kind === 'approval' ? allApprovals.find(a => a.id === id) : undefined} readOnly={readOnly || !!snapshot.error || !!proposals.error || !!approvals.error || bot.status === api.BotStatus.Deleted} onChange={refresh} />
  return <BotFilesWorkspaceShell name={bot.name} identity={`${route.scope}/${bot.id}/${bot.home_session_id}`} entries={library.artifacts.map(a => ({ id: a.id, filename: a.relative_path.split('/').pop()!, title: a.title, relativePath: a.relative_path, size: a.size_bytes || 0, readyAt: a.ready_at, mediaType: a.media_type }))} readOnly={readOnly} renderIdentity={({ onNavigate }) => <BotIdentityPanel bot={bot} readOnly={readOnly || bot.status === api.BotStatus.Deleted || conversationUnavailable} onNavigate={onNavigate} onChanged={refresh} />} status={bot.status === api.BotStatus.Deleted || snapshot.errorKind === SnapshotErrorKind.Unavailable || library.status === BotLibraryStatus.Unavailable ? BotLibraryStatus.Unavailable : snapshot.error ? BotLibraryStatus.Error : library.status} error={snapshot.error || library.error} onOpen={library.onOpen} onClose={library.onClose} onRetry={snapshot.error ? refresh : library.retry} hasMore={!!library.next} onLoadMore={library.loadMore} renderPreview={entry => { const a = library.artifacts.find(a => a.id === entry.id); return a ? <BotArtifactView artifact={a} botId={bot.id} scope={bot.scope} reviewState={a.review_state} reviewSummary={a.review_summary} onInvalidated={library.refresh} /> : null }}>
    {snapshot.error && <p role="alert" className="px-4 text-sm">Updates unavailable. {snapshot.error} <Button variant="link" onClick={refresh}>Retry</Button></p>}
    {snapshot.data?.run_states?.filter(s => (canContinueBotProgress(s) || s.reason === 'continuation_required' && (s.status === RunStatus.Interrupted || s.status === RunStatus.Queued)) && !allApprovals.some(a => a.run_id === s.run_id && a.status === 'pending')).map(s => <BotContinueInteractive key={`${bot.id}/${s.run_id}/${canContinueBotProgress(s) ? s.progress?.revision : s.state_sequence}`} bot={bot} runId={s.run_id} checkpointRevision={canContinueBotProgress(s) ? s.progress?.revision : undefined} disabled={conversationUnavailable || readOnly || !!snapshot.error || !!approvals.error} onChange={refresh} />)}
    <StudioChat key={bot.id} theme={theme} initialSessionId={bot.home_session_id} hideSidebar botThread={{ artifacts: library.artifacts, homeId: bot.home?.id, onArtifactsChange: library.refresh, botId: bot.id, scope: bot.scope, status: bot.status, readOnly: conversationUnavailable, toolFree, operations: snapshot.data?.operations || [], decisionsReadOnly: readOnly || !!snapshot.error, runStates: snapshot.data?.run_states, questionApprovalAnchors: allApprovals.filter(approval => !!approval.interaction).map(approval => ({ reviewId: approval.id, questionId: approval.interaction!.question_id })), questionApprovalIds: allApprovals.filter(approval => !!approval.interaction && (approval.status === 'pending' || approval.status === 'approved' || approval.status === 'consumed')).map(approval => approval.id), pendingApprovalIds: allApprovals.filter(approval => approval.status === 'pending').map(approval => approval.id), onSend: send, onOperationsChange, renderReview }} />
  </BotFilesWorkspaceShell>
}
export function BotWorkDetails({ work, unavailable = false, loading = false }: { work?: api.BotWorkProjection; unavailable?: boolean; loading?: boolean }) {
  if (loading) return <p role="status">Loading work details…</p>
  if (!work || work.schema_version !== 1 || work.protocol !== api.BotWorkProtocol.Agent) return <p role="status">{unavailable ? 'Work details unavailable' : api.botWorkSummary(work)}</p>
  return <details aria-label="Agent work" className="text-sm"><summary>{unavailable ? 'Last known work · ' : ''}{api.botWorkSummary(work)}</summary>
    <p className="text-muted-foreground">Agent-reported progress, not independent verification. Delivery and observed effects are separate.</p>
    {(work.items || []).map(item => <p key={item.id}>{item.status === api.WorkItemStatus.Complete ? 'Completed by agent' : item.status.replaceAll('_', ' ')}: {item.summary}{item.reason && ` — ${item.reason}`}</p>)}
    {!!work.remaining?.length && <section aria-label="Remaining work"><h4>Remaining work</h4>{work.remaining.map(item => <p key={item.id}>{item.summary} — {item.reason}. {item.continuation === api.WorkContinuation.Owner ? 'Requires a new owner request; no automatic continuation.' : item.continuation === api.WorkContinuation.Schedule ? 'Linked to an existing schedule; timing is not provided here.' : 'Requires the linked approval.'}</p>)}</section>}
    {(work.checks || []).map(check => <p key={check.id}>{check.status !== api.WorkCheckStatus.Returned ? 'Check unavailable' : check.kind === api.WorkCheckKind.Observation ? 'Mechanical observation' : 'Feedback received'}: {check.summary}</p>)}
  </details>
}
export function BotRunWorkDetails({ run, unavailable = false }: { run: api.BotRun; unavailable?: boolean }) {
  const source = api.botRunDetailsSource(run)
  const receipt = run.report?.skill
  const scopedReceipt = receipt?.schema_version === 1 && receipt.bot_id === run.bot_id && receipt.run_id === run.id
  return <>{source.kind === api.BotRunDetailsKind.Quality ? <BotQualityDetails quality={source.quality} unavailable={unavailable} /> : <BotWorkDetails work={source.kind === api.BotRunDetailsKind.Work ? source.work : undefined} unavailable={unavailable || source.kind === api.BotRunDetailsKind.Unavailable} />}{scopedReceipt && <p>{unavailable ? 'Last known learning' : 'Learning'}: {receipt.kind} · used revision {receipt.used_revision} · committed revision {receipt.committed_revision || 'none'}</p>}</>
}
export function BotQualityDetails({ quality, unavailable = false }: { quality?: api.BotQualityReport; unavailable?: boolean }) {
  if (unavailable) return <p role="status">Assessment unavailable</p>
  return <details aria-label="Quality assessment"><summary>Quality assessment: {api.botQualitySummary(quality)}</summary>
    {quality?.schema_version === 1 && <div className="space-y-2 text-sm">
      {(quality.criteria || []).map(c => <div key={c.criterion_id}><p>{c.criterion_id}: {c.verdict} — {c.explanation}</p><p className="text-muted-foreground">{c.method === api.BotAssessmentMethod.Mechanical ? 'Mechanical observation' : c.method === api.BotAssessmentMethod.Model ? 'Model assessment' : 'Assessment method unavailable'}</p><p className="break-words">Evidence: {(c.evidence_refs || []).join(', ') || 'Unavailable'}</p></div>)}
      {(quality.limitations || []).map((text, i) => <p key={i}>Unresolved: {text}</p>)}
    </div>}
  </details>
}
