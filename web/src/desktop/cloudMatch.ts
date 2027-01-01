// Matches a local repository to a Code Cloud project by its origin remote
// (same git host, owner and repository). Pure functions: the Local and Cloud
// groups stay separate; this only decides whether the Local side offers
// "Open in Cloud" / "Continue in Cloud".
import type { CodeProject } from '@/api/code'
import type { Repository } from './localEngine'

export interface RepoCoordinates {
  host: string
  owner: string
  repo: string
}

const DEFAULT_HOST = 'github.com'

function clean(s: string): string {
  return s.trim().toLowerCase()
}

function fromPath(host: string, path: string): RepoCoordinates | null {
  const parts = path.replace(/^\/+/, '').replace(/\/+$/, '').replace(/\.git$/i, '').split('/').filter(Boolean)
  if (!host || parts.length !== 2) return null
  return { host: clean(host), owner: clean(parts[0]), repo: clean(parts[1]) }
}

/**
 * Parses a git remote URL: `git@host:owner/repo(.git)`,
 * `ssh://[user@]host[:port]/owner/repo(.git)` or `https://host/owner/repo(.git)`.
 * Lower-cased; `.git` and trailing slashes are dropped. Null when unknown.
 */
export function parseRepoRemote(url: string): RepoCoordinates | null {
  const raw = (url ?? '').trim()
  if (!raw) return null
  const scp = /^(?:[^@/\s]+@)?([^:/\s]+):(?!\/)(.+)$/.exec(raw)
  if (scp && !/^[a-z][a-z0-9+.-]*:\/\//i.test(raw)) return fromPath(scp[1], scp[2])
  let u: URL
  try {
    u = new URL(raw)
  } catch {
    return null
  }
  if (!['ssh:', 'https:', 'http:', 'git+ssh:', 'ssh+git:'].includes(u.protocol)) return null
  let path: string
  try {
    path = decodeURIComponent(u.pathname)
  } catch {
    return null // a malformed percent escape: not a repository we can match
  }
  return fromPath(u.hostname, path)
}

function hostOfUrl(url: string | undefined): string {
  if (!url) return ''
  try {
    return clean(new URL(url).hostname)
  } catch {
    return ''
  }
}

/** The project's host (gitHost, else the repoUrl host, else github.com) and owner/repo. */
export function projectRepo(p: CodeProject): RepoCoordinates {
  const host = hostOfUrl(p.gitHost) || clean(p.gitHost ?? '').replace(/\/+$/, '') || hostOfUrl(p.repoUrl) || DEFAULT_HOST
  return { host, owner: clean(p.repoOwner ?? ''), repo: clean(p.repoName ?? '').replace(/\.git$/, '') }
}

/** The most recently updated project that can start sessions and points at the repository's origin. */
export function matchCloudProject(repo: Repository, projects: CodeProject[]): CodeProject | null {
  if (!repo.isGit || !repo.remote) return null
  const origin = parseRepoRemote(repo.remote)
  if (!origin) return null
  let best: CodeProject | null = null
  for (const p of projects) {
    if (!p.cloneUrl || p.status === 'failed') continue
    const pr = projectRepo(p)
    if (pr.host !== origin.host || pr.owner !== origin.owner || pr.repo !== origin.repo) continue
    if (!best || (p.updatedAt ?? '') > (best.updatedAt ?? '')) best = p
  }
  return best
}

const SLUG_MAX = 40

/** `astonish/<slug>-<id8>`: the branch "Continue in Cloud" pushes (matches the engine's rule). */
export function handoffBranchName(title: string, sessionId: string): string {
  const slug = (title ?? '').toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '').slice(0, SLUG_MAX).replace(/-+$/, '') || 'session'
  const id = (sessionId ?? '').toLowerCase().replace(/[^a-z0-9]/g, '').slice(0, 8) || '0'
  return `astonish/${slug}-${id}`
}
