import { useEffect, useRef, useState } from 'react'
import { getActiveTeam } from '@/api/teamContext'
import { listBotKnowledgeRetention, updateBotKnowledgeRetention, restoreBotKnowledgeRetirement, type KnowledgeRetentionPage, type KnowledgeIdentity, type KnowledgeRetirement, type KnowledgeCursor } from '@/api/botMemory'
import BotMemoryReviewEditor from './BotMemoryReviewEditor'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { BotAPIError, type Bot } from '@/api/bots'
import { getBotDocuments, getBotMemoryHealth, saveBotDocument, submitBotCorrection, reconcileBotCorrection, type BotDocument, type BotDocuments, type BotMemoryHealth, type MemoryRecord, type CorrectionRequest } from '@/api/botMemory'

export interface BotMemoryCharterPanelProps { enabled?: boolean; bot: Bot; readOnly: boolean; onChange?: () => void }
const message = (error: unknown) => error instanceof Error ? error.message : String(error)
const editableDocuments = new Set(['SOUL.md', 'IDENTITY.md', 'USER.md', 'CHARTER.md'])
const Stage = { Edit: 'edit', Review: 'review', Saving: 'saving', Conflict: 'conflict', Saved: 'saved' } as const
type DocumentStage = typeof Stage[keyof typeof Stage]

function DocumentEditor({ bot, document, revision, readOnly, onChange }: BotMemoryCharterPanelProps & { document: BotDocument; revision: number }) {
  const [content, setContent] = useState(document.content), [reason, setReason] = useState('')
  const [base, setBase] = useState({ revision, content: document.content })
  const [stage, setStage] = useState<DocumentStage>(Stage.Edit), [error, setError] = useState('')
  const [latest, setLatest] = useState<BotDocuments>(), [loading, setLoading] = useState(false)
  const locked = readOnly || stage === Stage.Saving || loading
  const editable = !document.read_only && editableDocuments.has(document.name)
  const edit = () => { if (stage !== Stage.Conflict) setStage(Stage.Edit); setError('') }
  const compare = async () => {
    setLoading(true); setError(''); setStage(Stage.Conflict)
    try { setLatest(await getBotDocuments(bot)) } catch (e) { setError(message(e)) } finally { setLoading(false) }
  }
  const save = async () => {
    if (locked || stage !== Stage.Review || !reason.trim()) return
    setStage(Stage.Saving); setError('')
    try {
      await saveBotDocument(bot, document.name, { expected_revision: base.revision, content, reason, confirmed: true })
      setStage(Stage.Saved); onChange?.()
    } catch (e) { setError(message(e)); setStage(e instanceof BotAPIError && e.status === 409 ? Stage.Conflict : Stage.Review) }
  }
  const remote = latest?.documents.find(d => d.name === document.name)
  return <article className="space-y-3 rounded border border-border bg-card p-4">
    <h3 className="font-medium">{document.name}</h3>
    <p className="text-sm text-muted-foreground">Source: {document.source_version || `Bot revision ${base.revision}`}</p>
    {editable ? <>
      <Textarea aria-label={`Content ${document.name}`} value={content} disabled={locked || stage === Stage.Saved} onChange={e => { setContent(e.target.value); edit() }} rows={6} />
      <Input aria-label={`Reason ${document.name}`} placeholder="Reason for this change" value={reason} disabled={locked || stage === Stage.Saved} onChange={e => { setReason(e.target.value); edit() }} />
      {stage === Stage.Review && <section aria-label={`Review ${document.name}`} className="space-y-2"><p>Review before saving. This changes descriptive content only, not permissions.</p><h4>Before</h4><pre className="whitespace-pre-wrap break-words">{base.content || '(empty)'}</pre><h4>After</h4><pre className="whitespace-pre-wrap break-words">{content || '(empty)'}</pre><Button disabled={locked} onClick={() => void save()}>Confirm save {document.name}</Button></section>}
      {stage !== Stage.Review && <Button disabled={locked || stage === Stage.Conflict || stage === Stage.Saved || !reason.trim() || content === base.content} onClick={() => setStage(Stage.Review)}>{stage === Stage.Saving ? 'Saving…' : `Review ${document.name}`}</Button>}
      {stage === Stage.Saved && <p role="status">Saved. Reload and compare before editing again.</p>}
      <Button variant="outline" disabled={locked} onClick={() => void compare()}>{loading ? 'Loading comparison…' : `Reload and compare ${document.name}`}</Button>
      {stage === Stage.Conflict && <p role="status">Local edits are preserved. Compare the current server version and explicitly choose a new baseline before reviewing again.</p>}
      {latest && <section className="space-y-2" aria-label={`Latest ${document.name}`}><p>Latest revision: {latest.revision}</p><pre className="whitespace-pre-wrap break-words">{remote?.content ?? 'Document is no longer available.'}</pre><Button variant="outline" disabled={locked || !remote || remote.read_only} onClick={() => { if (remote) { setBase({ revision: latest.revision, content: remote.content }); setLatest(undefined); setStage(Stage.Edit); setError('') } }}>Use latest revision; keep my edits {document.name}</Button></section>}
    </> : <><p className="text-sm text-muted-foreground">{document.write_unsupported_reason || 'Read-only projection; use reviewed record operations, not raw Markdown imports.'}</p><pre className="max-h-64 overflow-auto whitespace-pre-wrap break-words">{document.content || 'Empty document.'}</pre>{document.record_mappings?.length ? <details><summary>Record mappings and fingerprints</summary><pre className="overflow-auto whitespace-pre-wrap">{JSON.stringify(document.record_mappings, null, 2)}</pre></details> : null}</>}
    {!editable && !!document.record_mappings?.length && <details><summary>Prepare reviewed record ingest</summary><BotMemoryReviewEditor bot={{ ...bot, revision }} readOnly={readOnly} kind="document" document={document.name} sources={document.record_mappings} onChange={onChange} /></details>}
    {error && <p role="alert" className="text-destructive">{error}</p>}
  </article>
}

