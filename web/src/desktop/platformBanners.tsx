import { Button } from '@/components/ui/button'

/** The banner text over a chat whose platform sign-in expired. */
export function platformExpiredText(host: string): string {
  return `Your session on ${host} expired. Sign in again to continue.`
}

/** Shown under the chat toolbar while the platform sign-in is expired. */
export function PlatformExpiredBanner({ host, onSignIn }: { host: string; onSignIn?: () => void }) {
  return (
    <div role="status" className="flex shrink-0 items-center justify-between gap-3 border-b border-border bg-muted px-4 py-2 text-xs text-foreground">
      <span>{platformExpiredText(host)}</span>
      <Button size="sm" variant="outline" onClick={onSignIn}>Sign in again</Button>
    </div>
  )
}

/** The notice over a chat whose sign-in does not allow tools. */
export function platformNoToolsText(host: string): string {
  return `Tools are turned off for this sign-in to ${host}. Sign in again to let Astonish use tools (this needs an up-to-date platform).`
}

/** Shown under the chat toolbar while the sign-in lacks tool permission. */
export function PlatformNoToolsBanner({ host, onSignIn }: { host: string; onSignIn?: () => void }) {
  return (
    <div role="status" className="flex shrink-0 items-center justify-between gap-3 border-b border-border bg-muted px-4 py-2 text-xs text-foreground">
      <span>{platformNoToolsText(host)}</span>
      <Button size="sm" variant="outline" onClick={onSignIn}>Sign in again</Button>
    </div>
  )
}

/** The banner text over Apps while the sign-in lacks the apps scope. */
export function platformAppsScopeText(host: string): string {
  return `Apps needs a new sign-in to ${host}.`
}

/** Shown over Apps while the sign-in lacks the apps scope. */
export function PlatformAppsScopeBanner({ host, onSignIn }: { host: string; onSignIn?: () => void }) {
  return (
    <div role="status" className="flex shrink-0 items-center justify-between gap-3 border-b border-border bg-muted px-4 py-2 text-xs text-foreground">
      <span>{platformAppsScopeText(host)}</span>
      <Button size="sm" variant="outline" onClick={onSignIn}>Sign in again</Button>
    </div>
  )
}

/** The banner text over Apps when the platform does not offer them. */
export function platformAppsNotOfferedText(host: string): string {
  return `${host} does not offer Apps to the desktop app yet.`
}

/** Shown over Apps when the platform does not offer the apps scope. */
export function PlatformAppsNotOfferedBanner({ host }: { host: string }) {
  return (
    <div role="status" className="flex shrink-0 items-center justify-between gap-3 border-b border-border bg-muted px-4 py-2 text-xs text-foreground">
      <span>{platformAppsNotOfferedText(host)}</span>
    </div>
  )
}
