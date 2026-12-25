import { useState } from 'react'
import { AlertCircle, Loader2 } from 'lucide-react'

import { BotScope, createBot, type BotView } from '@/api/bots'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'

export interface NewBotDialogProps {
  onCreated: (bot: BotView) => void
  onCancel?: () => void
  /** Larger layout for the Bots home. */
  large?: boolean
}

const field = 'w-full rounded-lg border border-input bg-background px-3 py-2 text-sm text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring'

/** Name + "What should it do?" + scope; creates the Bot and hands it over. */
export default function NewBotDialog({ onCreated, onCancel, large }: NewBotDialogProps) {
  const [name, setName] = useState('')
  const [message, setMessage] = useState('')
  const [scope, setScope] = useState<BotScope>(BotScope.Personal)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const canCreate = !!name.trim() && !!message.trim() && !busy

  const submit = async (e: React.FormEvent) => {
    e.preventDefault()
    if (!canCreate) return
    setBusy(true)
    setError(null)
    try {
      const res = await createBot({ name: name.trim(), message: message.trim(), scope })
      onCreated(res.bot)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <form onSubmit={e => { void submit(e) }} className={cn('w-full space-y-3 rounded-2xl border border-border bg-card p-5', large ? 'max-w-xl' : 'max-w-md')} aria-label="New Bot">
      <h2 className={cn('font-semibold text-foreground', large ? 'text-lg' : 'text-sm')}>New Bot</h2>
      <label className="block space-y-1">
        <span className="text-xs font-medium text-muted-foreground">Name</span>
        <input className={field} value={name} onChange={e => setName(e.target.value)} placeholder="e.g. Expenses" aria-label="Name" />
      </label>
      <label className="block space-y-1">
        <span className="text-xs font-medium text-muted-foreground">What should it do?</span>
        <textarea className={cn(field, 'min-h-24 resize-y')} value={message} onChange={e => setMessage(e.target.value)} aria-label="What should it do?" placeholder="Describe its job in your own words" />
      </label>
      <label className="block space-y-1">
        <span className="text-xs font-medium text-muted-foreground">Scope</span>
        <select className={field} value={scope} onChange={e => setScope(e.target.value as BotScope)} aria-label="Scope">
          <option value={BotScope.Personal}>Personal</option>
          <option value={BotScope.Team}>Team</option>
        </select>
      </label>
      {error && (
        <p className="flex items-start gap-1.5 text-xs text-destructive" role="alert">
          <AlertCircle className="mt-0.5 size-3.5 shrink-0" aria-hidden /> {error}
        </p>
      )}
      <div className="flex justify-end gap-2">
        {onCancel && <Button type="button" variant="ghost" size="sm" onClick={onCancel}>Cancel</Button>}
        <Button type="submit" size="sm" disabled={!canCreate}>
          {busy && <Loader2 className="size-3.5 animate-spin" aria-hidden />} Create
        </Button>
      </div>
    </form>
  )
}