function CorrectionEditor({ bot, record, readOnly, onChange }: BotMemoryCharterPanelProps & { record: MemoryRecord }) {
  const [replacement, setReplacement] = useState(record.snippet), [summary, setSummary] = useState(''), [source, setSource] = useState('')
  const [revision, setRevision] = useState(bot.revision), [stage, setStage] = useState<DocumentStage>(Stage.Edit)
  const [error, setError] = useState(''), [request, setRequest] = useState<CorrectionRequest>(), [accepted, setAccepted] = useState(''), [applied, setApplied] = useState(false)
  const [latest, setLatest] = useState<{ revision: number; record?: MemoryRecord }>()
  const locked = readOnly || stage === Stage.Saving
  const edit = () => { if (stage !== Stage.Conflict) setStage(Stage.Edit); setRequest(undefined) }
  const review = () => {
    if (!record.id || locked || stage === Stage.Conflict || !replacement.trim() || !summary.trim() || !source.trim()) return
    setRequest({ id: crypto.randomUUID(), expected_revision: revision, superseded_source: `memory:${record.id}`, replacement, goal_ids: [], evidence: { summary, source, observed_at: new Date().toISOString() } }); setStage(Stage.Review)
  }
  const submit = async () => {
    if (!request || locked || stage !== Stage.Review) return
    setStage(Stage.Saving); setError('')
    try { const result = await submitBotCorrection(bot, request); setAccepted(result.id); setStage(Stage.Saved); onChange?.() }
    catch (e) { setError(message(e)); setStage(e instanceof BotAPIError && e.status === 409 ? Stage.Conflict : Stage.Review) }
  }
  const compare = async () => {
    setStage(Stage.Saving); setError('')
    try { const [docs, health] = await Promise.all([getBotDocuments(bot), getBotMemoryHealth(bot)]); setLatest({ revision: docs.revision, record: health.snapshot.records.find(r => r.id === record.id) }) }
    catch (e) { setError(message(e)) } finally { setStage(Stage.Conflict) }
  }
  const reconcile = async () => {
    if (!accepted || locked) return
    setStage(Stage.Saving); setError('')
    try { const result = await reconcileBotCorrection(bot, accepted); setApplied(result.memory_applied); if (!result.memory_applied) setError('Server has not confirmed memory application.'); onChange?.() }
    catch (e) { setError(message(e)) } finally { setStage(Stage.Saved) }
  }
  return <section aria-label="Correction" className="space-y-3 rounded border border-border p-3">
    <h3>Correct memory {record.id}</h3><p>Original evidence is retained. A correction records an owner-reviewed intent; application is a separate action. It grants no permissions.</p>
    <pre className="whitespace-pre-wrap">{record.snippet}</pre>
    {!accepted ? <>
      <fieldset disabled={locked} className="space-y-2"><legend>Correction details</legend>
        <Textarea aria-label="Replacement" value={replacement} onChange={e => { setReplacement(e.target.value); edit() }} />
        <Input aria-label="Correction evidence" placeholder="What did you verify?" value={summary} onChange={e => { setSummary(e.target.value); edit() }} />
        <Input aria-label="Evidence source" placeholder="Evidence source" value={source} onChange={e => { setSource(e.target.value); edit() }} />
      </fieldset>
      {stage === Stage.Review ? <><p>Review replacement and evidence for revision {revision}:</p><pre className="whitespace-pre-wrap">{replacement}</pre><p>{summary} — {source}</p><Button disabled={locked} onClick={() => void submit()}>Confirm correction</Button></> : <Button disabled={locked || stage === Stage.Conflict || !replacement.trim() || !summary.trim() || !source.trim()} onClick={review}>Review correction</Button>}
      {stage === Stage.Conflict && <><p>Conflict: your replacement and evidence are preserved.</p><Button onClick={() => void compare()}>Reload and compare correction</Button></>}
      {latest && <><p>Latest source at revision {latest.revision}</p><pre className="whitespace-pre-wrap">{latest.record?.snippet || 'Source is unavailable in the current bounded snapshot.'}</pre><Button disabled={locked || !latest.record} onClick={() => { setRevision(latest.revision); setLatest(undefined); setRequest(undefined); setStage(Stage.Edit) }}>Use latest revision; keep correction</Button></>}
    </> : <><p role="status">{applied ? 'Memory correction applied.' : `Recorded for reconciliation (${accepted}); memory is not yet confirmed applied.`}</p>{!applied && <Button disabled={locked} onClick={() => void reconcile()}>Apply saved correction to memory</Button>}</>}
    {stage === Stage.Saving && <p role="status">Saving…</p>}{error && <p role="alert" className="text-destructive">{error}</p>}
  </section>
}

