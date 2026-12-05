// Dev-only fixture: no Bot API calls or real owner decisions.
import { createRoot } from 'react-dom/client'
import { BotReviewCard } from '@/components/bots/BotReviewCard'
import { type Bot, type BotApproval } from '@/api/bots'
import '@/index.css'

const bot = { id: 'fixture-bot', scope: 'personal', status: 'active', version: 1 } as Bot
const approval: BotApproval = { id: 'fixture-action', run_id: 'fixture-run', version: 1, action_digest: 'fixture-digest', status: 'pending', expires_at: '2099-01-01', action: {} }
const examples = [
  { tool: 'skill_lookup', effect: 'unknown', arguments: { name: 'verify-live-with-drill' } },
  { tool: 'browser_resize', effect: 'unknown', arguments: { width: 1440, height: 900 } },
  { tool: 'future_tool', effect: 'unknown', arguments: { target_path: '/tmp/report.txt', password: 'SECRET_FIXTURE' } },
]

createRoot(document.getElementById('root')!).render(<main className="mx-auto max-w-2xl bg-background p-6 text-foreground">
  <h1 className="text-xl font-semibold">Bot approval presentation fixture</h1>
  <p>Read-only saved actions; no Bot is modified.</p>
  {examples.map((action, index) => <BotReviewCard key={index} bot={bot} approval={{ ...approval, id: `${approval.id}-${index}`, action }} readOnly onChange={() => {}} />)}
</main>)
