// What the desktop Code tab shows from Code Cloud: the typed selection of the
// Cloud group, the group's access states, and the search filter. Kept out of
// CloudGroup.tsx so that file exports only its component (fast refresh).
import type { CodeProject, CodeSession } from '@/api/code'
import { parseHash } from '@/hooks/useHashRouter'
import { PlatformState, ScopeAccess, scopeAccess, CODE_SCOPE, type PlatformInfo, type ScopeAccessId } from './localPlatform'

/** The platform connection shown in the Code sidebar badge. */
export const SidebarConnection = {
  Connected: 'connected',
  SignedOut: 'signed_out',
  SignInAgain: 'sign_in_again',
} as const
export type SidebarConnectionId = typeof SidebarConnection[keyof typeof SidebarConnection]

/** Which half of the Code tab the main area shows. */
export const CodeView = {
  Local: 'local',
  Cloud: 'cloud',
} as const
export type CodeViewId = typeof CodeView[keyof typeof CodeView]

/** The Code Cloud page the main area shows. */
export const CloudView = {
  Home: 'home',
  Project: 'project',
  Session: 'session',
  Import: 'import',
  Processes: 'processes',
} as const
export type CloudViewId = typeof CloudView[keyof typeof CloudView]

export interface CloudSelection {
  view: CloudViewId
  /** Project or session id. */
  id?: string
  /** Process Studio: the selected process id. */
  subKey?: string
}

/** What the Cloud group can show for the current sign-in. */
export const CloudAccess = {
  SignedOut: 'signed_out',
  Expired: 'expired',
  ...ScopeAccess,
} as const
export type CloudAccessId = typeof CloudAccess[keyof typeof CloudAccess]

/** The Cloud group's access for a platform state (null: no platform support). */
export function cloudAccessOf(p: PlatformInfo | null | undefined): CloudAccessId {
  if (!p || p.state === PlatformState.Disconnected) return CloudAccess.SignedOut
  if (p.state === PlatformState.Expired) return CloudAccess.Expired
  return scopeAccess(p, CODE_SCOPE) as ScopeAccessId
}

/**
 * The selection for a web Code route (#/code/...), so links inside the Code
 * Cloud pages stay in the app; null for any other route.
 */
export function cloudSelectionFromPath(path: string): CloudSelection | null {
  const { view, params } = parseHash(path.startsWith('#') ? path : `#${path}`)
  if (view !== 'code') return null
  if (params.sessionId) return { view: CloudView.Session, id: params.sessionId }
  if (params.projectId) return { view: CloudView.Project, id: params.projectId }
  if (params.subView === 'import') return { view: CloudView.Import }
  if (params.subView === 'processes') return params.subKey ? { view: CloudView.Processes, subKey: params.subKey } : { view: CloudView.Processes }
  return { view: CloudView.Home }
}

function isCloudView(v: unknown): v is CloudViewId {
  return typeof v === 'string' && (Object.values(CloudView) as string[]).includes(v)
}

/** A stored selection, or null when it is not one. */
export function parseCloudSelection(raw: string | null): CloudSelection | null {
  if (!raw) return null
  try {
    const v = JSON.parse(raw) as Partial<CloudSelection>
    if (!v || !isCloudView(v.view)) return null
    const sel: CloudSelection = { view: v.view }
    if (typeof v.id === 'string' && v.id) sel.id = v.id
    if (typeof v.subKey === 'string' && v.subKey) sel.subKey = v.subKey
    if ((sel.view === CloudView.Session || sel.view === CloudView.Project) && !sel.id) return null
    return sel
  } catch {
    return null
  }
}

/** Projects and sessions of the Cloud group that match a search. */
export interface CloudFiltered {
  projects: Array<{ project: CodeProject; sessions: CodeSession[] }>
  other: CodeSession[]
}

/**
 * Groups sessions under their projects and filters them by a search
 * (case-insensitive). A project whose name matches keeps all its sessions;
 * otherwise it shows only when one of its session titles matches.
 */
export function filterCloud(projects: CodeProject[], sessions: CodeSession[], query: string): CloudFiltered {
  const q = query.trim().toLowerCase()
  const ids = new Set(projects.map(p => p.id))
  const titleMatches = (s: CodeSession) => (s.title || 'Untitled session').toLowerCase().includes(q)
  const out: CloudFiltered = { projects: [], other: [] }
  for (const p of projects) {
    const nested = sessions.filter(s => s.projectId === p.id)
    if (!q || p.name.toLowerCase().includes(q)) { out.projects.push({ project: p, sessions: nested }); continue }
    const hits = nested.filter(titleMatches)
    if (hits.length > 0) out.projects.push({ project: p, sessions: hits })
  }
  out.other = sessions.filter(s => (!s.projectId || !ids.has(s.projectId)) && (!q || titleMatches(s)))
  return out
}