const Availability = { Available: 'available', Empty: 'empty', Degraded: 'degraded', Unsupported: 'unsupported' } as const
const KnowledgeActionLabel = { pin: 'Pin', unpin: 'Unpin', mark_obsolete: 'Mark obsolete derived note', review_conflict: 'Review conflict', restore: 'Restore' } as const
type KnowledgeDraft = { action: keyof typeof KnowledgeActionLabel; identity: KnowledgeIdentity; policy: number; journal?: string; head: KnowledgeIdentity | null }
const knowledgeKey = (identity: KnowledgeIdentity | null) => identity ? `${identity.path}:${identity.digest}:${identity.extraction_id}:${identity.revision}` : 'absent'
function LearnedKnowledge({ bot, readOnly, enabled = true, onChange }: BotMemoryCharterPanelProps) {
  const [page, setPage] = useState<KnowledgeRetentionPage>(), [tab, setTab] = useState<'active' | 'retired'>('active')
  const [loading, setLoading] = useState(true), [error, setError] = useState(''), [attempt, setAttempt] = useState(0)
  const [draft, setDraft] = useState<KnowledgeDraft>(), [reason, setReason] = useState(''), [stage, setStage] = useState<DocumentStage>(Stage.Edit)
  const [mutationError, setMutationError] = useState(''), [notice, setNotice] = useState('')
  const generation = useRef(0), read = useRef<AbortController | null>(null), mutation = useRef<AbortController | null>(null)
  const team = getActiveTeam()
  const load = async (cursor?: KnowledgeCursor) => {
    read.current?.abort(); const controller = new AbortController(); read.current = controller
    const current = ++generation.current
    setLoading(true); setError('')
    try {
      const value = await listBotKnowledgeRetention(bot, cursor, controller.signal)
      if (controller.signal.aborted || current !== generation.current || team !== getActiveTeam()) return
      setPage(previous => {
        if (!cursor || !previous) return value
        if (previous.metadata.revision !== value.metadata.revision) { setError('Retention changed. Refresh learned knowledge before continuing.'); return previous }
        const retired = new Map(previous.retired.map(item => [`${item.journal_id}:${knowledgeKey(item.identity)}`, item]))
        value.retired.forEach(item => retired.set(`${item.journal_id}:${knowledgeKey(item.identity)}`, item))
        return { ...value, needs_review: previous.needs_review || value.needs_review, retired: [...retired.values()] }
      })
    } catch (e) { if (!controller.signal.aborted && current === generation.current && team === getActiveTeam()) setError(e instanceof BotAPIError && e.status === 403 ? 'Access to learned knowledge is not authorized.' : 'Learned knowledge could not be evaluated. Retry when storage is available.') }
    finally { if (!controller.signal.aborted && current === generation.current && team === getActiveTeam()) setLoading(false) }
  }
  useEffect(() => {
    if (enabled) { setStage(previous => previous === Stage.Saving ? Stage.Conflict : previous); void load() }
    return () => { ++generation.current; read.current?.abort(); mutation.current?.abort() }
  }, [bot.id, bot.scope, enabled, attempt, team])
  const begin = (action: KnowledgeDraft['action'], identity: KnowledgeIdentity, retired?: KnowledgeRetirement) => {
    if (!page || readOnly || draft || loading || error) return
    setDraft({ action, identity: { ...identity }, policy: page.metadata.revision, journal: retired?.journal_id, head: page.metadata.entries?.find(entry => entry.identity.path === identity.path)?.identity ?? null })
    setReason(''); setStage(Stage.Edit); setMutationError(''); setNotice('')
  }
  const confirm = async () => {
    if (!draft || readOnly || !enabled || stage !== Stage.Review || !reason.trim() || loading || error || team !== getActiveTeam()) return
    const controller = new AbortController(); mutation.current = controller; setStage(Stage.Saving); setMutationError('')
    try {
      const common = { identity: draft.identity, expected_policy_revision: draft.policy, reason, confirmed: true }
      if (draft.action === 'restore') {
        const result = await restoreBotKnowledgeRetirement(bot, { ...common, journal_id: draft.journal!, expected_head: draft.head }, controller.signal)
        if (controller.signal.aborted || team !== getActiveTeam()) return
        if (result.needs_review || result.state !== 'committed') { setMutationError('New lesson needs retention review. Restore is not confirmed; refresh and review.'); setStage(Stage.Conflict); return }
      } else await updateBotKnowledgeRetention(bot, { ...common, action: draft.action }, controller.signal)
      if (controller.signal.aborted || team !== getActiveTeam()) return
      setDraft(undefined); setReason(''); setStage(Stage.Edit); setNotice('Learned knowledge change confirmed.'); setAttempt(n => n + 1); onChange?.()
    } catch (e) { if (!controller.signal.aborted && team === getActiveTeam()) { setMutationError(`${message(e)}. Draft retained; refresh and review before retrying.`); setStage(Stage.Conflict) } }
  }
  const entries = page?.metadata.entries ?? []
  const stale = !!draft && !!page && (draft.policy !== page.metadata.revision || (draft.action !== 'restore' ? !entries.some(entry => knowledgeKey(entry.identity) === knowledgeKey(draft.identity)) : knowledgeKey(entries.find(entry => entry.identity.path === draft.identity.path)?.identity ?? null) !== knowledgeKey(draft.head)))
  return <section aria-label="Learned knowledge" className="space-y-3 rounded border border-border bg-card p-4">
    <h2 className="font-semibold">Learned knowledge</h2><p className="text-sm text-muted-foreground">Committed learned files and retirement audit, separate from catalogue Memory Health. Unpinning does not remove other protections.</p>
    <Button variant="outline" disabled={loading || stage === Stage.Saving} onClick={() => setAttempt(n => n + 1)}>Refresh learned knowledge</Button>
    {loading && <p role="status">Loading learned knowledge…</p>}
    {error && <div role="alert">Learned knowledge unavailable: {error}<Button variant="outline" disabled={loading} onClick={() => setAttempt(n => n + 1)}>Retry learned knowledge</Button></div>}
    {page && !error && <>
      {page.availability && <p role={page.availability.status === Availability.Degraded ? 'alert' : 'status'}>{page.availability.status === Availability.Degraded ? 'Learned knowledge is currently unavailable. Do not rely on remembered preferences or procedures; provide necessary guidance.' : page.availability.status === Availability.Unsupported ? 'Learned knowledge availability is unsupported by this storage adapter.' : page.availability.status === Availability.Empty ? 'No committed learned knowledge yet.' : 'Learned knowledge is available.'} Evaluated: {page.availability.evaluated_at}</p>}
      <p>Policy {page.metadata.policy.name} · revision {page.metadata.revision} · {entries.length}/{page.metadata.policy.max_entries} active files · limit {page.metadata.policy.max_bytes} bytes</p>
      {page.needs_review && <p role="status">New lesson needs retention review</p>}
      <div role="tablist" aria-label="Learned knowledge views"><Button role="tab" aria-selected={tab === 'active'} variant="outline" onClick={() => setTab('active')}>Active</Button><Button role="tab" aria-selected={tab === 'retired'} variant="outline" onClick={() => setTab('retired')}>Retired</Button></div>
      {tab === 'active' ? <div role="tabpanel" aria-label="Active learned knowledge">{!entries.length && (!page.availability || page.availability.status === Availability.Empty) && <p>No learned knowledge yet</p>}{entries.map(entry => <article key={knowledgeKey(entry.identity)} className="space-y-2 rounded border border-border p-3"><h3>{entry.identity.path}</h3><p className="break-all">Digest: {entry.identity.digest} · extraction {entry.identity.extraction_id} · revision {entry.identity.revision}</p><p>Category: {entry.identity.path.split('/')[0]} · Protection: {entry.protection?.join(', ') || 'None'} · Successful uses: {entry.successful_uses} · Last used sequence: {entry.last_used_sequence}</p>{entry.owner_review && <p>Owner review: {entry.owner_review.action} — {entry.owner_review.reason} · policy {entry.owner_review.policy_revision}</p>}<Button variant="outline" disabled={readOnly || !!draft || loading} onClick={() => begin(entry.protection?.includes('pinned') ? 'unpin' : 'pin', entry.identity)}>{entry.protection?.includes('pinned') ? 'Unpin' : 'Pin'} {entry.identity.path}</Button>{entry.identity.path.startsWith('procedures/') && !entry.protection?.includes('failure_safety') && !entry.reviewed_policy?.obsolete_derived_note && <Button variant="outline" disabled={readOnly || !!draft || loading} onClick={() => begin('mark_obsolete', entry.identity)}>{KnowledgeActionLabel.mark_obsolete} {entry.identity.path}</Button>}{entry.protection?.includes('ambiguous_conflict') && <Button variant="outline" disabled={readOnly || !!draft || loading} onClick={() => begin('review_conflict', entry.identity)}>{KnowledgeActionLabel.review_conflict} {entry.identity.path}</Button>}{entry.reviewed_policy && <p>Retention decision: {entry.reviewed_policy.obsolete_derived_note ? 'Obsolete derived note' : 'Conflict reviewed'} — {entry.reviewed_policy.review.reason} · policy {entry.reviewed_policy.review.policy_revision}</p>}</article>)}</div> : <div role="tabpanel" aria-label="Retired learned knowledge">{!page.retired.length && <p>No retired learned knowledge.</p>}{page.retired.map(item => <article key={`${item.journal_id}:${knowledgeKey(item.identity)}`} className="space-y-2 rounded border border-border p-3"><h3>{item.identity.path}</h3><p className="break-all">Digest: {item.identity.digest} · retirement journal {item.journal_id}</p><p>Retired: {item.reason} · source sequence {item.source_sequence} · policy revision {item.policy_revision}</p><Button variant="outline" disabled={readOnly || !!draft || loading} onClick={() => begin('restore', item.identity, item)}>Restore {item.identity.path}</Button></article>)}{page.next && <Button variant="outline" disabled={loading || stage === Stage.Saving} onClick={() => void load(page.next)}>Load more retirements</Button>}</div>}
    </>}
    {draft && <section aria-label="Review learned knowledge change" className="space-y-2 rounded border border-border p-3"><h3>Review {KnowledgeActionLabel[draft.action]}</h3>{draft.action === 'mark_obsolete' && <p>Confirm this exact derived procedure note is obsolete. This makes it eligible for retention retirement; it does not delete it now or release pins, safety lessons, references or unresolved conflict protection. Unpinning requires a separate review.</p>}{draft.action === 'review_conflict' && <p>Confirm you reviewed the conflict for this exact learned file and record your decision in the reason. This clears only ambiguous conflict protection; pins and all other protections remain. It does not overwrite content or declare another lesson obsolete.</p>}<p className="break-all">{draft.identity.path} · digest {draft.identity.digest} · extraction {draft.identity.extraction_id} · revision {draft.identity.revision} · policy revision {draft.policy}</p>{draft.action === 'restore' && <p className="break-all">Expected current head: {draft.head?.digest ?? 'No active file at this path'}. Historical content will be protected; capacity may require review.</p>}<Input aria-label="Learned knowledge reason" value={reason} maxLength={1024} disabled={readOnly || stage === Stage.Saving} onChange={e => { setReason(e.target.value); setStage(Stage.Edit) }} />{stale && <p role="alert">This draft is stale. Cancel and review the current exact identity and policy revision.</p>}{mutationError && <p role="alert">{mutationError}</p>}{stage === Stage.Review ? <Button disabled={readOnly || stale || loading || !!error} onClick={() => void confirm()}>Confirm learned knowledge change</Button> : <Button disabled={readOnly || !reason.trim() || stale || loading || !!error || stage === Stage.Saving || stage === Stage.Conflict} onClick={() => setStage(Stage.Review)}>Review learned knowledge change</Button>}<Button variant="outline" disabled={stage === Stage.Saving} onClick={() => { setDraft(undefined); setReason(''); setMutationError(''); setStage(Stage.Edit) }}>Cancel learned knowledge change</Button>{stage === Stage.Conflict && !stale && !loading && !error && <Button variant="outline" onClick={() => { setStage(Stage.Edit); setMutationError('') }}>Review same exact request again</Button>}</section>}
    {notice && <p role="status">{notice}</p>}
  </section>
}

