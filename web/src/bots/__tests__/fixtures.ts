import type { BotTeamView, BotView } from '@/api/bots'
import type { CodeProcessRun } from '@/api/code'

const now = new Date().toISOString()

export function makeBot(over: Partial<BotView> = {}): BotView {
  return {
    id: 'b1', ownerId: 'u1', name: 'Scout', description: '', sessionId: 'sess-b1', packId: 'assistant',
    status: 'active', avatar: '', pinned: false, createdAt: now, updatedAt: now, scope: 'personal',
    session: { id: 'sess-b1', title: 'Scout', status: 'running', createdAt: now, updatedAt: now },
    ...over,
  }
}

export function makeRun(over: Partial<CodeProcessRun> = {}): CodeProcessRun {
  return {
    id: 'r1', version: 2,
    pack: { id: 'assistant', name: 'Assistant', version: '1', digest: 'd', roles: [{ id: 'researcher', name: 'Researcher', description: 'Finds things' }], kinds: [], rules: '' },
    request: 'help', track: 'standard', flags: [], feature: '', featureDir: '',
    status: 'running', waitingUser: false, items: [],
    roles: { researcher: { sessionId: 'role-sess', status: 'running', usage: { inputTokens: 1000, outputTokens: 500, seconds: 3 }, turns: 2 } },
    handoffs: [], refusals: [], inbox: 0, orchTurns: 1, usage: { inputTokens: 0, outputTokens: 0, seconds: 0 },
    delivered: false, standalone: false, startedAt: now, updatedAt: now,
    ...over,
  } as CodeProcessRun
}

export function makeTeam(over: Partial<BotTeamView> = {}): BotTeamView {
  return { run: null, history: [], proposals: [], events: [], lead: { provider: '', model: '', effectiveProvider: '', effectiveModel: '' }, ...over }
}

type Item = CodeProcessRun['items'][number]
type Work = NonNullable<CodeProcessRun['works']>[number]

export function makeItem(id: string, work: string | undefined, status: Item['status'] = 'open', title = id): Item {
  return { id, kind: 'TASK', title, owner: 'researcher', status, docs: [], loops: 0, ...(work ? { work } : {}) } as Item
}

export function makeWork(id: string, over: Partial<Work> = {}): Work {
  return { id, title: id[0].toUpperCase() + id.slice(1) + ' trip', status: 'active', open: 1, done: 0, total: 1, roles: [], createdAt: now, updatedAt: now, ...over }
}

/** Two active works (lisbon, porto) and one item without a work (General). */
export function makeWorksRun(over: Partial<CodeProcessRun> = {}): CodeProcessRun {
  return makeRun({
    items: [makeItem('TK-1', 'lisbon', 'active', 'Plan Lisbon'), makeItem('TK-2', 'porto', 'open', 'Plan Porto'), makeItem('TK-3', undefined, 'done', 'Old task')],
    works: [
      makeWork('lisbon', { roles: ['researcher'] }),
      makeWork('porto'),
    ],
    roles: { researcher: { sessionId: 'role-sess', sessions: { lisbon: 'role-lisbon' }, work: 'lisbon', status: 'idle', usage: { inputTokens: 1, outputTokens: 1, seconds: 1 }, turns: 1 } },
    ...over,
  })
}

/** n done works, each with one done item. */
export function makeDoneWorksRun(n: number): CodeProcessRun {
  const works = Array.from({ length: n }, (_, i) => makeWork(`w${i + 1}`, { title: `Work ${i + 1}`, status: 'done', open: 0, done: 1, total: 1 }))
  return makeRun({ works, items: works.map(w => makeItem(`TK-${w.id}`, w.id, 'done')) })
}
