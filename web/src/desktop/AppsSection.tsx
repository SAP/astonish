// The Apps section (Desktop P5c): the web's own Apps screen, in platform mode,
// over the engine gateway (/api/apps/* → /local/v1/remote-apps/*). URL
// navigation becomes local state; a sign-in without the apps scope shows a
// banner instead of the list.
import { useCallback, useEffect, useState } from 'react'

import AppsView from '@/components/AppsView'
import { forkAppToPersonal, publishAppToTeam, type AppListItem } from '@/api/apps'
import { APPS_SCOPE, appsAccess, AppsAccess, PlatformState, type PlatformInfo } from './localPlatform'
import { PlatformAppsNotOfferedBanner, PlatformAppsScopeBanner, PlatformExpiredBanner } from './platformBanners'
import { SCOPE_MISSING_EVENT, scopeOfEvent } from './studioRouter'

/** The event AppsView listens to for reloading its list. */
const APPS_UPDATED_EVENT = 'astonish:apps-updated'
const APP_PATH = '/apps/'

export interface AppsSectionProps {
  theme: string
  platform: PlatformInfo | null
  host: string
  /** The active team; the list reloads when it changes. */
  teamKey: string
  onSignIn: () => void
  onImproveApp: (message: string, systemContext: string) => void
  onNotice: (text: string) => void
  /** An Apps call was refused for a missing apps scope. */
  onScopeMissing?: () => void
}

function message(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

/** The app name of an AppsView navigation path ('' for the list). */
function appNameOfPath(path: string): string {
  return path.startsWith(APP_PATH) ? decodeURIComponent(path.slice(APP_PATH.length)) : ''
}

export default function AppsSection({ theme, platform, host, teamKey, onSignIn, onImproveApp, onNotice, onScopeMissing }: AppsSectionProps) {
  const [appName, setAppName] = useState('')
  useEffect(() => {
    if (!onScopeMissing) return
    const on = (e: Event) => { if (scopeOfEvent(e) === APPS_SCOPE) onScopeMissing() }
    window.addEventListener(SCOPE_MISSING_EVENT, on)
    return () => window.removeEventListener(SCOPE_MISSING_EVENT, on)
  }, [onScopeMissing])
  // A new team shows that team's list.
  useEffect(() => { setAppName('') }, [teamKey])

  const publish = useCallback(async (app: AppListItem) => {
    try {
      await publishAppToTeam(app.slug)
      onNotice(`App "${app.name}" published to team`)
      window.dispatchEvent(new Event(APPS_UPDATED_EVENT))
    } catch (err) {
      onNotice(`Failed to publish app: ${message(err)}`)
    }
  }, [onNotice])
  const fork = useCallback(async (app: AppListItem) => {
    try {
      await forkAppToPersonal(app.slug)
      onNotice(`App "${app.name}" forked to personal`)
      window.dispatchEvent(new Event(APPS_UPDATED_EVENT))
    } catch (err) {
      onNotice(`Failed to fork app: ${message(err)}`)
    }
  }, [onNotice])

  if (platform?.state === PlatformState.Expired) {
    return <div className="flex min-h-0 flex-1 flex-col"><PlatformExpiredBanner host={host} onSignIn={onSignIn} /></div>
  }
  const access = appsAccess(platform)
  if (access === AppsAccess.SignInAgain) {
    return <div className="flex min-h-0 flex-1 flex-col"><PlatformAppsScopeBanner host={host} onSignIn={onSignIn} /></div>
  }
  if (access === AppsAccess.NotOffered) {
    return <div className="flex min-h-0 flex-1 flex-col"><PlatformAppsNotOfferedBanner host={host} /></div>
  }
  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col" data-testid="apps-host">
      <AppsView
        key={teamKey}
        theme={theme}
        isPlatformMode
        appName={appName}
        onNavigate={p => setAppName(appNameOfPath(p))}
        onImproveApp={onImproveApp}
        onPublishApp={app => { void publish(app) }}
        onForkApp={app => { void fork(app) }}
      />
    </div>
  )
}