function Panel({ bot, readOnly, onChange, enabled = true }: BotMemoryCharterPanelProps) {
  const [documents, setDocuments] = useState<BotDocuments>(), [health, setHealth] = useState<BotMemoryHealth>()
  const [documentError, setDocumentError] = useState(''), [healthError, setHealthError] = useState('')
  const [documentAttempt, setDocumentAttempt] = useState(0), [healthAttempt, setHealthAttempt] = useState(0)
  const [correction, setCorrection] = useState<MemoryRecord>()
  const [healthLoading, setHealthLoading] = useState(true)
  const { id, scope } = bot
  useEffect(() => {
    if (!enabled) return
    const controller = new AbortController(); setDocumentError('')
    getBotDocuments({ id, scope }, controller.signal).then(value => { if (!controller.signal.aborted) setDocuments(value) }).catch(e => { if (!controller.signal.aborted) setDocumentError(message(e)) })
    return () => controller.abort()
  }, [id, scope, documentAttempt, enabled]) // Revision changes must not discard a local draft.
  useEffect(() => {
    if (!enabled) return
    const controller = new AbortController(); setHealthError(''); setHealthLoading(true)
    getBotMemoryHealth({ id, scope }, controller.signal).then(value => { if (!controller.signal.aborted) setHealth(value) }).catch(e => { if (!controller.signal.aborted) setHealthError(message(e)) }).finally(() => { if (!controller.signal.aborted) setHealthLoading(false) })
    return () => controller.abort()
  }, [id, scope, healthAttempt, enabled])
  return <section className="space-y-5 text-foreground">
    <h2 className="font-semibold">Memory &amp; persona documents</h2>
    <p className="text-sm text-muted-foreground">Descriptive prose never grants rights, changes tool policy, or confirms evidence. Current memory and goals are not historical persona snapshots.</p>
    {readOnly && <p>Read-only access. Changes require an authorized owner or administrator.</p>}
    {documentError ? <div role="alert">{documentError}<Button variant="outline" onClick={() => setDocumentAttempt(n => n + 1)}>Retry documents</Button></div> : !documents && <p role="status">Loading documents…</p>}
    {documents && <><p>Version {documents.version} · revision {documents.revision}</p>{!documents.documents.length && <p>No documents available.</p>}{documents.documents.map(document => <DocumentEditor key={document.name} bot={bot} document={document} revision={documents.revision} readOnly={readOnly} onChange={onChange} />)}</>}
    <LearnedKnowledge key={getActiveTeam() ?? 'personal'} bot={bot} readOnly={readOnly} enabled={enabled} onChange={onChange} />
    <section className="space-y-3"><h2 className="font-semibold">Memory Health</h2><Button variant="outline" disabled={healthLoading} onClick={() => setHealthAttempt(n => n + 1)}>{healthLoading ? 'Refreshing Memory Health…' : 'Refresh Memory Health'}</Button>
      {healthError ? <div role="alert">{healthError}<Button variant="outline" onClick={() => setHealthAttempt(n => n + 1)}>Retry Memory Health</Button></div> : !health && <p role="status">Loading Memory Health…</p>}
      {health && <><p>Evaluated: {health.snapshot.evaluated_at} · Scope: {health.scope}</p><p>Recommendations are review-only; never automatically applied.</p>{health.snapshot.truncated && <p role="status">Bounded snapshot: additional memory records are omitted.</p>}
        {!health.health.recommendations?.length && <p>No health recommendations.</p>}
        {health.health.recommendations?.map(item => <article key={item.id} className="rounded border border-border p-3"><h3>{item.title} · {item.severity}</h3><p>{item.description}</p><p>Source memory IDs: {item.memory_ids?.join(', ') || 'None'}</p><details><summary>Review recommendation data</summary><pre className="overflow-auto whitespace-pre-wrap">{JSON.stringify(item.card, null, 2)}</pre></details>{health.apply_supported && <details><summary>Prepare reviewed consolidation</summary><BotMemoryReviewEditor bot={{ ...bot, revision: documents?.revision ?? bot.revision }} readOnly={readOnly} kind="consolidate" sources={health.snapshot.records.flatMap(r => r.id && r.session_id && item.memory_ids?.includes(r.id) && health.snapshot.fingerprints[r.id] ? [{ id: r.id, session_id: r.session_id, expected_fingerprint: health.snapshot.fingerprints[r.id] }] : [])} onChange={onChange} /></details>}</article>)}
        {!health.snapshot.records.length && <p>No memory records yet.</p>}
        {health.snapshot.records.map((record, i) => <article key={record.id || i} className="space-y-2 rounded border border-border p-3"><pre className="whitespace-pre-wrap break-words">{record.snippet}</pre><p>ID: {record.id || 'Unavailable'} · Category: {record.category || 'Uncategorized'}</p><p>Session: {record.session_id || 'Unknown'} · Creator: {record.created_by || 'Unknown'}</p><p>Source: {record.path} · Created: {record.created_at || 'Unknown'}</p>{record.attribution && <details><summary>Provenance</summary><pre className="overflow-auto whitespace-pre-wrap">{JSON.stringify(record.attribution, null, 2)}</pre></details>}<Button variant="outline" disabled={readOnly || !record.id || !!correction} onClick={() => setCorrection(record)}>Correct {record.id || 'memory'}</Button></article>)}
      </>}
      {correction && <CorrectionEditor key={correction.id} bot={{ ...bot, revision: documents?.revision ?? bot.revision }} record={correction} readOnly={readOnly} onChange={onChange} />}
    </section>
  </section>
}

// Identity changes remount local state; ordinary revision refreshes preserve edits.
export default function BotMemoryCharterPanel(props: BotMemoryCharterPanelProps) {
  return <Panel key={`${props.bot.scope}:${props.bot.id}`} {...props} />
}
