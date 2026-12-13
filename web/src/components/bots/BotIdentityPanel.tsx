import { useCallback, useEffect, useState, type ReactNode } from 'react'
import ReactMarkdown from 'react-markdown'
import { ArrowLeft, Bot as BotIcon, Check, Copy, Pencil } from 'lucide-react'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { getBotVersion, listBotGoals, type Bot, type BotGoal, type BotVersion } from '@/api/bots'
import { getBotDocuments, type BotDocument, type BotDocuments } from '@/api/botMemory'
import { BotFileTargetKind, statBotFile, type BotFileEntry } from '@/api/botFiles'
import { listBotSkills, type BotSkill } from '@/api/botSkills'
import BotIdentityDocumentEditor from './BotIdentityDocumentEditor'
import type { BotPanelDepth } from './BotFileLibrary'

export const IdentityDocument = { Soul: 'SOUL.md', Identity: 'IDENTITY.md', User: 'USER.md', Charter: 'CHARTER.md', Memory: 'MEMORY.md' } as const
export type IdentityDocument = typeof IdentityDocument[keyof typeof IdentityDocument]
const CORE_DOCS: { name: IdentityDocument; label: string; description: string; gradient: string }[] = [
  { name: IdentityDocument.Soul, label: 'Soul', description: 'Personality and values', gradient: 'from-rose-600 to-orange-500' },
  { name: IdentityDocument.Identity, label: 'Identity', description: 'Who the Bot is', gradient: 'from-sky-600 to-cyan-500' },
  { name: IdentityDocument.User, label: 'User', description: 'What it knows about you', gradient: 'from-emerald-600 to-teal-500' },
  { name: IdentityDocument.Charter, label: 'Charter', description: 'Its job and boundaries', gradient: 'from-amber-600 to-yellow-500' },
  { name: IdentityDocument.Memory, label: 'Memory', description: 'Index of what it has learned', gradient: 'from-slate-700 to-blue-600' },
]
const INDEX_LABELS: Record<string, string> = { 'GOALS.md': 'Goals', 'people/INDEX.md': 'People', 'groups/INDEX.md': 'Groups', 'goals/INDEX.md': 'Goal notes', 'skills/INDEX.md': 'Skills', 'tasks/INDEX.md': 'Tasks', 'knowledge/INDEX.md': 'Knowledge' }
const EDITABLE = new Set<string>([IdentityDocument.Soul, IdentityDocument.Identity, IdentityDocument.User, IdentityDocument.Charter])
// Mirrors pkg/bot BotCriticalDocumentBytes (16 KiB) and BotMemoryBootstrapBytes (12 KiB).
const PROMPT_LIMIT_BYTES = { default: 16384, [IdentityDocument.Memory]: 12288 } as const
const promptLimit = (name: string) => name === IdentityDocument.Memory ? PROMPT_LIMIT_BYTES[IdentityDocument.Memory] : PROMPT_LIMIT_BYTES.default
const message = (e: unknown) => e instanceof Error ? e.message : String(e)
const size = (n?: number) => n === undefined ? '' : n < 1024 ? `${n} B` : `${(n / 1024).toFixed(1)} KB`
const shortDate = (v?: string) => { const d = v ? new Date(v) : undefined; return d && !Number.isNaN(d.getTime()) ? `${String(d.getMonth() + 1).padStart(2, '0')}.${String(d.getDate()).padStart(2, '0')}.${String(d.getFullYear()).slice(-2)}` : '' }
const preview = (text: string) => text.split('\n').map(l => l.replace(/^#+\s*/, '').trim()).filter(Boolean).join(' ')
const money = (minor: number) => minor ? (minor / 100).toFixed(2) : 'No limit'
const docLabel = (name: string) => CORE_DOCS.find(d => d.name === name)?.label || INDEX_LABELS[name] || name

type Load<T> = { data?: T; error?: string; loading: boolean }
function useLoad<T>(enabled: boolean, key: string, fn: (signal: AbortSignal) => Promise<T>): Load<T> & { retry: () => void } {
  const [state, setState] = useState<Load<T>>({ loading: enabled })
  const [attempt, setAttempt] = useState(0)
  useEffect(() => {
    if (!enabled) { setState({ loading: false }); return }
    const controller = new AbortController()
    setState(s => ({ ...s, loading: true, error: undefined }))
    Promise.resolve().then(() => fn(controller.signal)).then(data => { if (!controller.signal.aborted) setState({ data, loading: false }) }).catch(e => { if (!controller.signal.aborted) setState({ error: message(e), loading: false }) })
    return () => controller.abort()
  }, [enabled, key, attempt]) // eslint-disable-line react-hooks/exhaustive-deps
  return { ...state, retry: useCallback(() => setAttempt(v => v + 1), []) }
}

function Section({ title, children, note }: { title: string; children: ReactNode; note?: string }) {
  return <section aria-label={title} className="space-y-2"><h3 className="text-sm font-semibold">{title}</h3>{note && <p className="text-xs text-muted-foreground">{note}</p>}{children}</section>
}
function Facts<T>({ title, state, render }: { title: string; state: Load<T[]>; render: (item: T) => ReactNode }) {
  return <Section title={title}>{state.loading ? <Skeleton className="h-4 w-2/3" /> : state.error ? <p className="text-xs text-muted-foreground">Unavailable: {state.error}</p> : !state.data?.length ? <p className="text-xs text-muted-foreground">None yet</p> : <ul className="space-y-1 text-sm">{state.data.map((item, i) => <li key={i}>{render(item)}</li>)}</ul>}</Section>
}

export interface BotIdentityPanelProps { bot: Bot; readOnly: boolean; onNavigate?: (depth: BotPanelDepth, back?: () => void) => void; onChanged?: () => void }

/** Muse-style identity view: every file that shapes the Bot, plus the exact bootstrap text. */
export default function BotIdentityPanel({ bot, readOnly, onNavigate, onChanged }: BotIdentityPanelProps) {
  const hasHome = !!bot.home
  const key = `${bot.scope}/${bot.id}`
  const [reload, setReload] = useState(0)
  const docs = useLoad<BotDocuments>(hasHome, `${key}/${reload}`, s => getBotDocuments(bot, s))
  const names = docs.data?.documents.map(d => d.name).join('|') || ''
  const stats = useLoad<Record<string, BotFileEntry>>(hasHome && !!names, `${key}/${reload}/${names}`, async s => {
    const entries = await Promise.all((docs.data?.documents || []).map(d => statBotFile({ kind: BotFileTargetKind.Working, botId: bot.id, scope: bot.scope, path: d.name }, s).then(e => [d.name, e] as const).catch(() => undefined)))
    return Object.fromEntries(entries.filter((e): e is readonly [string, BotFileEntry] => !!e))
  })
  const version = useLoad<BotVersion>(true, `${key}/${bot.version}`, s => getBotVersion(bot.id, bot.version, bot.scope, s))
  const goals = useLoad<BotGoal[]>(true, `${key}/${reload}`, s => listBotGoals(bot.id, bot.scope, s).then(r => r.goals || []))
  const skills = useLoad<BotSkill[]>(true, `${key}/${reload}`, s => listBotSkills(bot, s).then(r => r.skills || []))
  const [selected, setSelected] = useState<string>()
  const [editing, setEditing] = useState(false)
  const [copied, setCopied] = useState(false)
  const back = useCallback(() => { setSelected(undefined); onNavigate?.('root') }, [onNavigate])
  const open = (name: string) => { setSelected(name); onNavigate?.('detail', () => setSelected(undefined)) }
  const persona = version.data?.persona
  const avatar = persona?.avatar && /^(https?:|data:image\/)/.test(persona.avatar) ? persona.avatar : undefined
  const header = <header className="flex items-center gap-3">
    {avatar ? <img src={avatar} alt="" className="h-12 w-12 rounded-2xl object-cover" /> : <span className="flex h-12 w-12 items-center justify-center rounded-2xl bg-muted"><BotIcon aria-hidden="true" className="h-6 w-6" /></span>}
    <div className="min-w-0"><h2 className="truncate text-base font-semibold">{bot.name}</h2>
      <p className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground"><Badge variant="secondary" className="capitalize">{bot.status}</Badge>{persona && [persona.language, persona.timezone].filter(Boolean).join(' · ')}</p></div>
  </header>
  const doc = selected ? docs.data?.documents.find(d => d.name === selected) : undefined
  if (doc) {
    const stat = stats.data?.[doc.name]
    const editable = !readOnly && !doc.read_only && EDITABLE.has(doc.name)
    return <div className="space-y-4 p-4">
      <div className="flex items-center justify-between gap-2"><Button variant="ghost" size="sm" onClick={back}><ArrowLeft className="h-4 w-4" />Back to identity</Button>
        {editable && <Button size="sm" variant="outline" onClick={() => setEditing(true)}><Pencil className="h-4 w-4" />Edit</Button>}</div>
      <div><h2 className="text-base font-semibold">{docLabel(doc.name)}</h2><p className="text-xs text-muted-foreground">{[doc.name, shortDate(stat?.modified_at), size(stat?.size_bytes)].filter(Boolean).join(' · ')}</p></div>
      {!editable && doc.write_unsupported_reason && <p className="text-xs text-muted-foreground">{doc.write_unsupported_reason}</p>}
      <article aria-label={`${doc.name} content`} className="prose prose-sm dark:prose-invert max-w-none break-words">{doc.content.trim() ? <ReactMarkdown>{doc.content}</ReactMarkdown> : <p>Empty document.</p>}</article>
      {editing && docs.data && <BotIdentityDocumentEditor bot={bot} document={doc} label={docLabel(doc.name)} revision={docs.data.revision} open={editing} onClose={() => setEditing(false)} onSaved={() => { setReload(v => v + 1); onChanged?.() }} />}
    </div>
  }
  const core = CORE_DOCS.map(meta => ({ meta, doc: docs.data?.documents.find(d => d.name === meta.name) }))
  const indexes = (docs.data?.documents || []).filter(d => !CORE_DOCS.some(c => c.name === d.name))
  const autonomy = version.data?.autonomy
  const crons = (version.data?.triggers || []).filter(t => t.kind === 'cron')
  const channels = (version.data?.delivery.bindings || []).map(b => b.channel)
  return <div className="space-y-6 p-4">
    {header}
    {!hasHome ? <p role="status" className="text-sm text-muted-foreground">Home is not prepared yet. Identity files appear after the first run.</p>
      : docs.error ? <div role="alert" className="space-y-2 text-sm"><p>Identity unavailable: {docs.error}</p><Button size="sm" variant="outline" onClick={docs.retry}>Retry</Button></div>
      : <>
        <Section title="Identity" note="These files shape who the Bot is. They are loaded into every conversation.">
          <div className="grid grid-cols-2 gap-3">{docs.loading && !docs.data ? CORE_DOCS.map(d => <Skeleton key={d.name} className="h-[140px] rounded-2xl" />) : core.map(({ meta, doc }) => {
            const stat = stats.data?.[meta.name]
            const trimmed = (stat?.size_bytes ?? 0) > promptLimit(meta.name)
            return <button key={meta.name} disabled={!doc} onClick={() => open(meta.name)} aria-label={`${meta.label} ${meta.name}`} className={`relative flex min-h-[140px] flex-col justify-between overflow-hidden rounded-2xl bg-gradient-to-br ${meta.gradient} p-3 text-left text-white shadow-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-60`}>
              <span><span className="block text-xs font-semibold uppercase tracking-wide">{meta.label}</span><span className="block text-[11px] text-white/80">{meta.description}</span></span>
              <span className="my-2 line-clamp-3 text-xs text-white/90">{doc?.content.trim() ? preview(doc.content) : 'Empty'}</span>
              <span className="space-y-1"><span className="block rounded bg-black/20 px-1.5 py-0.5 text-[10px] w-fit">In every conversation</span>
                {trimmed && <span className="block text-[10px] text-white/90">Trimmed to {promptLimit(meta.name) / 1024} KB in prompt</span>}
                <span className="flex justify-between font-mono text-[11px] text-white/80"><span>{shortDate(stat?.modified_at)}</span><span>{size(stat?.size_bytes)}</span></span></span>
            </button>
          })}</div>
        </Section>
        {indexes.length > 0 && <Section title="Knowledge indexes" note="Read on demand: the Bot opens these files only when it needs them.">
          <ul className="divide-y divide-border rounded-lg border border-border">{indexes.map(d => <li key={d.name}><button onClick={() => open(d.name)} className="flex w-full items-center justify-between gap-2 px-3 py-2 text-left text-sm hover:bg-background focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring">
            <span className="min-w-0"><span className="block font-medium">{docLabel(d.name)}</span><span className="block truncate text-xs text-muted-foreground">{d.name}</span></span><Badge variant="outline">Read on demand</Badge></button></li>)}</ul>
        </Section>}
        {docs.data?.bootstrap_prompt !== undefined && <Section title="What the model receives" note="Exact bounded text injected before every Bot run. Other files are read only when the Bot asks for them.">
          <details className="rounded-lg border border-border"><summary className="cursor-pointer px-3 py-2 text-sm">Show bootstrap text</summary>
            <div className="space-y-2 border-t border-border p-3"><Button size="sm" variant="outline" onClick={() => { void navigator.clipboard?.writeText(docs.data?.bootstrap_prompt || '').then(() => setCopied(true)) }}>{copied ? <><Check className="h-4 w-4" />Copied</> : <><Copy className="h-4 w-4" />Copy</>}</Button>
              <pre aria-label="Bootstrap text" className="max-h-96 overflow-auto whitespace-pre-wrap break-words text-xs">{docs.data.bootstrap_prompt || '(empty)'}</pre></div>
          </details>
        </Section>}
      </>}
    <section aria-label="How it works" className="space-y-4 border-t border-border pt-4"><h3 className="text-sm font-semibold">How it works</h3>
      <Section title="Autonomy">{version.loading ? <Skeleton className="h-4 w-2/3" /> : version.error || !autonomy ? <p className="text-xs text-muted-foreground">Unavailable{version.error ? `: ${version.error}` : ''}</p> : <dl className="grid grid-cols-2 gap-x-3 gap-y-1 text-sm">
        <dt className="text-muted-foreground">Level</dt><dd className="capitalize">{autonomy.level}</dd>
        <dt className="text-muted-foreground">Contact people</dt><dd>{autonomy.can_contact_people ? 'Yes' : 'No'}</dd>
        <dt className="text-muted-foreground">Publish</dt><dd>{autonomy.can_publish ? 'Yes' : 'No'}</dd>
        <dt className="text-muted-foreground">Spend per run</dt><dd>{money(autonomy.max_spend_per_run_minor)}</dd>
        <dt className="text-muted-foreground">Spend per month</dt><dd>{money(autonomy.max_spend_per_month_minor)}</dd></dl>}</Section>
      <Facts title="Goals" state={goals} render={(g: BotGoal) => <>{g.title} <span className="text-xs text-muted-foreground">· {g.status}{g.due_at ? ` · due ${new Date(g.due_at).toLocaleDateString()}` : ''}</span></>} />
      <Facts title="Skills" state={skills} render={(s: BotSkill) => <>{s.title} <span className="text-xs text-muted-foreground">· {s.status} · rev {s.revision}</span></>} />
      <Facts title="Schedules" state={{ ...version, data: version.data ? crons : undefined }} render={t => <div><span className="font-mono text-xs">{t.cron}{t.timezone ? ` (${t.timezone})` : ''}</span> <Badge variant="outline">{t.enabled ? 'Enabled' : 'Disabled'}</Badge><p className="line-clamp-2 text-xs text-muted-foreground">{t.instructions}</p></div>} />
      <Section title="Delivery">{version.loading ? <Skeleton className="h-4 w-1/2" /> : version.error || !version.data ? <p className="text-xs text-muted-foreground">Unavailable</p> : <p className="text-sm">Notify: {version.data.delivery.notify || 'default'}{channels.length ? ` · Channels: ${channels.join(', ')}` : ' · No channels'}</p>}</Section>
    </section>
  </div>
}
