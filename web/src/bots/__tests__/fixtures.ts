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
  return { run: null, history: [], proposals: [], events: [], ...over }
}
