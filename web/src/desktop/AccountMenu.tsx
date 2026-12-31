import { useState } from 'react'
import { Loader2, LogOut } from 'lucide-react'

import { cn } from '@/lib/utils'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { hostOf, PlatformState, type PlatformInfo } from './localPlatform'
import { PILL } from './TitleBar'

export interface AccountMenuProps {
  platform: PlatformInfo
  onSignOut: () => Promise<void>
  /** Opens the Connect dialog pre-filled; without it "Sign in again" is disabled. */
  onReconnect?: () => void
}

/** Up to two initials from the name, else the email. */
export function initialsOf(name: string | undefined, email: string | undefined): string {
  const words = (name ?? '').trim().split(/\s+/).filter(Boolean)
  if (words.length >= 2) return (words[0][0] + words[1][0]).toUpperCase()
  if (words.length === 1) return words[0].slice(0, 2).toUpperCase()
  return (email ?? '?').slice(0, 1).toUpperCase()
}

/**
 * The signed-in account in the title bar: an avatar with the initials; its
 * menu shows the identity, org / team, server and Sign out. An expired
 * session shows "Sign in again".
 */
export default function AccountMenu({ platform, onSignOut, onReconnect }: AccountMenuProps) {
  const [confirming, setConfirming] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const host = hostOf(platform.url ?? '')

  if (platform.state === PlatformState.Expired) {
    return (
      <button type="button" className={cn(PILL, 'border border-[color:var(--border-soft)] text-foreground hover:bg-[color:var(--item-hover)]')}
        title={`Your session on ${host} has expired`} disabled={!onReconnect} onClick={onReconnect}>
        <span className="size-1.5 shrink-0 rounded-full bg-[color:var(--warning)]" aria-hidden />
        Sign in again
      </button>
    )
  }

  const signOut = async () => {
    setBusy(true)
    setError(null)
    try {
      await onSignOut()
      setConfirming(false)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const orgTeam = [platform.org, platform.team].filter(Boolean).join(' / ')
  const server = [host, platform.serverVersion].filter(Boolean).join(' · ')
  return (
    <>
      <DropdownMenu modal={false}>
        <DropdownMenuTrigger asChild>
          <button type="button" aria-label={`Account: ${platform.email ?? ''}`} title={platform.email}
            className="inline-flex size-7 shrink-0 items-center justify-center rounded-full outline-none transition hover:ring-2 hover:ring-[color:var(--border-soft)] focus-visible:ring-2 focus-visible:ring-ring/50 data-[state=open]:ring-2 data-[state=open]:ring-[color:var(--border-soft)]">
            <span className="inline-flex size-6 items-center justify-center rounded-full bg-primary text-[10px] font-semibold text-primary-foreground" aria-hidden>
              {initialsOf(platform.displayName, platform.email)}
            </span>
          </button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end" className="min-w-56">
          <DropdownMenuItem disabled className="flex-col items-start gap-0 opacity-100 data-[disabled]:opacity-100">
            {platform.displayName && <span className="font-medium text-foreground">{platform.displayName}</span>}
            <span className="text-muted-foreground">{platform.email}</span>
          </DropdownMenuItem>
          {orgTeam && <DropdownMenuItem disabled className="data-[disabled]:opacity-100 text-muted-foreground">{orgTeam}</DropdownMenuItem>}
          {server && <DropdownMenuItem disabled className="data-[disabled]:opacity-100 text-muted-foreground">{server}</DropdownMenuItem>}
          <DropdownMenuSeparator />
          <DropdownMenuItem onSelect={() => { setError(null); setConfirming(true) }}>
            <LogOut aria-hidden /> Sign out…
          </DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
      <Dialog open={confirming} onOpenChange={o => { if (!busy) setConfirming(o) }}>
        <DialogContent className="sm:max-w-sm">
          <DialogHeader>
            <DialogTitle>Sign out?</DialogTitle>
            <DialogDescription>Sign out of {host}? Local projects are not affected.</DialogDescription>
          </DialogHeader>
          {error && <p role="alert" className="text-sm text-destructive">{error}</p>}
          <DialogFooter>
            <Button variant="ghost" disabled={busy} onClick={() => setConfirming(false)}>Cancel</Button>
            <Button variant="destructive" disabled={busy} onClick={() => { void signOut() }}>
              {busy && <Loader2 className="animate-spin" aria-hidden />} {busy ? 'Signing out…' : 'Sign out'}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}
