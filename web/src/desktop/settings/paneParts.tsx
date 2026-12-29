import { type ReactNode } from 'react'
import { Loader2, RotateCcw } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Skeleton } from '@/components/ui/skeleton'

/** The message of an unknown thrown value. */
export function errorText(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

/** An inline error with an optional Retry button. */
export function PaneError({ message, onRetry }: { message: string; onRetry?: () => void }) {
  return (
    <div role="alert" className="space-y-2 rounded-xl border border-destructive/30 bg-destructive/10 p-3 text-sm text-destructive">
      <p>{message}</p>
      {onRetry && <Button size="sm" variant="outline" onClick={onRetry}><RotateCcw className="size-3.5" aria-hidden /> Retry</Button>}
    </div>
  )
}

/** The loading placeholder of a pane. */
export function PaneLoading() {
  return <div aria-label="Loading" className="space-y-2"><Skeleton className="h-14" /><Skeleton className="h-14" /></div>
}

/** A dashed empty-state box. */
export function PaneEmpty({ children }: { children: ReactNode }) {
  return <div className="rounded-xl border border-dashed border-border p-6 text-center text-sm text-muted-foreground">{children}</div>
}

export interface ConfirmDialogProps {
  open: boolean
  title: string
  description: string
  confirmLabel: string
  busy?: boolean
  error?: string | null
  onConfirm: () => void
  onCancel: () => void
}

/** A destructive confirmation dialog. */
export function ConfirmDialog({ open, title, description, confirmLabel, busy, error, onConfirm, onCancel }: ConfirmDialogProps) {
  return (
    <Dialog open={open} onOpenChange={o => { if (!o && !busy) onCancel() }}>
      <DialogContent showCloseButton={false}>
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{description}</DialogDescription>
        </DialogHeader>
        {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
        <DialogFooter>
          <Button variant="outline" onClick={onCancel} disabled={busy}>Cancel</Button>
          <Button variant="destructive" onClick={onConfirm} disabled={busy}>
            {busy && <Loader2 className="size-3.5 animate-spin" aria-hidden />} {confirmLabel}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/** The note shown under panes whose changes reach running sessions. */
export const NEXT_TURN_NOTE = 'Changes apply on the next turn; idle sessions restart automatically.'
