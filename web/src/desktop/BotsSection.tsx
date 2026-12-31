// The Bots section (Desktop P5d): the web's own Bots screen over the engine
// gateway (/api/studio/bots/* → /local/v1/remote-bots/*). URL navigation
// becomes local state; a sign-in without the bots scope shows a banner
// instead of the roster.
import { useEffect, useState } from 'react'

import BotsApp from '@/bots/BotsApp'
import { BOTS_SCOPE, PlatformState, scopeAccess, ScopeAccess, type PlatformInfo } from './localPlatform'
import { PlatformExpiredBanner, PlatformNotOfferedBanner, PlatformScopeBanner } from './platformBanners'
import { SCOPE_MISSING_EVENT, scopeOfEvent } from './studioRouter'

const FEATURE = 'Bots'
const BOT_PATH = /^\/bots\/(personal|team)\/(.+)$/

export interface BotsSectionProps {
  theme: 'dark' | 'light'
  platform: PlatformInfo | null
  host: string
  /** The active team; the roster reloads when it changes. */
  teamKey: string
  onSignIn: () => void
  /** A Bots call was refused for a missing bots scope. */
  onScopeMissing?: () => void
}

/** The Bot id of a BotsApp navigation path ('' for the home). */
export function parseBotPath(path: string): string {
  const m = path.match(BOT_PATH)
  if (!m) return ''
  try {
    return decodeURIComponent(m[2])
  } catch {
    return ''
  }
}

export default function BotsSection({ theme, platform, host, teamKey, onSignIn, onScopeMissing }: BotsSectionProps) {
  const [botId, setBotId] = useState('')
  useEffect(() => {
    if (!onScopeMissing) return
    const on = (e: Event) => { if (scopeOfEvent(e) === BOTS_SCOPE) onScopeMissing() }
    window.addEventListener(SCOPE_MISSING_EVENT, on)
    return () => window.removeEventListener(SCOPE_MISSING_EVENT, on)
  }, [onScopeMissing])
  // A new team shows that team's roster.
  useEffect(() => { setBotId('') }, [teamKey])

  if (platform?.state === PlatformState.Expired) {
    return <div className="flex min-h-0 flex-1 flex-col"><PlatformExpiredBanner host={host} onSignIn={onSignIn} /></div>
  }
  const access = scopeAccess(platform, BOTS_SCOPE)
  if (access === ScopeAccess.SignInAgain) {
    return <div className="flex min-h-0 flex-1 flex-col"><PlatformScopeBanner feature={FEATURE} host={host} onSignIn={onSignIn} /></div>
  }
  if (access === ScopeAccess.NotOffered) {
    return <div className="flex min-h-0 flex-1 flex-col"><PlatformNotOfferedBanner feature={FEATURE} host={host} /></div>
  }
  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col" data-testid="bots-host">
      <BotsApp key={teamKey} theme={theme} botId={botId} onNavigate={p => setBotId(parseBotPath(p))} />
    </div>
  )
}
