import StudioChat from '../../components/StudioChat'
import BotArtifactView from '../../components/bots/BotArtifactView'
import { useBotArtifactLibrary } from '../../components/bots/useBotArtifactLibrary'
import type { Bot as BotDTO } from '../../api/bots'
import { createRoot } from 'react-dom/client'
import { useState } from 'react'
import '../../index.css'
import { BotFilesWorkspaceShell, BotLibraryStatus, type BotLibraryEntry } from '../../components/bots/BotFileLibrary'
const fixtureReadyAt = new Date().toISOString()
const entries: BotLibraryEntry[] = [{ id: 'capture-one', filename: 'capture.png', title: 'Capture', relativePath: 'generated/run-one/capture.png', size: 2048, readyAt: fixtureReadyAt }, { id: 'capture-two', filename: 'capture.png', title: 'Capture revised', relativePath: 'generated/run-two/capture.png', size: 4096, readyAt: fixtureReadyAt }]
let png = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a24sAAAAASUVORK5CYII='
const ids = { bot: '11111111-1111-4111-8111-111111111111', home: '22222222-2222-4222-8222-222222222222', session: '33333333-3333-4333-8333-333333333333', run: '44444444-4444-4444-8444-444444444444', artifact: '55555555-5555-4555-8555-555555555555' }
const bot: BotDTO = { id: ids.bot, home_session_id: ids.session, home: { id: ids.home, bot_id: ids.bot, scope: 'personal', backend: 'docker', storage_key: '', revision: 1 }, scope: 'personal', owner_id: 'owner', name: 'Watcher', status: 'active', version: 1, revision: 1, created_at: '', updated_at: '' }
let output: ReadableStreamDefaultController<Uint8Array> | undefined
let row = 0
let restored = false
const artifact = { id: ids.artifact, home_id: ids.home, relative_path: 'generated/run-one/capture.png', sha256: '', size_bytes: atob(png).length, media_type: 'image/png', title: 'Capture' }
let ready: import('../../api/botFiles').BotArtifactReady
let records: import('../../api/botFiles').BotArtifactRecord[] = []
const encode = new TextEncoder()
function emit(type: string, data: Record<string, unknown>) {
  row++
  const cursor = `${ids.session}:${row}`
  output?.enqueue(encode.encode(`id: ${cursor}\nevent: ${type}\ndata: ${JSON.stringify({ ...data, _projection: { session_id: ids.session, run_id: ids.run, event_id: `${ids.session}/row-${row}/0`, cursor } })}\n\n`))
}
async function installArtifactFixture() {
 const contract = await (await fetch('/src/test/fixtures/bot-artifact-contract.json')).json()
 png = contract.bytes
 const bytes = Uint8Array.from(atob(png), c => c.charCodeAt(0))
 Object.assign(artifact, contract.ready.artifact)
 artifact.sha256 = Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256', bytes)), c => c.toString(16).padStart(2, '0')).join('')
 ready = contract.ready
 const publication = { schema_version: 1, bot_id: ids.bot, run_id: ids.run, home_id: ids.home, home_session_id: ids.session, report_sequence: 1, event_id: 'accepted-fixture', summary: 'I captured the page so you can review its layout.', artifacts: [{ ...artifact, preview: 'download' }] }
 const register = () => { records = contract.page.artifacts.map((r: import('../../api/botFiles').BotArtifactRecord) => ({ ...r })) }
 restored = new URLSearchParams(location.search).get('restore') === '1'
 if (restored) register()
 const original = window.fetch.bind(window)
 window.fetch = async (input, init) => {
  const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url
  if (!url.includes('/api/')) return original(input, init)
  if (url.includes('/events')) return new Response(new ReadableStream<Uint8Array>({ start(controller) {
    output = controller; row = 0
    if (restored && new URLSearchParams(location.search).has('accepted')) { emit('text', { text: 'Independent Employee observation', invocationId: 'earlier' }); emit('bot_file_publication', publication); emit('user_message', { text: 'Next question', eventId: 'next-user' }) }
    else if (restored) emit('bot_artifact_ready_v1', ready as unknown as Record<string, unknown>)
    const cursor = `${ids.session}:${row}`
    controller.enqueue(encode.encode(`id: ${cursor}\nevent: replay_complete\ndata: {"persisted":true}\n\n`))
    init?.signal?.addEventListener('abort', () => { try { controller.close() } catch {} })
  } }), { headers: { 'Content-Type': 'text/event-stream' } })
  if (url.includes('/artifacts/') && url.includes('/preview')) return new Response(bytes, { headers: { 'Content-Type': 'image/png' } })
  if (url.includes('/download') && !url.includes('/download-ticket')) return new Response(bytes, { headers: { 'Content-Type': 'image/png', 'Content-Disposition': 'attachment; filename="capture.png"' } })
  if (url.includes('/download-ticket')) return new Response(JSON.stringify({ url: url.replace('/download-ticket', '/download') }))
  if (url.includes('/artifacts?')) return new Response(JSON.stringify({ artifacts: records }))
  return new Response(JSON.stringify(url.includes('/providers') ? [] : {}))
 }
 Object.assign(window, { artifactFixture: {
  ready: () => { register(); emit('bot_artifact_ready_v1', ready as unknown as Record<string, unknown>); emit('bot_artifact_ready_v1', ready as unknown as Record<string, unknown>) },
  review: () => { records = records.map(r => ({ ...r, review_state: 'failed', review_revision: 2, review_summary: 'Inspection unavailable' })); window.dispatchEvent(new CustomEvent('astonish:bot-files-refresh', { detail: { botId: ids.bot } })) },
  revision: () => { const id = '66666666-6666-4666-8666-666666666666'; const a = { ...artifact, id, title: 'Capture revised', relative_path: 'generated/run-two/capture.png' }; const revised = { ...ready, artifact_id: id, event_id: `bot-artifact-ready:${id}`, sequence: 2, artifact: a }; records.push({ ...records[0], ...a, sequence: 2, supersedes_id: ids.artifact }); emit('bot_artifact_ready_v1', revised as unknown as Record<string, unknown>) },
  final: () => { register(); emit('text', { text: 'Independent Employee observation', invocationId: 'earlier' }); emit('bot_file_publication', publication); emit('bot_file_publication', publication) },
  next: () => emit('user_message', { text: 'Next question', eventId: 'next-user' }),
  expected: { id: ids.artifact, sha256: artifact.sha256, bytes: Array.from(bytes) }
 } })
}
function ArtifactFixture() {
 const library = useBotArtifactLibrary(bot, 0)
 return <main className="flex h-dvh flex-col"><BotFilesWorkspaceShell name="Watcher" identity={ids.home} entries={library.artifacts.map(a => ({ id: a.id, filename: 'capture.png', title: a.title, relativePath: a.relative_path, size: a.size_bytes || 0, readyAt: a.ready_at, mediaType: a.media_type }))} status={library.status} error={library.error} onRetry={library.retry} onOpen={library.onOpen} onClose={library.onClose} renderPreview={entry => { const a = library.artifacts.find(a => a.id === entry.id)!; return <BotArtifactView artifact={a} botId={ids.bot} scope="personal" reviewState={a.review_state} reviewSummary={a.review_summary} /> }}><StudioChat theme={new URLSearchParams(location.search).get('theme') || 'dark'} initialSessionId={ids.session} hideSidebar botThread={{ artifacts: library.artifacts, botId: ids.bot, homeId: ids.home, scope: 'personal', readOnly: false, onSend: async () => {}, onArtifactsChange: library.refresh }} /></BotFilesWorkspaceShell></main>
}
function Fixture() {
  const params = new URLSearchParams(location.search)
  const [state, setState] = useState(params.get('state') || 'closed')
  document.documentElement.classList.toggle('dark', params.get('theme') !== 'light')
  const status = state === 'loading' ? BotLibraryStatus.Loading : state === 'error' ? BotLibraryStatus.Error : state === 'deleted' ? BotLibraryStatus.Unavailable : BotLibraryStatus.Ready
  return <main className="flex h-dvh flex-col"><BotFilesWorkspaceShell name="Watcher" identity="fixture-home" entries={['populated', 'preview', 'error', 'read-only', 'deleted'].includes(state) ? entries : []} status={status} error="Connection interrupted" readOnly={state === 'read-only'} onRetry={() => setState('populated')} renderPreview={entry => <p>Immutable preview: {entry.id}</p>}><div className="flex min-h-0 flex-1 flex-col p-4"><div className="flex-1 overflow-y-auto">Conversation stays here</div><textarea aria-label="Conversation message" className="rounded border border-border bg-card p-3" /></div></BotFilesWorkspaceShell></main>
}
// Source fixture only: never imported by application entry points or shipped routing.
if (import.meta.env.DEV) {
 const params = new URLSearchParams(location.search)
 document.documentElement.classList.toggle('dark', params.get('theme') !== 'light')
 if (params.has('artifact-events')) void installArtifactFixture().then(() => createRoot(document.getElementById('root')!).render(<ArtifactFixture />))
 else createRoot(document.getElementById('root')!).render(<Fixture />)
}
