// Local workbench data sources for the desktop session side panel: Files,
// Git and Open, served by the engine on the session's folder (the repository
// or its workspace checkout). They plug into the shared Code Cloud panes
// (FilesPane, GitPane) through their data-source props.
import type { CodeFileListing, CodeGitBranch, CodeGitCommit, CodeMakeTargets, CodePortsResponse, CodeService } from '@/api/code'
import type { ServicesDataSource } from '@/code/ServicesPane'
import type { GitDataSource, GitSyncChanges, GitSyncResult } from '@/code/gitSource'
import { EngineError, engineFetch, engineWsBase, sessionPath } from './localEngine'

/** Where POST .../open sends a path or URL (mirrors engine OpenTarget). */
export const OpenTarget = {
  Editor: 'editor',
  Finder: 'finder',
  Default: 'default',
  Browser: 'browser',
} as const
export type OpenTargetId = typeof OpenTarget[keyof typeof OpenTarget]

/** Error carrying the HTTP status (FilesPane treats 415 as "not text"). */
export class WorkbenchError extends Error {
  readonly status: number
  constructor(status: number, message: string) {
    super(message)
    this.name = 'WorkbenchError'
    this.status = status
  }
}

function asWorkbenchError(err: unknown): unknown {
  if (err instanceof EngineError) return new WorkbenchError(err.status, err.message)
  return err
}

async function call(path: string, init?: RequestInit): Promise<Response> {
  try {
    return await engineFetch(path, init)
  } catch (err) {
    throw asWorkbenchError(err)
  }
}

function withQuery(path: string, params: Record<string, string>): string {
  return `${path}?${new URLSearchParams(params).toString()}`
}

/** Opens a session file/folder in the editor or Finder, or a localhost URL. */
export async function openInEngine(
  rid: string, sid: string, req: { path?: string; url?: string; target: OpenTargetId },
): Promise<{ opened: string }> {
  return (await call(sessionPath(rid, sid, 'open'), { method: 'POST', body: JSON.stringify(req) })).json()
}

/** Opens a repository folder in the editor or Finder (no session needed). */
export async function openRepository(rid: string, target: typeof OpenTarget.Editor | typeof OpenTarget.Finder): Promise<{ opened: string }> {
  return (await call(`/local/v1/repositories/${encodeURIComponent(rid)}/open`, { method: 'POST', body: JSON.stringify({ target }) })).json()
}

/** Label of the reveal action: Finder on macOS, the file manager elsewhere. */
export function revealLabel(): string {
  return typeof navigator !== 'undefined' && /Linux/.test(navigator.userAgent) ? 'Show in file manager' : 'Reveal in Finder'
}

/** FilesPane data source for a local session. */
export function localFiles(rid: string) {
  return {
    list: async (sid: string, path: string): Promise<CodeFileListing> => {
      const data = await (await call(withQuery(sessionPath(rid, sid, 'files'), { path }))).json()
      return { path: data?.path ?? path, entries: Array.isArray(data?.entries) ? data.entries : [] }
    },
    read: async (sid: string, path: string): Promise<{ content: string; truncated: boolean }> => {
      const res = await call(withQuery(sessionPath(rid, sid, 'files/content'), { path }))
      return { content: await res.text(), truncated: res.headers.get('X-Astonish-Truncated') === '1' }
    },
    /**
     * "Download" on the desktop reveals the file in Finder. It never opens it
     * with its default application, which would run or mount binaries
     * (`.jar`, `.dmg`, `.app`…) written by the agent or a cloned repository.
     */
    download: async (sid: string, path: string): Promise<void> => {
      await openInEngine(rid, sid, { path, target: OpenTarget.Finder })
    },
  }
}

function emptyChanges(data: GitSyncChanges | null | undefined): GitSyncChanges {
  return { ...(data ?? { repo: false }), changes: Array.isArray(data?.changes) ? data.changes : [] } as GitSyncChanges
}

/** GitDataSource that runs git on the local checkout through the engine. */
export function localGitSource(rid: string): GitDataSource {
  const path = (sid: string, op: string) => sessionPath(rid, sid, `git/${op}`)
  const read = async (sid: string, op: string, params?: Record<string, string>) =>
    call(params ? withQuery(path(sid, op), params) : path(sid, op))
  const write = async (sid: string, op: string, body: Record<string, unknown> = {}): Promise<GitSyncChanges> =>
    emptyChanges(await (await call(path(sid, op), { method: 'POST', body: JSON.stringify(body) })).json())
  const sync = async (sid: string, op: 'push' | 'pull'): Promise<GitSyncResult> => {
    const data = await (await call(path(sid, op), { method: 'POST', body: '{}' })).json()
    return { changes: emptyChanges(data?.changes), message: typeof data?.message === 'string' ? data.message : '' }
  }
  return {
    changes: async sid => emptyChanges(await (await read(sid, 'changes')).json()),
    diff: async (sid, p, staged) => (await read(sid, 'diff', { path: p, staged: staged ? '1' : '0' })).text(),
    log: async (sid, limit = 50) => {
      const data = await (await read(sid, 'log', { limit: String(limit) })).json()
      return Array.isArray(data) ? (data as CodeGitCommit[]) : []
    },
    show: async (sid, rev) => (await read(sid, 'show', { rev })).text(),
    branches: async sid => {
      const data = await (await read(sid, 'branches')).json()
      return Array.isArray(data) ? (data as CodeGitBranch[]) : []
    },
    stage: (sid, paths) => write(sid, 'stage', paths === 'all' ? { all: true } : { paths }),
    unstage: (sid, paths) => write(sid, 'unstage', paths === 'all' ? { all: true } : { paths }),
    discard: (sid, paths) => write(sid, 'discard', { paths }),
    commit: (sid, message, opts = {}) => write(sid, 'commit', { message, ...opts }),
    checkout: (sid, branch, create = false) => write(sid, 'checkout', { branch, create }),
    init: sid => write(sid, 'init'),
    push: sid => sync(sid, 'push'),
    pull: sid => sync(sid, 'pull'),
  }
}

/** PreviewPane scan for a local session: dev servers started in its folder. */
export function localPorts(rid: string): (sid: string) => Promise<CodePortsResponse> {
  return async sid => {
    const data = await (await call(sessionPath(rid, sid, 'ports'))).json()
    const ports: CodePortsResponse['ports'] = Array.isArray(data?.ports) ? data.ports : []
    // Defence in depth: Preview frames only plain http://localhost:<port> pages.
    return { status: data?.status ?? '', ports: ports.filter(p => isLocalPreviewUrl(p.url) && isLocalPreviewUrl(p.previewUrl)) }
  }
}

/** WebSocket URL of a session's terminal (the token rides as ?token=). */
export async function terminalWsUrl(rid: string, sid: string): Promise<string> {
  const { base, token } = await engineWsBase()
  return `${base}${sessionPath(rid, sid, 'terminal')}?${new URLSearchParams({ token }).toString()}`
}

/** True for http://localhost:<port>[/...] (what the engine reports). */
export function isLocalPreviewUrl(url: string): boolean {
  try {
    const u = new URL(url)
    return u.protocol === 'http:' && (u.hostname === 'localhost' || u.hostname === '127.0.0.1') && u.port !== '' && !u.username && !u.password
  } catch {
    return false
  }
}

/** ServicesPane data source for a local session: its folder's Makefile targets, run on this Mac. */
export function localServices(rid: string): ServicesDataSource {
  const path = (sid: string, suffix: string) => sessionPath(rid, sid, suffix)
  const post = (p: string) => call(p, { method: 'POST' })
  return {
    makeTargets: async sid => {
      const data = (await (await call(path(sid, 'make/targets'))).json()) as CodeMakeTargets
      return { ...data, targets: data.targets ?? [] }
    },
    runTarget: async (sid, target) => ((await (await post(path(sid, `make/targets/${encodeURIComponent(target)}/run`))).json()) as { service: CodeService }).service,
    list: async sid => ((await (await call(path(sid, 'services'))).json()) as { services: CodeService[] | null }).services ?? [],
    control: async (sid, name, action) => ((await (await post(path(sid, `services/${encodeURIComponent(name)}/${action}`))).json()) as { service: CodeService }).service,
    logs: async (sid, name, tail = 200) => ((await (await call(withQuery(path(sid, `services/${encodeURIComponent(name)}/logs`), { tail: String(tail) }))).json()) as { log?: string }).log ?? '',
  }
}
